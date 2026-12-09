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
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/digest"
	"github.com/kawasima/chroniclr/internal/filelock"
	"github.com/kawasima/chroniclr/internal/render"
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
// Each holds the contents the agent received, not only the last (up to
// maxHashes): the same decision can differ between two working trees of
// one repository, and reading one version does not make the agent forget
// another. Being
// shown a newer summary does not make an earlier explanation unread: the
// difference between the two is what tells the agent that a decision
// changed since it read it.
type Seen struct {
	Counted   Hashes `json:"counted,omitempty"`
	Notified  Hashes `json:"notified,omitempty"`
	Explained Hashes `json:"explained,omitempty"`
}

// Hashes is a set of content hashes, the most recent last. It keeps the
// last maxHashes: an older version may be asked to be read, or told, again.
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

// Turn tracks one prompt and the responses that follow it.
type Turn struct {
	Edited   bool `json:"edited"`
	Prompted bool `json:"prompted"`
	// Roots are the repositories whose code the turn edited.
	Roots []string `json:"roots,omitempty"`
}

// Work is what was changed in working trees and not yet settled, and what
// agents read and were told while it was, per tree.
//
// It is not progress through a list of things to do: every check derives
// what to tell from these facts, and tells an agent what has not reached
// it yet. A check that could not be done, or did not fit in a notice, so
// leaves nothing behind: what it missed has still not reached the agent.
//
// A fact here is dropped only when it stops being true or is settled,
// never because a hook event came: a tree stays watched for the session,
// its changes stay until the end of a turn checked them to the end
// (Settle), and what was read and told about a tree stays with them.
type Work struct {
	// Trees holds, per corpus root, the working trees met in the session.
	Trees map[string]*Tree `json:"trees,omitempty"`
	// Delivered numbers the deliveries of the session (Told.At), whatever
	// the tree, the agent or the decision: it orders what was told, and
	// only that. A tree's Seq names changes of that tree and orders nothing
	// across trees, nor when a change was told.
	Delivered uint64 `json:"delivered,omitempty"`
}

// Tree is what was observed of one working tree and what agents received
// since its changes were last settled.
type Tree struct {
	// Met is whether the tree was recorded in this turn, or found not to be
	// in a Git working tree.
	Met bool `json:"met,omitempty"`
	// Last is the working tree at the last observation, or nil when there
	// is none: outside Git, or not recorded yet. A turn compares from its
	// own record, but keeps the last for what it saves.
	Last *worktree.Snapshot `json:"last,omitempty"`
	// Failed is why the last attempt to record or observe the tree failed,
	// or "" when it did not: until one succeeds, what changes in the tree
	// other than with the edit tools is not found, and the hooks say so.
	Failed string `json:"failed,omitempty"`
	// Gap is why part of the work in the tree went unobserved, or "": a
	// record taken after an attempt failed compares only from then on, so
	// what changed before it is not known. That stays a fact once the tree
	// can be observed again, until the changes are settled.
	Gap string `json:"gap,omitempty"`
	// Changed holds the files observed to change and not settled, relative
	// to the corpus root, each with the number of the last observation that
	// found it changed (Seq), which identifies its latest change: a second
	// change to the same file has a higher number. A file changed and
	// restored between two observations is not in it.
	Changed map[string]uint64 `json:"changed,omitempty"`
	// Seq numbers the observations of the tree that found changes. It never
	// goes down, settling included, so a number names one change.
	Seq uint64 `json:"seq,omitempty"`
	// Ended holds the summaries that agents which ended since the tree was
	// last settled held when they ended. Their changes of the tree were
	// made before then, so what they held counts for the tree's changes
	// whenever they read it and whenever the tree was met.
	Ended map[string]Hashes `json:"ended,omitempty"`
	// Settled is when the tree's changes were last settled, or zero: an
	// agent whose end is applied later (event) held nothing for changes
	// settled after it ended.
	Settled time.Time `json:"settled,omitzero"`
	// Told holds, per agent ID or EndOfTurn and per decision, which changes
	// of this tree it was told the decision covers: what a check asks of a
	// decision, to judge whether it bears on what changed, concerns those
	// changes, so telling it for one change does not tell it for another.
	Told map[string]map[string][]Told `json:"told,omitempty"`
	// lost is whether the tree's key no longer leads to the directory it
	// was made for (Work.verify), found each time the state is read.
	lost bool
}

// stale reports whether key, a path with its links resolved, no longer
// leads to the directory it was made for: it does not resolve to itself,
// as when a link is now in place of the directory or of one on the way,
// or no directory is there.
func stale(key string) bool {
	if r, err := corpus.Resolve(key); err != nil || r != key {
		return true
	}
	fi, err := os.Stat(key)
	return err != nil || !fi.IsDir()
}

// verify finds, each time the state is read, the trees whose key no longer
// leads to the directory it was made for. Nothing is recorded, observed or
// checked at such a key, since what is there is another directory, or
// none: that is told, an attempt to record or observe the tree there
// fails, and its changes stay until the key leads to its directory again.
func (w *Work) verify() {
	for root, tree := range w.Trees {
		tree.lost = stale(root)
	}
}

// gone says that the tree at root is not where its key leads (verify).
func gone(root string) string {
	return fmt.Sprintf("the directory observed, %s, cannot be reached at its path: the path leads elsewhere, nowhere, or through a directory that cannot be read", render.Word(root))
}

// gap adds why to the reasons part of the work went unobserved: each is a
// fact until the changes are settled, and a later one does not undo it.
func (t *Tree) gap(why string) {
	switch {
	case t.Gap == "":
		t.Gap = why
	case !strings.Contains(t.Gap, why):
		t.Gap += "; " + why
	}
}

// EndOfTurn is the key in Tree.Told of what the end of a turn told the
// main agent. It is kept apart from what the main agent was told after its
// commands: the end of a turn names what nobody read, even if the agent
// was told of it before.
const EndOfTurn = "end of turn"

// Restart is the start of a turn: every tree is recorded again, so that
// what changed between turns without being observed, such as the user's
// own edits, is not the work's. Changes not settled, and what was read and
// told about them, stay.
func (w *Work) Restart(ctx context.Context) {
	for root, tree := range w.Trees {
		tree.Met = false
		w.Meet(ctx, root)
	}
}

// Settle drops the changes of the tree at root, which the end of a turn
// checked to the end, and what agents read and were told while they were
// made: from now on only what is read and told afterwards counts for it.
// When each decision was last told stays.
func (w *Work) Settle(root string) {
	if tree := w.Trees[root]; tree != nil {
		tree.Changed, tree.Ended, tree.Gap = nil, nil, ""
		tree.Settled = time.Now()
		// The changes told are settled, but not when each decision was
		// told (Told.At): it orders what comes first after the tree is
		// settled too, or a tree settled at each end of a turn would put its
		// decisions before those of a tree never told.
		for _, ids := range tree.Told {
			for id, versions := range ids {
				kept := make([]Told, len(versions))
				for i, t := range versions {
					kept[i] = Told{Hash: t.Hash, At: t.At}
				}
				ids[id] = kept
			}
		}
	}
}

// Meet records the working tree of the corpus at root if it was not
// recorded in this turn. A directory outside Git is recorded as such, so it
// is not tried again; any other failure is kept in Failed and tried again
// the next time. A record taken after a failure leaves a Gap: the work
// until then was not observed, as does a tree that was in Git and no
// longer is.
func (w *Work) Meet(ctx context.Context, root string) {
	tree := w.Trees[root]
	switch {
	case tree != nil && tree.Met:
		return
	case tree != nil && tree.lost:
		tree.Failed = gone(root)
		return
	}
	if tree == nil {
		tree = &Tree{}
		if w.Trees == nil {
			w.Trees = map[string]*Tree{}
		}
		w.Trees[root] = tree
	}
	snap, err := worktree.Take(ctx, root, tree.Last)
	_, incomplete := errors.AsType[*worktree.Incomplete](err)
	if err != nil && !errors.Is(err, worktree.ErrNotGit) && !incomplete {
		tree.Failed = err.Error()
		return
	}
	if tree.Failed != "" {
		tree.gap(tree.Failed)
	}
	if errors.Is(err, worktree.ErrNotGit) && tree.Last != nil {
		tree.gap(fmt.Sprintf("%s was in a Git working tree and no longer is", render.Word(root)))
	}
	// A record that may not hold all of the tree is a record still: what
	// changes from what it holds is found, and what it may not hold is a
	// gap in what is observed.
	if incomplete {
		tree.gap(err.Error())
	}
	tree.Met, tree.Last, tree.Failed = true, snap, ""
}

// ErrNotMet is returned by Observe for a tree that had not been recorded
// in this turn, so that what changed in it until now is not known.
var ErrNotMet = errors.New("working tree not recorded")

// Observe compares the working tree of the corpus at root with the last
// observation and records the files that changed. Only a comparison that
// succeeded moves the last observation on. A tree outside Git has nothing
// to observe. A tree that could not be recorded is recorded now, if it can
// be, so that it is compared from now on, whatever hook comes next.
func (w *Work) Observe(ctx context.Context, root string) error {
	tree := w.Trees[root]
	switch {
	case tree == nil:
		return ErrNotMet
	case !tree.Met:
		w.Meet(ctx, root)
		return ErrNotMet
	case tree.lost:
		tree.Failed = gone(root)
		return errors.New(tree.Failed)
	case tree.Last == nil:
		tree.Failed = ""
		return nil
	}
	changed, now, err := worktree.Since(ctx, root, tree.Last)
	// What an observation found holds even when it could not find all:
	// the changes are kept, and what it could not see is a gap.
	if _, incomplete := errors.AsType[*worktree.Incomplete](err); incomplete {
		tree.gap(err.Error())
	} else if err != nil {
		tree.Failed = err.Error()
		return err
	}
	tree.Failed = ""
	tree.change(changed)
	tree.Last = now
	return nil
}

// change records the files one observation found changed: the observation
// gets the next number, and each file that number, which names its latest
// change. An observation that found nothing leaves every number as it is.
func (t *Tree) change(rels []string) {
	if len(rels) == 0 {
		return
	}
	t.Seq++
	if t.Changed == nil {
		t.Changed = map[string]uint64{}
	}
	for _, rel := range rels {
		t.Changed[rel] = t.Seq
	}
}

// ObserveAll observes every tree and returns the roots of those observed.
func (w *Work) ObserveAll(ctx context.Context) map[string]bool {
	observed := map[string]bool{}
	for root := range w.Trees {
		observed[root] = w.Observe(ctx, root) == nil
	}
	return observed
}

// Unobserved returns, per root, why work in its tree went or goes
// unobserved: its key leads elsewhere, the last attempt to record or
// observe it failed, or a gap was left that is not yet settled.
func (w *Work) Unobserved() map[string]string {
	out := map[string]string{}
	for root, tree := range w.Trees {
		why := cmp.Or(tree.Failed, tree.Gap)
		if tree.lost {
			why = gone(root)
		}
		if why != "" {
			out[root] = why
		}
	}
	return out
}

// Failing reports whether the tree at root cannot be observed now: the last
// attempt failed, or its key no longer leads to its directory. Telling it
// does not take it out of what Unobserved returns, unlike a gap alone,
// which an end of a turn that told it settles.
func (w *Work) Failing(root string) bool {
	tree := w.Trees[root]
	return tree != nil && (tree.Failed != "" || tree.lost)
}

// Roots returns the roots of the trees, sorted.
func (w *Work) Roots() []string {
	roots := make([]string, 0, len(w.Trees))
	for root := range w.Trees {
		roots = append(roots, root)
	}
	sort.Strings(roots)
	return roots
}

// Changed returns the changes of the tree at root to check, relative to
// the corpus root, sorted: none while its key leads to another directory,
// whose corpus is not the one they fall under (verify).
func (w *Work) Changed(root string) []string {
	var out []string
	if tree := w.Trees[root]; tree != nil && !tree.lost {
		for rel := range tree.Changed {
			out = append(out, rel)
		}
	}
	sort.Strings(out)
	return out
}

// Told is what an agent was told of one version of a decision: the changes,
// each a file with the number of its change (Tree.Changed), that it was
// told the decision covers, which decides whether a change still has to be
// told; and the number of the last delivery that told it (Work.Delivered),
// which decides what is told first when not all fits.
type Told struct {
	Hash    string            `json:"hash"`
	Changes map[string]uint64 `json:"changes"`
	At      uint64            `json:"at,omitempty"`
}

// TellOf records that agent was told that the latest changes of the files
// rels of the tree at root fall under the decision with this hash. Each
// context keeps the last maxHashes versions of a decision.
func (w *Work) TellOf(root, agent, id, hash string, rels []string) {
	tree := w.Trees[root]
	if tree == nil || len(rels) == 0 {
		return
	}
	if tree.Told == nil {
		tree.Told = map[string]map[string][]Told{}
	}
	if tree.Told[agent] == nil {
		tree.Told[agent] = map[string][]Told{}
	}
	versions := tree.Told[agent][id]
	i := slices.IndexFunc(versions, func(t Told) bool { return t.Hash == hash })
	t := Told{Hash: hash, Changes: map[string]uint64{}}
	if i >= 0 {
		t = versions[i]
		versions = slices.Delete(slices.Clone(versions), i, i+1)
		if t.Changes == nil { // settled
			t.Changes = map[string]uint64{}
		}
	}
	for _, rel := range rels {
		if seq, ok := tree.Changed[rel]; ok {
			t.Changes[rel] = seq
		}
	}
	w.Delivered++
	t.At = w.Delivered
	versions = append(versions, t)
	if len(versions) > maxHashes {
		versions = versions[len(versions)-maxHashes:]
	}
	tree.Told[agent][id] = versions
}

// ToldOf reports whether agent was told that the latest change of the file
// rel of the tree at root falls under the decision with this hash. Being
// told of another file's change, or of an earlier change of rel, does not
// count: what was told concerned that change.
func (w *Work) ToldOf(root, agent, id, hash, rel string) bool {
	tree := w.Trees[root]
	if tree == nil {
		return false
	}
	seq, ok := tree.Changed[rel]
	if !ok {
		return false
	}
	for _, t := range tree.Told[agent][id] {
		if t.Hash == hash {
			told, ok := t.Changes[rel]
			return ok && told == seq
		}
	}
	return false
}

// LastTold returns the number of the last delivery (Work.Delivered) that
// told agent of the decision with this hash for changes of the tree at
// root, or 0 if none did. Numbers of different trees compare.
func (w *Work) LastTold(root, agent, id, hash string) uint64 {
	if tree := w.Trees[root]; tree != nil {
		for _, t := range tree.Told[agent][id] {
			if t.Hash == hash {
				return t.At
			}
		}
	}
	return 0
}

// forget drops what agent was told in every tree. The end of a turn tells
// the main agent.
func (w *Work) forget(agent string) {
	for _, tree := range w.Trees {
		delete(tree.Told, agent)
		if agent == "" {
			delete(tree.Told, EndOfTurn)
		}
	}
}

// Context is what one agent context received.
type Context struct {
	Decisions map[string]Seen `json:"decisions"`
	// Problems holds, per corpus root, how far each problem the agent was
	// told of in this context reached it, by fingerprint (see Fingerprint).
	Problems map[string]map[string]Reach `json:"problems,omitempty"`
	// Sources holds, per corpus root, the outside sources current work
	// refers to that the agent was told need examining, each with what it
	// was told of it, so that it is told again only when that changes.
	Sources map[string]map[string]string `json:"sources,omitempty"`
}

// ToldSource reports whether the agent was told what of the source name
// in the corpus at root.
func (c *Context) ToldSource(root, name, what string) bool {
	return c.Sources[root][name] == what
}

// TellSource records that the agent was told what of the source name in
// the corpus at root.
func (c *Context) TellSource(root, name, what string) {
	if c.Sources == nil {
		c.Sources = map[string]map[string]string{}
	}
	if c.Sources[root] == nil {
		c.Sources[root] = map[string]string{}
	}
	c.Sources[root][name] = what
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
	Work   Work                `json:"work"`
}

// Root returns the path under which s keeps what concerns the repository at
// dir: the one it already keeps that is the same directory, whichever path
// reached it, through a symbolic link or in another case, or else dir with
// its symbolic links resolved. A key is kept for the session and its tree
// is observed through it, so it must lead to the same directory as long as
// it is kept: a link on the way could be pointed elsewhere, or removed,
// and the key would then observe another repository's tree, or none.
// Sameness is the file system's (os.SameFile), not a spelling, so it needs
// no name to be read; a directory that cannot be looked at is kept under
// the path given, which is at worst a second key for it.
func (s *State) Root(dir string) string {
	if r, err := corpus.Resolve(dir); err == nil {
		dir = r
	}
	known := slices.Collect(maps.Keys(s.Work.Trees))
	known = append(known, s.Turn.Roots...)
	for _, c := range append([]*Context{&s.Context}, slices.Collect(maps.Values(s.Agents))...) {
		known = slices.AppendSeq(known, maps.Keys(c.Problems))
	}
	if slices.Contains(known, dir) {
		return dir
	}
	slices.Sort(known)
	for _, k := range slices.Compact(known) {
		// A key whose path now goes through a link, put in place of the
		// directory or of one on the way, no longer leads to the directory
		// it was made for, and is not where any path leads.
		if !stale(k) && corpus.SameDir(k, dir) {
			return k
		}
	}
	return dir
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

// EndAgent forgets the context of a subagent that finished. What it held
// still counts for the changes of every tree until they are settled.
func (s *State) EndAgent(id string) { s.endAgent(id, time.Now()) }

// endAgent forgets the context of a subagent that ended at the time at.
// What it held counts for the changes of each tree not settled since: the
// changes settled after it ended, and those found after, were not its.
func (s *State) endAgent(id string, at time.Time) {
	if c := s.Agents[id]; c != nil {
		for _, tree := range s.Work.Trees {
			if tree.Settled.After(at) {
				continue
			}
			for d, seen := range c.Decisions {
				for _, h := range seen.Explained {
					if tree.Ended == nil {
						tree.Ended = map[string]Hashes{}
					}
					tree.Ended[d] = tree.Ended[d].With(h)
				}
			}
		}
	}
	delete(s.Agents, id)
	s.Work.forget(id)
}

// ExplainedByAnyone reports whether a context that still exists holds this
// explanation, or an agent held it when it ended since the changes of the
// tree at root were last settled. A change made through a shell
// command cannot be traced to the context that made it, so the end of a
// turn asks only whether anyone working on it read the decision.
func (s *State) ExplainedByAnyone(root, id, hash string) bool {
	if s.Explained(id, hash) {
		return true
	}
	for _, c := range s.Agents {
		if c.Explained(id, hash) {
			return true
		}
	}
	tree := s.Work.Trees[root]
	return tree != nil && tree.Ended[id].Has(hash)
}

// NextEpoch forgets every delivery to the context of agent ("" for the
// main agent): after compaction it may no longer hold them, including what
// it read and was told while the work was done. Other contexts keep
// theirs.
func (s *State) NextEpoch(agent string) {
	if agent == "" {
		s.Epoch++
		s.Context = Context{Decisions: map[string]Seen{}}
	} else {
		delete(s.Agents, agent)
	}
	s.Work.forget(agent)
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
	fields := []string{d.Code, strconv.Itoa(len(d.Subjects))}
	fields = append(fields, d.Subjects...)
	fields = append(fields, strconv.Itoa(len(d.Violations)))
	fields = append(fields, d.Violations...)
	sum := digest.Fields(append(fields, d.Message)...)
	return hex.EncodeToString(sum[:16])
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

// Loaded drops, in every context, the problems corpus c no longer has. A
// fixed problem is fixed for every agent, whichever hook read the corpus,
// so it is told again if it comes back. While a record file cannot be
// read, a problem missing may be one it holds, not one fixed, and none is
// dropped.
func (s *State) Loaded(c *corpus.Corpus) {
	if len(c.Unreadable()) > 0 {
		return
	}
	s.Context.Forget(c.Root, c.Diagnostics)
	for _, a := range s.Agents {
		a.Forget(c.Root, c.Diagnostics)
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
// set, else chroniclr/sessions under the user's cache directory. A relative
// one is refused: hooks run in the directory the agent is in, so it would
// name another directory, and so another state, as the agent moves.
func Dir() (string, error) {
	if d := os.Getenv("CHRONICLR_STATE_DIR"); d != "" {
		if !filepath.IsAbs(d) {
			return "", fmt.Errorf("CHRONICLR_STATE_DIR must be an absolute path, not %s", render.PathWord(d))
		}
		return d, nil
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cache, "chroniclr", "sessions"), nil
}

// Update loads the state of a session under an exclusive lock, applies fn
// and stores the result atomically. Concurrent hooks are serialized; one
// that does not have the lock once ctx is done fails without reading or
// storing anything. ctx bounds the wait alone, never fn or the storing. When
// create is false and the session has no state yet, fn is not called: a
// session that never met a corpus has nothing to track.
func Update(ctx context.Context, sessionID string, create bool, fn func(*State) error) error {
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
	lockPath := filepath.Join(dir, sessionID+".lock")
	release, err := filelock.Lock(ctx, lockPath)
	if err != nil {
		return fmt.Errorf("the session's lock %s: %w", render.PathWord(lockPath), err)
	}
	defer release()
	s, err := read(data)
	lost := errors.Is(err, ErrLost)
	if err != nil && !lost {
		return err
	}
	s.Work.verify()
	happened, files, err := events(dir, sessionID)
	if err != nil {
		return err
	}
	for _, e := range happened {
		s.apply(e)
	}
	if err := fn(s); err != nil {
		return err
	}
	if err := write(data, s); err != nil {
		return err
	}
	// An event left behind is applied again by the next update, which
	// forgets more than it need, never less.
	for _, f := range files {
		os.Remove(f)
	}
	if lost {
		return ErrLost
	}
	return nil
}

// An event is what happened to a context whose loss would leave the state
// taking it to hold what it may no longer hold: a context reset, after
// which it forgets what it read, and a subagent's end, after which its
// context is gone. Every other fact a hook fails to record errs toward
// telling the agent again. A hook records an event in a file of its own,
// written without the session's lock, before it updates the state, so a
// hook that cannot have the lock or save the state leaves it to the next
// update, which applies every event recorded before it read the state.
type event struct {
	// Kind is "reset" or "end".
	Kind string `json:"kind"`
	// Agent is the agent whose context it concerns, "" for the main agent.
	Agent string `json:"agent"`
	// At is when it happened.
	At time.Time `json:"at"`
}

// eventInfix is between a session's ID and what tells its event files
// apart.
const eventInfix = ".event."

// Reset records that the context of agent ("" for the main agent) was
// reset, as by compaction: the next update of the session's state forgets
// what it received (NextEpoch).
func Reset(sessionID, agent string) error {
	return record(sessionID, event{Kind: "reset", Agent: agent, At: time.Now()})
}

// End records that the subagent agent ended: the next update of the
// session's state forgets its context (EndAgent).
func End(sessionID, agent string) error {
	return record(sessionID, event{Kind: "end", Agent: agent, At: time.Now()})
}

func record(sessionID string, e event) error {
	if !safeID.MatchString(sessionID) {
		return fmt.Errorf("unusable session id %q", sessionID)
	}
	dir, err := Dir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	var id [8]byte
	rand.Read(id[:])
	return filelock.WriteAtomic(filepath.Join(dir, sessionID+eventInfix+hex.EncodeToString(id[:])), raw)
}

// events returns the events recorded for the session, in the order they
// happened, with their files. One that cannot be read fails: whether a
// context was reset would not be known.
func events(dir, sessionID string) ([]event, []string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	var out []event
	var files []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), sessionID+eventInfix) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		raw, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue // applied by another update meanwhile
		}
		var ev event
		if err == nil {
			err = json.Unmarshal(raw, &ev)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("an event of the session, %s: %w", render.PathWord(path), err)
		}
		out = append(out, ev)
		files = append(files, path)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out, files, nil
}

// apply applies to s what happened in e.
func (s *State) apply(e event) {
	switch e.Kind {
	case "reset":
		s.NextEpoch(e.Agent)
	case "end":
		s.endAgent(e.Agent, e.At)
	}
}

// ErrLost says the state could not be read and was started over. The hook
// still does its work; what was lost is what earlier hooks of the session
// knew, which the agent and the person are told.
var ErrLost = errors.New("the session's state could not be read and was started over, so changes observed earlier in this session are no longer known")

// Prune removes the state of sessions whose state file has not changed for
// longer than age, and their events. Each session is removed under its own
// lock, after checking its age again, and the lock file goes last while
// still held; filelock.Lock notices a removed lock file, so a hook that was
// waiting for it locks a fresh one instead. Pruning is upkeep, which can be
// done at any later start: it waits for no lock, and a session whose lock
// another holds is left for a later prune.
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
		case strings.HasPrefix(name, filelock.TempPrefix), strings.HasPrefix(name, ".state-"), strings.Contains(name, eventInfix):
			// A temporary file left by a hook that died mid-write, .state-
			// being the prefix earlier releases wrote, or an event of a
			// session no update has come for since.
			if old(path) {
				os.Remove(path)
			}
		case strings.HasSuffix(name, ".json"):
			sid := strings.TrimSuffix(name, ".json")
			if !safeID.MatchString(sid) || !old(path) {
				continue
			}
			lockPath := filepath.Join(dir, sid+".lock")
			pruneLocking(sid)
			release, err := filelock.TryLock(lockPath)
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

// pruneLocking is called with a session Prune found idle, before it takes
// the session's lock; tests use it to be active at that moment.
var pruneLocking = func(sid string) {}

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
		// repeated notices and reads, and the changes observed so far.
		return &State{Context: Context{Decisions: map[string]Seen{}}}, ErrLost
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
	return filelock.WriteAtomic(path, raw)
}
