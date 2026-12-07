package claudecode

import (
	"regexp"
	"slices"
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
					h.checkChanges(s, n, map[string]bool{root: true}, aud)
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

// Review of PR #22, second round: a decision never told comes before one
// told for an earlier change, whatever their force and IDs, so a list cut
// short goes on to what it left out even while the file keeps changing:
// each check delivers at least its first line, and what it delivered then
// waits behind everything else (unreadChange.before).
func TestADecisionNeverToldGoesBeforeOneToldAgain(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	ids := binding(t, root, 3)
	e, err := query.Explain(corpus.Load(root), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	const hot = "src/hot/A.java"
	h := &handler{input: &Input{Cwd: root}}
	for _, who := range []string{"", session.EndOfTurn} {
		t.Run(who, func(t *testing.T) {
			tree := &session.Tree{Met: true, Seq: 1, Changed: map[string]uint64{hot: 1}}
			s := &session.State{Work: session.Work{Trees: map[string]*session.Tree{root: tree}}}
			s.Context.Decisions = map[string]session.Seen{}
			s.Work.TellOf(root, who, ids[0], e.ContentHash(), []string{hot})
			tree.Seq++
			tree.Changed[hot] = tree.Seq
			aud := audience{told: who, ctx: &s.Context, read: s.ExplainedByAnyone, heading: "Heading", howToRead: "and check."}
			n := &notice{limit: HookBudget}
			h.checkChanges(s, n, map[string]bool{root: true}, aud)
			var got []string
			for _, m := range listedLine.FindAllStringSubmatch(n.String(), -1) {
				got = append(got, m[1])
			}
			if !slices.Equal(got, []string{ids[1], ids[2], ids[0]}) {
				t.Fatalf("listed %v, want the decisions never told first", got)
			}
		})
	}
}

// Review of PR #22, second round: a corpus whose list starts with what
// waited longer goes first, so that a corpus whose decisions come back
// with each change does not take the room of another's never told.
func TestACorpusNeverToldGoesBeforeOneToldAgain(t *testing.T) {
	t.Parallel()
	busy, quiet := fixture(t), fixture(t)
	if quiet < busy {
		busy, quiet = quiet, busy // busy comes first by path
	}
	binding(t, busy, 1)
	const hot, node = "src/hot/A.java", "src/ast/Node.java"
	tree := &session.Tree{Met: true, Seq: 1, Changed: map[string]uint64{hot: 1}}
	s := &session.State{Work: session.Work{Trees: map[string]*session.Tree{busy: tree}}}
	s.Context.Decisions = map[string]session.Seen{}
	h := &handler{input: &Input{Cwd: busy}}
	aud := audience{ctx: &s.Context, read: s.ExplainedByAnyone, heading: "Heading", howToRead: "and check."}
	check := func() string {
		n := &notice{limit: HookBudget}
		h.checkChanges(s, n, map[string]bool{busy: true, quiet: true}, aud)
		return n.String()
	}
	check()
	s.Work.Trees[quiet] = &session.Tree{Met: true, Seq: 1, Changed: map[string]uint64{node: 1}}
	tree.Seq++
	tree.Changed[hot] = tree.Seq
	out := check()
	q, b := strings.Index(out, render.PathWord(quiet)+")"), strings.Index(out, render.PathWord(busy)+")")
	if q < 0 || b < 0 || q > b {
		t.Fatalf("the corpus never told is not first:\n%s", out)
	}
}
