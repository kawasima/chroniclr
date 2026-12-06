// Package session keeps per-session hook state: which decisions an agent has
// been told about in its current context, and what the current turn did.
//
// State belongs to a Claude Code session, not to a repository. One session
// can work in several repositories, and a context reset or a new prompt
// applies to all of them. Decisions are keyed by ID alone: IDs carry 60
// random bits, and the content hash ties each delivery to what was shown.
package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/filelock"
)

// Delivery levels of a decision in the current context.
const (
	Notified  = "notified"  // a one-line summary was shown
	Explained = "explained" // the summary printed by explain was received
)

// Seen is what the agent has received for one decision.
type Seen struct {
	Hash  string `json:"hash"`
	Level string `json:"level"`
}

// Turn tracks one user prompt and the responses that follow it.
type Turn struct {
	Edited   bool `json:"edited"`
	Prompted bool `json:"prompted"`
	// Roots are the repositories whose code the turn edited.
	Roots []string `json:"roots,omitempty"`
}

// State is the stored state of one session.
type State struct {
	// Epoch counts context resets (compaction, clear). Everything the agent
	// was told belongs to the epoch it was told in.
	Epoch     int             `json:"epoch"`
	Decisions map[string]Seen `json:"decisions"`
	Turn      Turn            `json:"turn"`
	// Told holds, per corpus root, the fingerprints of the problems the
	// agent was shown in this context (see Fingerprint).
	Told map[string]map[string]bool `json:"toldProblems,omitempty"`
}

// NextEpoch forgets every delivery: after compaction the agent may no longer hold them.
func (s *State) NextEpoch() {
	s.Epoch++
	s.Decisions = map[string]Seen{}
	s.Told = nil
}

// Notify records that a summary of the decision with this hash was shown.
// It never lowers what was already received for the same content.
func (s *State) Notify(id, hash string) {
	if cur, ok := s.Decisions[id]; ok && cur.Hash == hash {
		return
	}
	s.Decisions[id] = Seen{Hash: hash, Level: Notified}
}

// Receive records that the summary of an explanation was received.
func (s *State) Receive(id, hash string) {
	s.Decisions[id] = Seen{Hash: hash, Level: Explained}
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

// Fingerprint identifies what a diagnostic tells: its rule, the records it
// concerns, the violations it consists of and its message. Telling is
// about content, unlike accepting a record, which asks only whether a
// violation appeared or grew (corpus.Diagnostic.Grows): a conflict among
// different decisions is news even when it is no larger.
func Fingerprint(d corpus.Diagnostic) string {
	h := sha256.New()
	for _, part := range [][]string{{d.Code}, d.Subjects, d.Violations, {d.Message}} {
		for _, x := range part {
			h.Write([]byte(x))
			h.Write([]byte{0})
		}
		h.Write([]byte{1})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// Untold returns the diagnostics among ds, problems of the corpus at root,
// that the agent has not been shown in this context. It records nothing:
// only what is actually shown is marked, with MarkTold.
func (s *State) Untold(root string, ds []corpus.Diagnostic) []corpus.Diagnostic {
	var out []corpus.Diagnostic
	for _, d := range ds {
		if !s.Told[root][Fingerprint(d)] {
			out = append(out, d)
		}
	}
	return out
}

// MarkTold records that d, a problem of the corpus at root, was shown.
func (s *State) MarkTold(root string, d corpus.Diagnostic) {
	if s.Told == nil {
		s.Told = map[string]map[string]bool{}
	}
	if s.Told[root] == nil {
		s.Told[root] = map[string]bool{}
	}
	s.Told[root][Fingerprint(d)] = true
}

// Forget drops the problems of the corpus at root that it no longer has,
// so a problem that is fixed and comes back is told again.
func (s *State) Forget(root string, current []corpus.Diagnostic) {
	told := s.Told[root]
	if len(told) == 0 {
		return
	}
	now := map[string]bool{}
	for _, d := range current {
		now[Fingerprint(d)] = true
	}
	for f := range told {
		if !now[f] {
			delete(told, f)
		}
	}
}

// ReadBefore reports whether the agent received some earlier content of the
// decision in this context.
func (s *State) ReadBefore(id string) bool {
	return s.Decisions[id].Level == Explained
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

// Prune removes the state of sessions whose state file has not changed for
// longer than age. Each session is removed under its own lock, after
// checking its age again, and the lock file goes last while still held;
// filelock.Lock notices a removed lock file, so a hook that was waiting for
// it locks a fresh one instead.
func Prune(age time.Duration) {
	dir, err := Dir()
	if err != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	old := func(path string) bool {
		fi, err := os.Stat(path)
		return err == nil && time.Since(fi.ModTime()) > age
	}
	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(dir, name)
		switch {
		case strings.HasPrefix(name, ".state-"):
			// A temporary file left by a hook that died mid-write.
			if old(path) {
				os.Remove(path)
			}
		case strings.HasSuffix(name, ".json"):
			sid := strings.TrimSuffix(name, ".json")
			if !safeID.MatchString(sid) || !old(path) {
				continue
			}
			lockPath := filepath.Join(dir, sid+".lock")
			release, err := filelock.Lock(lockPath)
			if err != nil {
				continue
			}
			if old(path) {
				os.Remove(path)
				os.Remove(lockPath)
			}
			release()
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
