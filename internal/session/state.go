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
	"bytes"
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

// Turn tracks one prompt and the responses that follow it. Each of its
// facts is kept with when it happened, and a fact older than the turn's
// start belongs to an earlier turn: a turn's start and an edit tell the
// same whichever is applied first (Event), as do applying one twice.
type Turn struct {
	// Started is when the turn's prompt was submitted.
	Started time.Time `json:"started,omitzero"`
	// EditedAt is when code was last found edited in the turn, or zero.
	EditedAt time.Time `json:"editedAt,omitzero"`
	// AskedAt is when the end of the turn asked whether to record, or
	// zero: it asks once per turn.
	AskedAt time.Time `json:"askedAt,omitzero"`
	// RootsAt holds the repositories whose code the turn edited, each with
	// when it was last found edited.
	RootsAt map[string]time.Time `json:"rootsAt,omitempty"`
}

// start starts the turn whose prompt was submitted at at, unless a later
// one started: what happened before it belongs to the turn before.
func (t *Turn) start(at time.Time) {
	if !at.After(t.Started) {
		return
	}
	t.Started = at
	if t.EditedAt.Before(at) {
		t.EditedAt = time.Time{}
	}
	if t.AskedAt.Before(at) {
		t.AskedAt = time.Time{}
	}
	maps.DeleteFunc(t.RootsAt, func(_ string, when time.Time) bool { return when.Before(at) })
}

// Mark records that code of the repository at root was found edited at
// at, unless that was before the turn started.
func (t *Turn) Mark(root string, at time.Time) {
	if at.Before(t.Started) {
		return
	}
	if at.After(t.EditedAt) {
		t.EditedAt = at
	}
	if t.RootsAt == nil {
		t.RootsAt = map[string]time.Time{}
	}
	if at.After(t.RootsAt[root]) {
		t.RootsAt[root] = at
	}
}

// Ask records that the end of the turn asked, at at.
func (t *Turn) Ask(at time.Time) {
	if at.After(t.AskedAt) {
		t.AskedAt = at
	}
}

// Edited reports whether code was found edited in the turn.
func (t *Turn) Edited() bool { return !t.EditedAt.IsZero() }

// Asked reports whether the end of the turn asked.
func (t *Turn) Asked() bool { return !t.AskedAt.IsZero() }

// Roots returns the repositories whose code the turn edited, in order.
func (t *Turn) Roots() []string { return slices.Sorted(maps.Keys(t.RootsAt)) }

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
	// Since is when the record the tree has been observed from without a
	// break began, or zero: every change made since is found, or is a
	// gap. A hook that could not record the tree before the agent acted
	// leaves a gap when the tree has not been observed since before then
	// (Event.Unmet).
	Since time.Time `json:"since,omitzero"`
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
	began := time.Now()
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
	tree.Met, tree.Last, tree.Failed, tree.Since = true, snap, "", began
}

// unmet is that a hook was to record the tree at root at the time at,
// before the agent acted, and could not, for why. When the tree has not
// been observed from a record taken before then, what the agent changed
// in it until a record was taken is not known, which is a gap. A tree
// outside Git has nothing observed to miss.
func (w *Work) unmet(root string, at time.Time, why string) {
	tree := w.Trees[root]
	switch {
	case tree == nil:
		tree = &Tree{}
		if w.Trees == nil {
			w.Trees = map[string]*Tree{}
		}
		w.Trees[root] = tree
	case tree.Met && tree.Last == nil && tree.Failed == "" && !tree.lost:
		return // outside Git
	case !tree.Since.IsZero() && !tree.Since.After(at):
		return
	}
	tree.gap(why)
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
	// Reset is when the context was last reset, or zero: it holds nothing
	// received before then (Event).
	Reset     time.Time       `json:"reset,omitzero"`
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
	// Ended holds the subagents that ended, with when: a fact of one that
	// comes later, applied late (Event), does not bring its context back.
	Ended map[string]time.Time `json:"ended,omitempty"`
	// Floor is when what every context received before was forgotten, or
	// zero: the state was started over (ErrLost), or an event could not be
	// read (ErrEventUnread). Nothing received before then counts.
	Floor time.Time `json:"floor,omitzero"`
	Turn  Turn      `json:"turn"`
	Work  Work      `json:"work"`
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
	known = append(known, s.Turn.Roots()...)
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
	if _, ended := s.Ended[id]; ended {
		return
	}
	if s.Ended == nil {
		s.Ended = map[string]time.Time{}
	}
	s.Ended[id] = at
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
func (s *State) NextEpoch(agent string) { s.reset(agent, time.Now()) }

// reset forgets what the context of agent received before at, unless it
// was reset since or, for a subagent, ended: applied again, or after a
// later reset, it forgets nothing more.
func (s *State) reset(agent string, at time.Time) {
	if _, ended := s.Ended[agent]; ended && agent != "" {
		return
	}
	if c := s.peek(agent); c != nil && !at.After(c.Reset) {
		return
	}
	fresh := Context{Reset: at, Decisions: map[string]Seen{}}
	if agent == "" {
		s.Epoch++
		s.Context = fresh
	} else {
		if s.Agents == nil {
			s.Agents = map[string]*Context{}
		}
		s.Agents[agent] = &fresh
	}
	s.Work.forget(agent)
}

// peek returns the context of agent, or nil for a subagent that has none.
func (s *State) peek(agent string) *Context {
	if agent == "" {
		return &s.Context
	}
	return s.Agents[agent]
}

// receive records that agent received the summary of an explanation at
// at, unless its context was reset since, every context forgot since, or
// the subagent ended.
func (s *State) receive(agent string, r Receipt, at time.Time) {
	if _, ended := s.Ended[agent]; ended && agent != "" {
		return
	}
	if at.Before(s.Floor) {
		return
	}
	if c := s.peek(agent); c != nil && at.Before(c.Reset) {
		return
	}
	s.Agent(agent).Receive(r.Decision, r.Hash)
}

// forgetAll forgets what every context received before at, and what
// agents that ended before then held, and takes every fact of the turn
// and of the work that could have been lost with it to tell more: the
// turn edited code and has not asked, and every tree has a gap, for why.
// Applied again, it forgets nothing received or held since: each reset
// forgets only what is older than it, and what ended agents held is
// forgotten only when the floor rises.
func (s *State) forgetAll(at time.Time, why string) {
	if at.After(s.Floor) {
		s.Floor = at
		for _, tree := range s.Work.Trees {
			tree.Ended = nil
			tree.gap(why)
		}
	}
	s.reset("", at)
	for _, agent := range slices.Sorted(maps.Keys(s.Agents)) {
		s.reset(agent, at)
	}
	if at.After(s.Turn.EditedAt) {
		s.Turn.EditedAt = at
	}
	if s.Turn.AskedAt.Before(at) {
		s.Turn.AskedAt = time.Time{}
	}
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

// Update loads the state of a session under an exclusive lock, applies
// what happened in the session's conversation (Event), then fn, and
// stores the result atomically. Concurrent hooks are serialized; one that
// does not have the lock once ctx is done fails without reading or
// storing anything. ctx bounds the wait alone, never fn or the storing.
// When create is false and the session has no state yet, fn is not
// called: a session that never met a corpus has nothing to track.
//
// e is what the hook witnessed. It is recorded first, apart from the
// state and without its lock (record), unless the session has neither a
// state nor events and the hook may not create one, when what it tells
// concerns nothing kept. Every update applies every event recorded for
// the session, e among them, and removes their files once the state is
// saved; one whose recording failed is applied by its own update. What e
// says the hook was to record before the agent acted (Event.Unmet) is
// recorded only when this update does not save. The error says when what
// the hook witnessed is lost with it.
//
// Notes are facts the hook tells, not failures: they come with the state
// saved.
func Update(ctx context.Context, sessionID string, create bool, e Event, fn func(*State) error) (Notes, error) {
	if !safeID.MatchString(sessionID) {
		return Notes{}, fmt.Errorf("unusable session id %q", sessionID)
	}
	dir, err := Dir()
	if err != nil {
		return Notes{}, err
	}
	data := filepath.Join(dir, sessionID+".json")
	_, err = os.Stat(data)
	exists := err == nil
	if !create && !exists && !hasEvents(dir, sessionID) {
		return Notes{}, nil
	}
	if e.At.IsZero() {
		e.At = time.Now()
	}
	seen, unmet := e.split()
	var unrecorded error
	if !seen.empty() {
		unrecorded = record(dir, sessionID, seen)
	}
	notes, err := update(ctx, dir, sessionID, create || exists, seen, unrecorded, fn)
	if err == nil {
		return notes, nil
	}
	if !unmet.empty() {
		unmet.Why = fmt.Sprintf("the trees were to be recorded before the agent acted, at %s, and could not be: %v", unmet.At.Format(time.RFC3339), err)
		if rerr := record(dir, sessionID, unmet); rerr != nil {
			err = fmt.Errorf("%w; and that the trees could not be recorded before the agent acted could not be kept, so a change made then may go unnoticed: %v", err, rerr)
		}
	}
	if unrecorded != nil {
		err = fmt.Errorf("%w; and what the hook witnessed could not be kept apart either, so a later hook will not know it: %v", err, unrecorded)
	}
	return Notes{}, err
}

// Notes are what an update tells besides what fn returns.
type Notes struct {
	// Lost is that the state could not be read and was started over
	// (ErrLost).
	Lost bool
	// Unread is that an event could not be read and was applied as the
	// most it could have meant (ErrEventUnread).
	Unread bool
}

// update is Update once e is recorded, or failed to be (unrecorded).
func update(ctx context.Context, dir, sessionID string, create bool, e Event, unrecorded error, fn func(*State) error) (Notes, error) {
	data := filepath.Join(dir, sessionID+".json")
	if !create {
		return Notes{}, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Notes{}, err
	}
	lockPath := filepath.Join(dir, sessionID+".lock")
	release, err := filelock.Lock(ctx, lockPath)
	if err != nil {
		return Notes{}, fmt.Errorf("the session's lock %s: %w", render.PathWord(lockPath), err)
	}
	defer release()
	var notes Notes
	s, err := read(data)
	if errors.Is(err, ErrLost) {
		// Nothing a context received before counts, whatever events
		// are left to apply.
		notes.Lost, s.Floor = true, time.Now()
	} else if err != nil {
		return Notes{}, err
	}
	s.Work.verify()
	happened, err := events(dir, sessionID, true)
	if err != nil {
		return Notes{}, err
	}
	if unrecorded != nil && !e.empty() {
		happened = inOrder(append(happened, recorded{Event: e}))
	}
	for _, h := range happened {
		notes.Unread = notes.Unread || h.unread
		s.apply(h.Event)
	}
	if err := fn(s); err != nil {
		return Notes{}, err
	}
	if err := write(data, s); err != nil {
		return Notes{}, err
	}
	// An event left behind is applied again by a later update, which
	// changes nothing that tells less (Event).
	removeEvents(happened, nil)
	return notes, nil
}

// Event is what a hook witnessed of the session's conversation, which no
// later hook can learn: a context reset, a subagent's end, a prompt, a
// summary received, a file edited with an edit tool. Every other fact
// the state keeps is observed again from the working trees and the
// records by a later hook, or is a record of what a hook's own output
// contained, whose loss errs toward telling again. A hook records its
// event in a file of its own before it takes the session's lock, so a
// hook that cannot have the lock or save the state leaves it to the next
// update.
//
// Events are applied in the order they happened. Every update applies
// the events it finds in the order of their times, and an event's file is
// there from when it happened, so an update that finds a later event of
// an agent finds every earlier one not yet applied: an agent's hooks come
// one after another, each recording its event before it updates. What an
// event undoes it undoes in that order: a reset forgets what its context
// received, then an end gives what the context still holds to the trees.
// An event applied again, as when its file could not be removed, changes
// nothing, since each fact is kept with when it happened: a reset forgets
// only what came before it and not after a later reset, a receipt from
// before a reset, a floor or a subagent's end is dropped, an end is
// applied once, a turn's start drops only what came before it, and an
// edit before the turn's start belongs to the turn before, and an
// unreadable event forgets and gives gaps only when it raises the floor.
// The one fact applied again that can tell more is a missed record: once
// its tree was settled, the tree gets the gap again. An event's file is
// removed only after every earlier one's (removeEvents), so one left
// behind keeps every later event with it, whatever else is lost. Facts of
// different agents, the turn and the edits that may fall in it included,
// leave the same state in either order. The order is the system clock's:
// a clock set back between two hooks of one agent can apply them out of
// order.
type Event struct {
	// At is when the hook witnessed it.
	At time.Time `json:"at"`
	// Agent is the agent whose hook witnessed it, "" for the main agent.
	Agent string `json:"agent,omitempty"`
	// Reset is that the agent's context was reset, as by compaction.
	Reset bool `json:"reset,omitempty"`
	// End is that the subagent ended.
	End bool `json:"end,omitempty"`
	// Turn is that a prompt was submitted.
	Turn bool `json:"turn,omitempty"`
	// Received are the summaries of explanations the agent received.
	Received []Receipt `json:"received,omitempty"`
	// Edited are the repositories whose code the agent edited with an
	// edit tool.
	Edited []string `json:"edited,omitempty"`
	// Unmet are the repositories whose working trees the hook was to
	// record before the agent acted and could not, for Why. Only a hook
	// that could not save records it, after it failed: one still waiting
	// for the lock has not failed.
	Unmet []string `json:"unmet,omitempty"`
	Why   string   `json:"why,omitempty"`
	// unread is that the event's file could not be read, or did not hold
	// an event (ErrEventUnread).
	unread bool
}

// Receipt is the summary of an explanation an agent received.
type Receipt struct {
	Decision string `json:"decision"`
	Hash     string `json:"hash"`
}

// split returns what e says happened, recorded first, and what it says
// the hook was to record, recorded only on failure.
func (e Event) split() (seen, unmet Event) {
	seen, unmet = e, Event{At: e.At, Agent: e.Agent, Unmet: e.Unmet}
	seen.Unmet, seen.Why = nil, ""
	return seen, unmet
}

func (e Event) empty() bool {
	return !e.Reset && !e.End && !e.Turn && len(e.Received) == 0 && len(e.Edited) == 0 && len(e.Unmet) == 0
}

// valid reports whether e is an event at all: a time, an agent that can
// be one, at least one fact, and facts that fit together.
func (e Event) valid() bool {
	ok := !e.At.IsZero() && !e.empty() &&
		(e.Agent == "" || safeID.MatchString(e.Agent)) &&
		!(e.End && e.Agent == "") &&
		(len(e.Unmet) == 0) == (e.Why == "")
	for _, r := range e.Received {
		ok = ok && r.Decision != "" && r.Hash != ""
	}
	for _, root := range slices.Concat(e.Edited, e.Unmet) {
		ok = ok && filepath.IsAbs(root)
	}
	return ok
}

// apply applies to s what happened in e (Event).
func (s *State) apply(e Event) {
	if e.unread {
		s.forgetAll(e.At, ErrEventUnread.Error())
		return
	}
	if e.Reset {
		s.reset(e.Agent, e.At)
	}
	for _, r := range e.Received {
		s.receive(e.Agent, r, e.At)
	}
	if e.End {
		s.endAgent(e.Agent, e.At)
	}
	if e.Turn {
		s.Turn.start(e.At)
	}
	for _, root := range e.Edited {
		s.Turn.Mark(s.Root(root), e.At)
	}
	for _, root := range e.Unmet {
		s.Work.unmet(s.Root(root), e.At, e.Why)
	}
}

// eventInfix is between a session's ID and what tells its event files
// apart.
const eventInfix = ".event."

func record(dir, sessionID string, e Event) error {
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

// hasEvents reports whether events are recorded for the session, or
// whether that cannot be told.
func hasEvents(dir, sessionID string) bool {
	found, err := events(dir, sessionID, false)
	return len(found) > 0 || err != nil && !errors.Is(err, fs.ErrNotExist)
}

// recorded is an event with the file it was recorded in, none for one
// that could not be recorded.
type recorded struct {
	Event
	path string
}

// events returns the events recorded for the session, in the order they
// happened, each read if read and only listed if not.
func events(dir, sessionID string, read bool) ([]recorded, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []recorded
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), sessionID+eventInfix) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if !read {
			out = append(out, recorded{path: path})
			continue
		}
		raw, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue // applied by another update meanwhile
		}
		ev, ok := decode(raw)
		if err != nil || !ok {
			ev = Event{At: time.Now(), unread: true}
			if fi, err := e.Info(); err == nil {
				ev.At = fi.ModTime()
			}
		}
		out = append(out, recorded{ev, path})
	}
	return inOrder(out), nil
}

// removeFile removes an event's file; tests make it fail.
var removeFile = os.Remove

// inOrder sorts events in the order they happened (Event).
func inOrder(es []recorded) []recorded {
	slices.SortStableFunc(es, func(a, b recorded) int { return a.At.Compare(b.At) })
	return es
}

// removeEvents removes the files of events, given in the order they
// happened, in that order, and stops at the first it cannot remove or
// that ok, if given, refuses. Every remover of events removes them so,
// the one rule that keeps every event an event left behind could be
// undone by: no event is ever gone while an earlier one is left, so what
// is left of a session, its state removed too, undoes nothing it lacks
// (removeSession). It reports whether every file is gone.
func removeEvents(es []recorded, ok func(path string) bool) bool {
	for _, e := range es {
		if e.path == "" {
			continue
		}
		if ok != nil && !ok(e.path) {
			return false
		}
		if err := removeFile(e.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false
		}
	}
	return true
}

// decode reads one event, and reports whether raw holds one and nothing
// else.
func decode(raw []byte) (Event, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var e Event
	if err := d.Decode(&e); err != nil || d.More() {
		return Event{}, false
	}
	return e, e.valid()
}

// ErrLost says the state could not be read and was started over. The hook
// still does its work; what was lost is what earlier hooks of the session
// knew, which the agent and the person are told.
var ErrLost = errors.New("the session's state could not be read and was started over, so changes observed earlier in this session are no longer known")

// ErrEventUnread says an event of the session could not be read, so what
// it said happened to an agent's context, its turn or its work is not
// known: every context forgets what it received, the turn counts as
// having edited code and not asked, and every working tree as not
// observed in full.
var ErrEventUnread = errors.New("a record of what happened in this session could not be read, so what every agent read before is forgotten and part of the work may have gone unobserved")

// Prune removes, as a whole, each session none of whose files, its state
// and its events, has changed for longer than age. A session is removed
// under its own lock, taken without waiting: a session whose lock
// another holds is left for a later prune. Under it each file is checked
// again and only the files checked are removed, its state first, then its
// events in the order they happened, so that a prune cut short leaves
// nothing an earlier event would have undone (removeSession), and its
// lock file last, as filelock.RemoveHeld can on the system:
// filelock.Lock notices a removed lock file, so a hook that was waiting
// for it locks a fresh one instead. An event recorded meanwhile stays,
// and is applied to the session's next state; a lock file left alone, as
// where it could not be removed, goes at a later prune. Pruning is upkeep,
// which any later start can do.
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
	sessions := map[string][]string{}
	for _, e := range entries {
		name := e.Name()
		path := filepath.Join(dir, name)
		switch {
		case strings.HasPrefix(name, filelock.TempPrefix), strings.HasPrefix(name, ".state-"):
			// A temporary file left by a hook that died mid-write,
			// .state- being the prefix earlier releases wrote.
			if old(path) {
				os.Remove(path)
			}
		case strings.HasSuffix(name, ".json"), strings.Contains(name, eventInfix):
			sid, _, _ := strings.Cut(name, ".")
			if safeID.MatchString(sid) {
				sessions[sid] = append(sessions[sid], path)
			}
		case strings.HasSuffix(name, ".lock"):
			// Taking a lock does not touch its file, so its age says
			// nothing; a lock left without its session's state and events,
			// as where it could not be removed while held, goes with them.
			if sid := strings.TrimSuffix(name, ".lock"); safeID.MatchString(sid) && sessions[sid] == nil {
				sessions[sid] = []string{}
			}
		}
	}
	for _, sid := range slices.Sorted(maps.Keys(sessions)) {
		files := sessions[sid]
		if !all(files, old) {
			continue
		}
		lockPath := filepath.Join(dir, sid+".lock")
		pruneLocking(sid)
		release, err := filelock.TryLock(lockPath)
		if err != nil {
			continue
		}
		if !all(files, old) || !removeSession(dir, sid, files) {
			release()
			continue
		}
		filelock.RemoveHeld(lockPath, release)
	}
}

// removeSession removes, of files, the session's state, then its events
// in the order they happened, and stops at the first it cannot remove,
// or at an event it did not check, recorded since. Whatever is left is
// then a state with every event since it, or the latest events alone,
// which a state started over applies with nothing they would have
// undone missing. It reports whether every file of the session is gone.
func removeSession(dir, sid string, files []string) bool {
	checked := map[string]bool{}
	for _, f := range files {
		checked[f] = true
	}
	removed := func(f string) bool {
		err := os.Remove(f)
		return err == nil || errors.Is(err, fs.ErrNotExist)
	}
	if data := filepath.Join(dir, sid+".json"); checked[data] && !removed(data) {
		return false
	}
	happened, err := events(dir, sid, true)
	return err == nil && removeEvents(happened, func(path string) bool { return checked[path] })
}

func all(files []string, ok func(string) bool) bool {
	return !slices.ContainsFunc(files, func(f string) bool { return !ok(f) })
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
