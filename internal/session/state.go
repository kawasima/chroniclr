// Package session keeps per-session hook state: which decisions an agent has
// been told about in its current context, and what the current turn did.
//
// State belongs to a Claude Code session, not to a repository. One session
// can work in several repositories, and a context reset or a new prompt
// applies to all of them. Decisions are keyed by ID alone: IDs carry 60
// random bits, and the content hash ties each delivery to what was shown.
//
// What an agent received belongs to its context. The main agent and each
// subagent have one of their own (Context); the turn is the main agent's,
// and what subagents do happens within it.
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
	"sort"
	"strings"
	"time"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/filelock"
	"github.com/kawasima/chroniclr/internal/worktree"
)

// Seen is what the agent has received for one decision in the current
// context, as the content hashes it was received with. Each is a different
// fact and none implies another:
//
//   - Counted: the decision was among the "and N more" of a list cut
//     short. The agent knows it exists and how to list it, nothing more.
//   - Notified: its one-line summary was shown.
//   - Explained: the summary printed by explain was received.
//
// Each holds every content the agent received, not only the last: the
// same decision can differ between two working trees of one repository,
// and reading one version does not make the agent forget another. Being
// shown a newer summary does not make an earlier explanation unread: the
// difference between the two is what tells the agent that a decision
// changed since it read it.
type Seen struct {
	Counted   Hashes `json:"counted,omitempty"`
	Notified  Hashes `json:"notified,omitempty"`
	Explained Hashes `json:"explained,omitempty"`
}

// Hashes is a set of content hashes, the most recent last.
type Hashes []string

// maxHashes bounds the versions of one decision a set keeps.
const maxHashes = 8

// Has reports whether h is in the set.
func (hs Hashes) Has(h string) bool {
	for _, x := range hs {
		if x == h {
			return true
		}
	}
	return false
}

// With returns the set with h added, dropping the oldest beyond maxHashes.
func (hs Hashes) With(h string) Hashes {
	out := make(Hashes, 0, len(hs)+1)
	for _, x := range hs {
		if x != h {
			out = append(out, x)
		}
	}
	out = append(out, h)
	if len(out) > maxHashes {
		out = out[len(out)-maxHashes:]
	}
	return out
}

// Turn tracks one user prompt and the responses that follow it.
//
// It keeps apart facts that do not imply each other. What changed in a
// working tree belongs to the turn (Trees): it is observed whoever made the
// change, and observing it does not depend on who has read what. What an
// agent knows belongs to its context. Per agent, Checked records how far
// the turn's changes were checked against that knowledge, Told which
// decisions it was told the changes fall under, and Explained what it read
// during the turn. A check is done only when it could be done completely
// and everything it found reached the agent.
type Turn struct {
	Edited   bool `json:"edited"`
	Prompted bool `json:"prompted"`
	// Roots are the repositories whose code the turn edited.
	Roots []string `json:"roots,omitempty"`
	// Seq numbers the observations of the turn that found changes.
	Seq int `json:"seq,omitempty"`
	// Trees holds, per corpus root, the working tree the turn has met.
	Trees map[string]*Tree `json:"trees,omitempty"`
	// Checked holds, per agent ID ("" for the main agent) and corpus root,
	// the last observation whose changes were checked against that agent's
	// context.
	Checked map[string]map[string]int `json:"checked,omitempty"`
	// Explained holds, per agent ID, the summaries the agent received during
	// the turn and still holds, by decision ID, as content hashes.
	Explained map[string]map[string]Hashes `json:"explained,omitempty"`
	// Told holds, per agent ID, the decisions the agent was told during the
	// turn that changes fall under, by decision ID, as content hashes.
	Told map[string]map[string]Hashes `json:"told,omitempty"`
	// Settled is the last observation whose changes the end of a turn
	// checked. Changes observed after it, by work that went on after the
	// turn ended, pass to the next turn.
	Settled int `json:"settled,omitempty"`
}

// Next returns the turn that follows t when a prompt arrives. Changes
// observed after t was settled, by background work that outlived it, pass
// to it with what was read and told while they were made, so that the end
// of the next turn checks them; everything else starts afresh. The working
// trees are recorded again by the caller: what changed between turns
// without being observed, such as the user's own edits, is not the turn's.
func (t Turn) Next() Turn {
	next := Turn{Seq: t.Seq, Settled: t.Settled}
	for root, tree := range t.Trees {
		for rel, seq := range tree.Changed {
			if seq <= t.Settled {
				continue
			}
			if next.Trees == nil {
				next.Trees = map[string]*Tree{}
			}
			if next.Trees[root] == nil {
				next.Trees[root] = &Tree{Changed: map[string]int{}}
			}
			next.Trees[root].Changed[rel] = seq
		}
	}
	if next.Trees != nil {
		next.Checked, next.Explained, next.Told = t.Checked, t.Explained, t.Told
	} else {
		next.Settled = t.Seq
	}
	return next
}

// TellOf records that agent was told that changes fall under the decision
// with this hash.
func (t *Turn) TellOf(agent, id, hash string) {
	t.Told = addTo(t.Told, agent, id, hash)
}

// ToldOf reports whether agent was told during the turn that changes fall
// under the decision with this hash.
func (t *Turn) ToldOf(agent, id, hash string) bool { return t.Told[agent][id].Has(hash) }

func addTo(m map[string]map[string]Hashes, agent, id, hash string) map[string]map[string]Hashes {
	if m == nil {
		m = map[string]map[string]Hashes{}
	}
	if m[agent] == nil {
		m[agent] = map[string]Hashes{}
	}
	m[agent][id] = m[agent][id].With(hash)
	return m
}

// Tree is what the turn observed of one working tree.
type Tree struct {
	// Last is the working tree at the last observation, or nil when the
	// corpus is not in a Git working tree.
	Last *worktree.Snapshot `json:"last,omitempty"`
	// Changed maps each file observed to change during the turn, relative to
	// the top of the working tree, to the last observation (Turn.Seq) that
	// found it changed. A file changed and restored between two
	// observations is not in it.
	Changed map[string]int `json:"changed,omitempty"`
}

// Meet records the working tree of the corpus at root the first time the
// turn meets it. A directory outside Git is recorded as such, so it is not
// tried again; any other failure is, the next time. Changes a tree passed
// on from the previous turn (see Next) are kept.
func (t *Turn) Meet(root string) {
	tree := t.Trees[root]
	if tree != nil && (tree.Last != nil || tree.Changed == nil) {
		return
	}
	snap, err := worktree.Take(root)
	if err != nil && !errors.Is(err, worktree.ErrNotGit) {
		return
	}
	if t.Trees == nil {
		t.Trees = map[string]*Tree{}
	}
	if tree == nil {
		tree = &Tree{}
		t.Trees[root] = tree
	}
	tree.Last = snap
}

// Observe compares the working tree of the corpus at root with the last
// observation and records the files that changed. Only a comparison that
// succeeded moves the last observation on.
func (t *Turn) Observe(root string) error {
	tree := t.Trees[root]
	if tree == nil || tree.Last == nil {
		return nil
	}
	changed, now, err := worktree.Since(root, tree.Last)
	if err != nil {
		return err
	}
	if len(changed) > 0 {
		t.Seq++
		if tree.Changed == nil {
			tree.Changed = map[string]int{}
		}
		for _, rel := range changed {
			tree.Changed[rel] = t.Seq
		}
	}
	tree.Last = now
	return nil
}

// TreeRoots returns the roots of the working trees the turn has met, sorted.
func (t *Turn) TreeRoots() []string {
	roots := make([]string, 0, len(t.Trees))
	for root := range t.Trees {
		roots = append(roots, root)
	}
	sort.Strings(roots)
	return roots
}

// ChangedAfter returns the files of the tree at root, relative to the top of
// its working tree, observed to change after observation seq, sorted.
func (t *Turn) ChangedAfter(root string, seq int) []string {
	tree := t.Trees[root]
	if tree == nil {
		return nil
	}
	var out []string
	for rel, n := range tree.Changed {
		if n > seq {
			out = append(out, rel)
		}
	}
	sort.Strings(out)
	return out
}

// CheckedUpTo returns the last observation of the tree at root whose
// changes were checked against the context of agent.
func (t *Turn) CheckedUpTo(agent, root string) int { return t.Checked[agent][root] }

// MarkChecked records that the changes of the tree at root up to the
// current observation were checked against the context of agent.
func (t *Turn) MarkChecked(agent, root string) {
	if t.Checked == nil {
		t.Checked = map[string]map[string]int{}
	}
	if t.Checked[agent] == nil {
		t.Checked[agent] = map[string]int{}
	}
	t.Checked[agent][root] = t.Seq
}

// Context is what one agent context received.
type Context struct {
	Decisions map[string]Seen `json:"decisions"`
	// Problems holds, per corpus root, how far each problem the agent was
	// told of in this context reached it, by fingerprint (see Fingerprint).
	Problems map[string]map[string]Reach `json:"problems,omitempty"`
}

// State is the stored state of one session.
type State struct {
	// Epoch counts context resets (compaction, clear). Everything the agent
	// was told belongs to the epoch it was told in.
	Epoch int `json:"epoch"`
	// Context is the main agent's.
	Context
	// Agents holds the contexts of subagents, by agent ID.
	Agents map[string]*Context `json:"agents,omitempty"`
	Turn   Turn                `json:"turn"`
}

// Agent returns the context of the subagent id, or the main one for "".
func (s *State) Agent(id string) *Context {
	if id == "" {
		return &s.Context
	}
	if s.Agents == nil {
		s.Agents = map[string]*Context{}
	}
	c := s.Agents[id]
	if c == nil {
		c = &Context{Decisions: map[string]Seen{}}
		s.Agents[id] = c
	}
	if c.Decisions == nil {
		c.Decisions = map[string]Seen{}
	}
	return c
}

// EndAgent forgets the context of a subagent that finished. What it read
// during the turn still counts at the end of the turn.
func (s *State) EndAgent(id string) {
	delete(s.Agents, id)
	delete(s.Turn.Checked, id)
	delete(s.Turn.Told, id)
}

// ReceiveIn records that the context of agent received the summary of an
// explanation.
func (s *State) ReceiveIn(agent, id, hash string) {
	s.Agent(agent).Receive(id, hash)
	s.Turn.Explained = addTo(s.Turn.Explained, agent, id, hash)
}

// ExplainedInTurn reports whether the main context holds this explanation
// or some agent received it during the turn and has not lost it since. A
// change made through a shell command cannot be traced to the context that
// made it, so the end of a turn asks only whether anyone working in it read
// the decision.
func (s *State) ExplainedInTurn(id, hash string) bool {
	if s.Explained(id, hash) {
		return true
	}
	for _, read := range s.Turn.Explained {
		if read[id].Has(hash) {
			return true
		}
	}
	return false
}

// NextEpoch forgets every delivery to the context of agent ("" for the
// main agent): after compaction it may no longer hold them. That includes
// what it read during the turn, and how far the turn's changes were checked
// against what it knew. Other contexts keep theirs.
func (s *State) NextEpoch(agent string) {
	if agent == "" {
		s.Epoch++
		s.Context = Context{Decisions: map[string]Seen{}}
	} else {
		delete(s.Agents, agent)
	}
	delete(s.Turn.Explained, agent)
	delete(s.Turn.Checked, agent)
	delete(s.Turn.Told, agent)
}

// Notify records that a one-line summary of the decision with this hash was shown.
func (s *Context) Notify(id, hash string) {
	seen := s.Decisions[id]
	seen.Notified = seen.Notified.With(hash)
	s.Decisions[id] = seen
}

// Receive records that the summary of an explanation was received; it
// tells everything a one-line summary does.
func (s *Context) Receive(id, hash string) {
	seen := s.Decisions[id]
	seen.Notified = seen.Notified.With(hash)
	seen.Explained = seen.Explained.With(hash)
	s.Decisions[id] = seen
}

// Count records that the decision with this hash was counted in a list cut
// short without being shown.
func (s *Context) Count(id, hash string) {
	seen := s.Decisions[id]
	seen.Counted = seen.Counted.With(hash)
	s.Decisions[id] = seen
}

// Explained reports whether the agent received the explanation with this content hash.
func (s *Context) Explained(id, hash string) bool {
	return s.Decisions[id].Explained.Has(hash)
}

// Notified reports whether the agent was shown this content, in a one-line
// summary or an explanation.
func (s *Context) Notified(id, hash string) bool {
	seen := s.Decisions[id]
	return seen.Notified.Has(hash) || seen.Explained.Has(hash)
}

// Known reports whether the agent was told that this content exists, if
// only as part of a count.
func (s *Context) Known(id, hash string) bool {
	return s.Notified(id, hash) || s.Decisions[id].Counted.Has(hash)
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

// Reach is how far a problem reached the agent.
type Reach string

const (
	Counted Reach = "counted" // among the "and N more" of a list cut short
	Shown   Reach = "shown"   // its message was shown
)

// Unshown returns the diagnostics among ds, problems of the corpus at
// root, whose message the agent has not been shown in this context.
func (s *Context) Unshown(root string, ds []corpus.Diagnostic) []corpus.Diagnostic {
	return s.problems(root, ds, func(r Reach) bool { return r != Shown })
}

// Unknown returns the diagnostics among ds that the agent has not been
// told of at all, not even as part of a count.
func (s *Context) Unknown(root string, ds []corpus.Diagnostic) []corpus.Diagnostic {
	return s.problems(root, ds, func(r Reach) bool { return r == "" })
}

func (s *Context) problems(root string, ds []corpus.Diagnostic, keep func(Reach) bool) []corpus.Diagnostic {
	var out []corpus.Diagnostic
	for _, d := range ds {
		if keep(s.Problems[root][Fingerprint(d)]) {
			out = append(out, d)
		}
	}
	return out
}

// Reached records that d, a problem of the corpus at root, reached the
// agent as far as r. It never lowers what was recorded before.
func (s *Context) Reached(root string, d corpus.Diagnostic, r Reach) {
	if s.Problems == nil {
		s.Problems = map[string]map[string]Reach{}
	}
	if s.Problems[root] == nil {
		s.Problems[root] = map[string]Reach{}
	}
	f := Fingerprint(d)
	if s.Problems[root][f] != Shown {
		s.Problems[root][f] = r
	}
}

// Forget drops the problems of the corpus at root that it no longer has,
// so a problem that is fixed and comes back is told again.
func (s *Context) Forget(root string, current []corpus.Diagnostic) {
	told := s.Problems[root]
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

// ReadBefore reports whether the agent received an explanation of the
// decision in this context with content other than hash.
func (s *Context) ReadBefore(id, hash string) bool {
	e := s.Decisions[id].Explained
	return len(e) > 0 && !e.Has(hash)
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
	s := &State{Context: Context{Decisions: map[string]Seen{}}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, s); err != nil {
		// A corrupt state file cannot be repaired: start over. It costs
		// repeated notices and reads, and the changes this turn observed.
		return &State{Context: Context{Decisions: map[string]Seen{}}}, nil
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
