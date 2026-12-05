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
	// Told maps each corpus problem the agent was told about, as
	// "<root>\n<violation>", to its size then (see corpus.Diagnostic.Grows).
	Told map[string]int `json:"told,omitempty"`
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

// Tell returns the diagnostics among ds, problems of the corpus at root,
// that the agent has not been told about in this context or that have grown
// since, and marks them told. A problem is a fact about one corpus: the
// same violation in another checkout of the repository is told again, and a
// new problem in a corpus is told even after an old one was.
func (s *State) Tell(root string, ds []corpus.Diagnostic) []corpus.Diagnostic {
	if s.Told == nil {
		s.Told = map[string]int{}
	}
	var out []corpus.Diagnostic
	for _, d := range ds {
		grown := len(d.Violations) == 0
		for _, v := range d.Violations {
			if n, ok := s.Told[root+"\n"+v]; !ok || len(d.Subjects) > n {
				grown = true
				break
			}
		}
		if !grown {
			continue
		}
		out = append(out, d)
		for _, v := range d.Violations {
			k := root + "\n" + v
			s.Told[k] = max(s.Told[k], len(d.Subjects))
		}
	}
	return out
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
