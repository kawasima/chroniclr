// Package session keeps per-session hook state: which decisions an agent has
// been told about in its current context, and what the current turn did.
//
// State belongs to a Claude Code session, not to a repository. One session
// can work in several repositories, and a context reset or a new prompt
// applies to all of them. Decisions are keyed by ID alone: IDs carry 60
// random bits, and the content hash ties each delivery to what was shown.
package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/kawasima/chroniclr/internal/filelock"
)

// Delivery levels of a decision in the current context.
const (
	Notified  = "notified"  // a one-line summary was shown
	Explained = "explained" // every page of the explanation was received
)

// Seen is what the agent has received for one decision.
type Seen struct {
	Hash  string `json:"hash"`
	Level string `json:"level"`
	// Pages received so far of an explanation with this hash, and how many it has.
	Pages []int `json:"pages,omitempty"`
	Total int   `json:"total,omitempty"`
}

// Turn tracks one user prompt and the responses that follow it.
type Turn struct {
	Edited   bool `json:"edited"`
	Prompted bool `json:"prompted"`
}

// State is the stored state of one session.
type State struct {
	// Epoch counts context resets (compaction, clear). Everything the agent
	// was told belongs to the epoch it was told in.
	Epoch     int             `json:"epoch"`
	Decisions map[string]Seen `json:"decisions"`
	Turn      Turn            `json:"turn"`
	// Warned lists the corpora whose problems the agent was told about.
	Warned []string `json:"warned,omitempty"`
}

// NextEpoch forgets every delivery: after compaction the agent may no longer hold them.
func (s *State) NextEpoch() {
	s.Epoch++
	s.Decisions = map[string]Seen{}
	s.Warned = nil
}

// Notify records that a summary of the decision with this hash was shown.
// It never lowers what was already received for the same content.
func (s *State) Notify(id, hash string) {
	if cur, ok := s.Decisions[id]; ok && cur.Hash == hash {
		return
	}
	s.Decisions[id] = Seen{Hash: hash, Level: Notified}
}

// Receive records one page of an explanation. The decision counts as
// explained once every page for the same content has arrived.
func (s *State) Receive(id, hash string, page, total int) {
	cur := s.Decisions[id]
	if cur.Hash != hash || cur.Total != total {
		cur = Seen{Hash: hash, Level: Notified, Total: total}
	}
	if !slices.Contains(cur.Pages, page) {
		cur.Pages = append(cur.Pages, page)
		slices.Sort(cur.Pages)
	}
	if len(cur.Pages) == cur.Total {
		cur.Level = Explained
	}
	s.Decisions[id] = cur
}

// Explained reports whether the agent received the whole explanation with this content hash.
func (s *State) Explained(id, hash string) bool {
	cur, ok := s.Decisions[id]
	return ok && cur.Hash == hash && cur.Level == Explained
}

// Notified reports whether the agent was told about this content, at any level.
func (s *State) Notified(id, hash string) bool {
	cur, ok := s.Decisions[id]
	return ok && cur.Hash == hash
}

// MissingPages returns the pages of the explanation with this hash not yet received.
func (s *State) MissingPages(id, hash string) []int {
	cur, ok := s.Decisions[id]
	if !ok || cur.Hash != hash || cur.Total == 0 {
		return nil
	}
	var out []int
	for p := 1; p <= cur.Total; p++ {
		if !slices.Contains(cur.Pages, p) {
			out = append(out, p)
		}
	}
	return out
}

// Warn reports whether the agent still has to be told about the problems of
// the corpus at root in this context, and marks it told.
func (s *State) Warn(root string) bool {
	if slices.Contains(s.Warned, root) {
		return false
	}
	s.Warned = append(s.Warned, root)
	return true
}

var safeID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// Dir returns the directory holding session state: $CHRONICLR_STATE_DIR if
// set, else chroniclr/sessions under the user's cache directory.
func Dir() (string, error) {
	if d := os.Getenv("CHRONICLR_STATE_DIR"); d != "" {
		return d, nil
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cache, "chroniclr", "sessions"), nil
}

// Update loads the state of a session under an exclusive lock, applies fn
// and stores the result atomically. Concurrent hooks are serialized. When
// create is false and the session has no state yet, fn is not called: a
// session that never met a corpus has nothing to track.
func Update(sessionID string, create bool, fn func(*State) error) error {
	if !safeID.MatchString(sessionID) {
		return fmt.Errorf("unusable session id %q", sessionID)
	}
	dir, err := Dir()
	if err != nil {
		return err
	}
	data := filepath.Join(dir, sessionID+".json")
	if !create {
		if _, err := os.Stat(data); errors.Is(err, fs.ErrNotExist) {
			return nil
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	release, err := filelock.Lock(filepath.Join(dir, sessionID+".lock"))
	if err != nil {
		return err
	}
	defer release()
	s, err := read(data)
	if err != nil {
		return err
	}
	if err := fn(s); err != nil {
		return err
	}
	return write(data, s)
}

// Prune removes the state of sessions untouched for longer than age.
func Prune(age time.Duration) {
	dir, err := Dir()
	if err != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && time.Since(fi.ModTime()) > age {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func read(path string) (*State, error) {
	s := &State{Decisions: map[string]Seen{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, s); err != nil {
		// A corrupt state file costs only repeated notices and reads; start over.
		return &State{Decisions: map[string]Seen{}}, nil
	}
	if s.Decisions == nil {
		s.Decisions = map[string]Seen{}
	}
	return s, nil
}

func write(path string, s *State) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
