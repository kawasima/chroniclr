// Package session keeps per-session hook state under .chroniclr/.local/.
// It records which decisions an agent has been told about in its current
// context, so hooks neither repeat themselves nor let a stale read count.
package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"

	"github.com/kawasima/chroniclr/internal/corpus"
)

// Delivery levels of a decision in the current context.
const (
	Notified  = "notified"  // a one-line summary was shown
	Explained = "explained" // the full explanation was received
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
}

// State is the stored state of one session.
type State struct {
	// Epoch counts context resets (compaction, clear). Everything the agent
	// was told belongs to the epoch it was told in.
	Epoch     int             `json:"epoch"`
	Decisions map[string]Seen `json:"decisions"`
	Turn      Turn            `json:"turn"`
	// ProblemsWarned is set once the agent was told about unreadable records.
	ProblemsWarned bool `json:"problemsWarned,omitempty"`
}

// NextEpoch forgets every delivery: after compaction the agent may no longer hold them.
func (s *State) NextEpoch() {
	s.Epoch++
	s.Decisions = map[string]Seen{}
	s.ProblemsWarned = false
}

// Mark records a delivery. It never lowers explained to notified for the same content.
func (s *State) Mark(id, hash, level string) {
	if cur, ok := s.Decisions[id]; ok && cur.Hash == hash && cur.Level == Explained {
		return
	}
	s.Decisions[id] = Seen{Hash: hash, Level: level}
}

// Explained reports whether the agent received the full explanation with this content hash.
func (s *State) Explained(id, hash string) bool {
	cur, ok := s.Decisions[id]
	return ok && cur.Hash == hash && cur.Level == Explained
}

// Notified reports whether the agent was told about this content, at any level.
func (s *State) Notified(id, hash string) bool {
	cur, ok := s.Decisions[id]
	return ok && cur.Hash == hash
}

var safeID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func paths(root, sessionID string) (data, lock string, err error) {
	if !safeID.MatchString(sessionID) {
		return "", "", fmt.Errorf("unusable session id %q", sessionID)
	}
	dir := filepath.Join(root, corpus.DirName, ".local", "sessions")
	return filepath.Join(dir, sessionID+".json"), filepath.Join(dir, sessionID+".lock"), nil
}

// Update loads the session state under an exclusive lock, applies fn and
// stores the result atomically. Concurrent hooks are serialized.
func Update(root, sessionID string, fn func(*State) error) error {
	data, lock, err := paths(root, sessionID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(data), 0o755); err != nil {
		return err
	}
	unlock, err := lockFile(lock)
	if err != nil {
		return err
	}
	defer unlock()
	s, err := read(data)
	if err != nil {
		return err
	}
	if err := fn(s); err != nil {
		return err
	}
	return write(data, s)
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
		// A corrupt state file only costs repeated notices; start over.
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
