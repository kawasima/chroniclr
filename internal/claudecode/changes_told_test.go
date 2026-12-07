package claudecode

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/query"
	"github.com/kawasima/chroniclr/internal/render"
	"github.com/kawasima/chroniclr/internal/session"
)

// listedLine is a decision's line in a check's notice: its ID and the
// files it names.
var listedLine = regexp.MustCompile(`(?m)^- (D-[0-9A-Z]+) .*\(changed: (.*)\)$`)

// listed returns, per decision a notice lists, the files its line names.
func listed(out string) map[string]string {
	got := map[string]string{}
	for _, m := range listedLine.FindAllStringSubmatch(out, -1) {
		got[m[1]] = m[2]
	}
	return got
}

// Issue #6, review of PR #22: a check after a change asks whether each
// decision bears on the changes it lists, so what reached an agent is
// recorded per change of each file. A later change of a file brings up the
// decisions covering it again, naming only the files changed since; a
// decision read is not brought up again, whatever changes; and a decision
// an edit of one file would require and of another would not is one entry
// with both files, whose delivery counts for both. Shell commands and the
// end of a turn check alike.
func TestACheckTellsADecisionAgainForEachChangeItCovers(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	hot := binding(t, root, render.MaxRequired)
	// Required within the eight for src/ast/Node.java, with the preferred
	// decision; beyond them for src/hot/A.java, after the eight there.
	const wide = "D-ZZZZZZZZZZZZ"
	mustCreate(t, root, "Q-ZZZZZZZZZZZZ", &decision.Question{ID: "Q-ZZZZZZZZZZZZ", Text: "q", Recorded: rec})
	d := newDecision(wide, decision.ForceRequired, "src/**")
	d.Question = "Q-ZZZZZZZZZZZZ"
	mustCreate(t, root, wide, d)
	e, err := query.Explain(corpus.Load(root), preferredID)
	if err != nil {
		t.Fatal(err)
	}
	const node, a = "src/ast/Node.java", "src/hot/A.java"
	coversA := map[string]string{wide: a}
	for _, id := range hot {
		coversA[id] = a
	}
	h := &handler{input: &Input{Cwd: root}}
	for _, who := range []string{"", session.EndOfTurn} {
		for name, c := range map[string]struct {
			// between runs after the first check, before the second.
			between func(s *session.State, tree *session.Tree)
			// want is what the second check lists, per decision.
			want map[string]string
		}{
			"nothing changed since": {
				between: func(*session.State, *session.Tree) {},
				want:    map[string]string{},
			},
			"the same file changed again": {
				between: func(_ *session.State, tree *session.Tree) { tree.Seq++; tree.Changed[node] = tree.Seq },
				want:    map[string]string{preferredID: node, wide: node},
			},
			"a decision read": {
				between: func(s *session.State, tree *session.Tree) {
					s.Context.Receive(preferredID, e.ContentHash())
					tree.Seq++
					tree.Changed[node] = tree.Seq
				},
				want: map[string]string{wide: node},
			},
			"the file beyond the eight changed again": {
				between: func(_ *session.State, tree *session.Tree) { tree.Seq++; tree.Changed[a] = tree.Seq },
				want:    coversA,
			},
		} {
			t.Run(who+"/"+name, func(t *testing.T) {
				tree := &session.Tree{Met: true, Seq: 1, Changed: map[string]uint64{node: 1, a: 1}}
				s := &session.State{Work: session.Work{Trees: map[string]*session.Tree{root: tree}}}
				s.Context.Decisions = map[string]session.Seen{}
				read := func(_, id, hash string) bool { return s.Context.Explained(id, hash) }
				if who == session.EndOfTurn {
					read = s.ExplainedByAnyone
				}
				aud := audience{told: who, ctx: &s.Context, read: read, heading: "Heading", howToRead: "and check."}
				check := func() map[string]string {
					n := &notice{limit: HookBudget}
					h.checkChanges(s, n, map[string]bool{root: true}, aud, nil)
					return listed(n.String())
				}
				first := check()
				if first[wide] != node+", "+a || first[preferredID] != node || len(first) != len(hot)+2 {
					t.Fatalf("first check listed %v", first)
				}
				c.between(s, tree)
				got := check()
				if len(got) != len(c.want) {
					t.Fatalf("second check listed %v, want %v", got, c.want)
				}
				for id, files := range c.want {
					if got[id] != files {
						t.Fatalf("second check listed %v, want %v", got, c.want)
					}
				}
			})
		}
	}
}

// Reviews of PR #22, second and third rounds: while changes go on, every
// decision covering them reaches the agent within as many checks as there
// are such decisions, with room for one in each check. The order is by when
// a decision was last told, never by the changes it was told for: not by a
// file's change number, which the third case would let a decision with a
// new file at every check keep first, nor across trees, whose numbers are
// apart. At the end of a turn a tree told in full is settled, and when its
// decisions were told stays: settling it does not put them first again.
// The room is the least in which a check delivers a decision of any one
// tree, so that whichever decision comes first fits.
func TestEveryDecisionIsToldWhileChangesGoOn(t *testing.T) {
	t.Parallel()
	const hot, node = "src/hot/A.java", "src/ast/Node.java"
	change := func(tree *session.Tree, rel string) {
		if tree.Changed == nil { // settled
			tree.Changed = map[string]uint64{}
		}
		tree.Seq++
		tree.Changed[rel] = tree.Seq
	}
	type world struct {
		s       *session.State
		roots   []string
		between func(check int)
	}
	oneFile := fixture(t)
	eight := binding(t, oneFile, render.MaxRequired)
	newFiles := fixture(t)
	binding(t, newFiles, 1)
	far, near := fixture(t), fixture(t)
	binding(t, near, 1)
	// Outside every corpus, each list is headed by its corpus however many
	// there are, so the room a tree needs alone is the room it needs with
	// the others.
	outside := canonicalTemp(t)
	for name, c := range map[string]struct {
		build func() world
		want  int // decisions to tell
	}{
		"one file changing before every check": {func() world {
			tree := &session.Tree{Met: true, Changed: map[string]uint64{}}
			return world{&session.State{Work: session.Work{Trees: map[string]*session.Tree{oneFile: tree}}}, []string{oneFile},
				func(int) { change(tree, hot) }}
		}, len(eight)},
		"a new file under one decision before every check": {func() world {
			tree := &session.Tree{Met: true, Seq: 1, Changed: map[string]uint64{node: 1}}
			return world{&session.State{Work: session.Work{Trees: map[string]*session.Tree{newFiles: tree}}}, []string{newFiles},
				func(i int) { change(tree, fmt.Sprintf("src/hot/F%d.java", i)) }}
		}, 2},
		"two trees whose changes are numbered far apart": {func() world {
			a := &session.Tree{Met: true, Seq: 1000, Changed: map[string]uint64{node: 1000}}
			b := &session.Tree{Met: true, Changed: map[string]uint64{}}
			return world{&session.State{Work: session.Work{Trees: map[string]*session.Tree{far: a, near: b}}}, []string{far, near},
				func(int) { change(a, node); change(b, hot) }}
		}, 2},
	} {
		for _, who := range []string{"", session.EndOfTurn} {
			t.Run(name+"/"+who, func(t *testing.T) {
				check := func(w world, limit int) {
					w.s.Context.Decisions = map[string]session.Seen{}
					observed := map[string]bool{}
					for _, r := range w.roots {
						observed[r] = true
					}
					h := &handler{input: &Input{Cwd: outside}}
					aud := audience{told: who, ctx: &w.s.Context, read: w.s.ExplainedByAnyone, heading: "Heading", howToRead: "and check."}
					// The end of a turn settles a tree told in full, as
					// beforeStop does.
					for _, r := range h.checkChanges(w.s, &notice{limit: limit}, observed, aud, nil) {
						if who == session.EndOfTurn {
							w.s.Work.Settle(r)
						}
					}
				}
				// The least room in which a check delivers a decision of any
				// one tree: room for whichever decision comes first.
				room := 0
				for _, r := range c.build().roots {
					room = max(room, sort.Search(HookBudget, func(limit int) bool {
						w := c.build()
						w.between(0)
						for other := range w.s.Work.Trees {
							if other != r {
								delete(w.s.Work.Trees, other)
							}
						}
						w.roots = []string{r}
						check(w, limit)
						return w.s.Work.Delivered > 0
					}))
				}
				w := c.build()
				for i := range c.want {
					w.between(i)
					check(w, room)
				}
				told := 0
				for _, r := range w.roots {
					for _, versions := range w.s.Work.Trees[r].Told[who] {
						if len(versions) > 0 && versions[0].At > 0 {
							told++
						}
					}
				}
				if told != c.want {
					t.Fatalf("told %d of %d decisions in %d checks with room for %d bytes: %v", told, c.want, c.want, room, w.s.Work.Delivered)
				}
			})
		}
	}
}

// A check with no room for any decision records none as told and numbers
// no delivery: what did not reach the agent is told later, from where it
// was.
func TestACheckWithoutRoomRecordsNothing(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	s := &session.State{Work: session.Work{Trees: map[string]*session.Tree{
		root: {Met: true, Seq: 1, Changed: map[string]uint64{"src/ast/Node.java": 1}},
	}}}
	s.Context.Decisions = map[string]session.Seen{}
	h := &handler{input: &Input{Cwd: root}}
	done := h.checkChanges(s, &notice{limit: 10}, map[string]bool{root: true}, audience{ctx: &s.Context, read: s.ExplainedByAnyone, heading: "Heading", howToRead: "and check."}, nil)
	if s.Work.Delivered != 0 || len(s.Work.Trees[root].Told) != 0 || len(done) != 0 {
		t.Fatalf("delivered %d, told %v, settled %v", s.Work.Delivered, s.Work.Trees[root].Told, done)
	}
}

// What is told once, the record files that could not be read and news the
// caller adds, goes before the decisions, which come back with every
// change: after them it could be left out at every check while changes go
// on, the record files of a corpus listed after another's decisions
// included.
func TestWhatIsToldOnceGoesBeforeWhatComesBack(t *testing.T) {
	t.Parallel()
	busy, broken := fixture(t), fixture(t)
	binding(t, busy, render.MaxRequired)
	os.WriteFile(filepath.Join(broken, ".chroniclr", "decisions", "D-0000000000X1.yaml"), []byte("id: [\n"), 0o644)
	s := &session.State{Work: session.Work{Trees: map[string]*session.Tree{
		busy:   {Met: true, Seq: 1, Changed: map[string]uint64{"src/hot/A.java": 1}},
		broken: {Met: true, Seq: 1, Changed: map[string]uint64{"src/ast/Node.java": 1}},
	}}}
	s.Context.Decisions = map[string]session.Seen{}
	n := &notice{limit: HookBudget}
	h := &handler{input: &Input{Cwd: canonicalTemp(t)}}
	h.checkChanges(s, n, map[string]bool{busy: true, broken: true},
		audience{ctx: &s.Context, read: s.ExplainedByAnyone, heading: "Heading", howToRead: "and check."},
		func() { n.add("News.") })
	got := n.String()
	decisions := strings.Index(got, "Heading")
	for _, once := range []string{"could not read 1 decision or withdrawal file", "News."} {
		if i := strings.Index(got, once); i < 0 || decisions < 0 || i > decisions {
			t.Fatalf("%q is not before the decisions:\n%s", once, got)
		}
	}
}

// The list of unobserved trees comes back at every check until the trees
// are settled, so it takes at most half of what is left of the notice,
// however long the reasons or many the trees: the rest is room for the
// decisions, whose telling in full settles the trees (a check without that
// room settles nothing: TestACheckWithoutRoomRecordsNothing). Review of PR
// #22, fifth round: when not one name fits, how many trees went unobserved
// is still told, and none is reached, so none is settled. A tree with only
// a gap goes before one that cannot be observed now, which telling does not
// take out of the list.
func TestTheUnobservedTreesLeaveRoomForTheDecisions(t *testing.T) {
	t.Parallel()
	limit := newNotice().limit
	// A line that fits the notice, and more names than fit half of it.
	long := strings.Repeat("x", limit*3/4)
	for name, c := range map[string]struct {
		gaps, failed map[string]string
		reached      int // how many trees, -1 for some
		told         string
	}{
		"one long reason":            {gaps: map[string]string{"/r/a": long}, reached: 1, told: "/r/a"},
		"many trees":                 {gaps: manyTrees(HookBudget / 8), reached: -1, told: "/r/000"},
		"a name that does not fit":   {gaps: map[string]string{"/" + long: "gone"}, reached: 0, told: "in 1 working tree(s), whose names did not fit"},
		"a gap before trees failing": {failed: manyTrees(HookBudget / 8), gaps: map[string]string{"/z/recovered": "a gap"}, reached: -1, told: "/z/recovered"},
	} {
		t.Run(name, func(t *testing.T) {
			w := &session.Work{Trees: map[string]*session.Tree{}}
			for root, why := range c.gaps {
				w.Trees[root] = &session.Tree{Met: true, Gap: why}
			}
			for root, why := range c.failed {
				w.Trees[root] = &session.Tree{Met: true, Failed: why}
			}
			n := newNotice()
			_, reached := unobserved(n, w)
			if n.b.Len() > limit/2 || !strings.Contains(n.String(), c.told) {
				t.Fatalf("took %d of %d:\n%.300s", n.b.Len(), limit, n.String())
			}
			if c.reached >= 0 && len(reached) != c.reached || c.reached < 0 && len(reached) == 0 {
				t.Fatalf("reached %v", reached)
			}
		})
	}
}
func manyTrees(k int) map[string]string {
	out := map[string]string{}
	for i := range k {
		out[fmt.Sprintf("/r/%03d", i)] = "Git failed"
	}
	return out
}
