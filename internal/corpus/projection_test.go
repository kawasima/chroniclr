package corpus

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
)

func successor(id string, olds ...string) *decision.Decision {
	d := sampleDecision(id, "src/**")
	d.Supersedes = olds
	return d
}

func question(id string) *decision.Question {
	return &decision.Question{ID: id, Text: "question " + id, Recorded: rec}
}

func reframing(id, from, to, rel string) *decision.Reframing {
	return &decision.Reframing{ID: id, From: from, To: to, Relation: rel, Reason: "r", Recorded: rec}
}

func annotation(id, claim, status string) *decision.Annotation {
	return &decision.Annotation{ID: id, Target: decision.Target{Decision: "D-0000000000A1", Claim: claim}, Status: status, Text: "t",
		Provenance: decision.Provenance{AssertedBy: "human", RecordedBy: "human", Extraction: "observation", Source: "test:fixture"}, Recorded: rec}
}

func claimed(status string) *decision.Decision {
	d := sampleDecision("D-0000000000A1", "src/**")
	d.Claims = []decision.Claim{{ID: "C1", Text: "t", Kind: "fact", Status: status,
		Provenance: decision.Provenance{AssertedBy: "human", RecordedBy: "human", Extraction: "observation", Source: "code:x"}}}
	return d
}

func TestForkIsReportedUntilMerged(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	mustCreate(t, root, sampleDecision("D-0000000000A1", "src/**"))
	// Two branches each replaced A1; Git merges the files without conflict.
	mustCreate(t, root, successor("D-0000000000B1", "D-0000000000A1"))
	mustCreate(t, root, successor("D-0000000000B2", "D-0000000000A1"))
	c := Load(root)
	if !hasDiagnostic(c.DiagnosticsOf("D-0000000000B1"), "fork", "D-0000000000B1, D-0000000000B2") {
		t.Fatalf("fork not reported on the competing decisions: %v", c.Diagnostics)
	}
	mustCreate(t, root, successor("D-0000000000C1", "D-0000000000B1", "D-0000000000B2"))
	if c := Load(root); len(c.Diagnostics) != 0 {
		t.Fatalf("merge decision did not resolve the fork: %v", c.Diagnostics)
	}
}

// Review P2-2: a fork two generations down is still a fork.
func TestForkThroughLaterGenerationsIsReported(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	mustCreate(t, root, sampleDecision("D-0000000000A1", "src/**"))
	mustCreate(t, root, successor("D-0000000000B1", "D-0000000000A1"))
	mustCreate(t, root, successor("D-0000000000C1", "D-0000000000B1"))
	mustCreate(t, root, successor("D-0000000000B2", "D-0000000000A1"))
	c := Load(root)
	if got := c.CurrentSuccessors("D-0000000000A1"); !slices.Equal(got, []string{"D-0000000000B2", "D-0000000000C1"}) {
		t.Fatalf("CurrentSuccessors = %v", got)
	}
	if !hasDiagnostic(c.DiagnosticsOf("D-0000000000C1"), "fork", "D-0000000000B2, D-0000000000C1") {
		t.Fatalf("fork not reported: %v", c.Diagnostics)
	}
}

func TestWithdrawingSuccessorDoesNotRevivePredecessor(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	mustCreate(t, root, sampleDecision("D-0000000000A1", "src/**"))
	mustCreate(t, root, successor("D-0000000000B1", "D-0000000000A1"))
	mustCreate(t, root, &decision.Withdrawal{ID: "W-0000000000W1", Decision: "D-0000000000B1", Reason: "r", Recorded: rec})
	c := Load(root)
	if got := c.Status("D-0000000000A1").Lifecycle; got != Superseded {
		t.Fatalf("predecessor is %s, want superseded", got)
	}
	if got := c.Status("D-0000000000B1").Lifecycle; got != Withdrawn {
		t.Fatalf("successor is %s, want withdrawn", got)
	}
}

// Review P1-3: a supersedes cycle is reported and its decisions stay in effect.
func TestSupersedesCycleKeepsDecisionsVisible(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	mustCreate(t, root, successor("D-0000000000A1", "D-0000000000B1"))
	mustCreate(t, root, successor("D-0000000000B1", "D-0000000000A1"))
	c := Load(root)
	for _, id := range []string{"D-0000000000A1", "D-0000000000B1"} {
		if got := c.Status(id).Lifecycle; got != Current {
			t.Errorf("%s is %s", id, got)
		}
		if !hasDiagnostic(c.DiagnosticsOf(id), "supersedes-cycle", "cycle") {
			t.Errorf("%s does not carry the cycle: %v", id, c.DiagnosticsOf(id))
		}
	}
}

// Review P1-3: contradictions are part of what every query sees.
func TestContradictionsConcernTheDecisionsInvolved(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	mustCreate(t, root, question("Q-0000000000Q1"))
	a := sampleDecision("D-0000000000A1", "src/**")
	a.Relations = []decision.Relation{{Type: "conflicts_with", Target: "D-0000000000B1"}}
	a.Question = "Q-0000000000Q1"
	b := sampleDecision("D-0000000000B1", "src/**")
	b.Question = "Q-0000000000Q1"
	cc := sampleDecision("D-0000000000C1", "src/**")
	cc.Relations = []decision.Relation{{Type: "requires", Target: "D-0000000000D1"}}
	mustCreate(t, root, a)
	mustCreate(t, root, b)
	mustCreate(t, root, cc)
	mustCreate(t, root, sampleDecision("D-0000000000D1", "src/**"))
	mustCreate(t, root, &decision.Withdrawal{ID: "W-0000000000W1", Decision: "D-0000000000D1", Reason: "r", Recorded: rec})
	c := Load(root)
	for _, id := range []string{"D-0000000000A1", "D-0000000000B1"} {
		ds := c.DiagnosticsOf(id)
		if !hasDiagnostic(ds, "conflict", "conflict") || !hasDiagnostic(ds, "competing-answers", "Q-0000000000Q1") {
			t.Errorf("%s: %v", id, ds)
		}
	}
	if !hasDiagnostic(c.DiagnosticsOf("D-0000000000C1"), "requirement-lapsed", "withdrawn") {
		t.Errorf("lapsed requirement not reported: %v", c.DiagnosticsOf("D-0000000000C1"))
	}
}

func TestClaimVerdictsAreReportedRegardlessOfOrder(t *testing.T) {
	t.Parallel()
	for _, ids := range [][2]string{{"A-0000000000A1", "A-0000000000A2"}, {"A-0000000000A2", "A-0000000000A1"}} {
		root := newRoot(t)
		mustCreate(t, root, claimed("confirmed"))
		mustCreate(t, root, annotation(ids[0], "C1", "refuted"))
		mustCreate(t, root, annotation(ids[1], "C1", "confirmed"))
		c := Load(root)
		if got := codes(c.DiagnosticsOf("D-0000000000A1")); !slices.Equal(got, []string{"claim-conflict"}) {
			t.Fatalf("order %v: %v", ids, got)
		}
		if c.Status("D-0000000000A1").Lifecycle != Current {
			t.Fatal("a verdict changed the lifecycle")
		}
	}
	root := newRoot(t)
	mustCreate(t, root, claimed("refuted"))
	mustCreate(t, root, annotation("A-0000000000A1", "C1", "confirmed"))
	if got := codes(Load(root).DiagnosticsOf("D-0000000000A1")); !slices.Equal(got, []string{"claim-conflict"}) {
		t.Fatalf("recorded refuted, later confirmed: %v", got)
	}
}

func TestAnnotationOnMissingClaimIsReported(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	mustCreate(t, root, sampleDecision("D-0000000000A1", "src/**"))
	mustCreate(t, root, annotation("A-0000000000A1", "C9", "confirmed"))
	if !hasDiagnostic(Load(root).DiagnosticsOf("D-0000000000A1"), "missing-reference", "does not have") {
		t.Fatal("annotation on a missing claim not reported")
	}
}

func TestDanglingReferencesAndDerivationCycles(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	a := sampleDecision("D-0000000000A1", "src/**")
	b := sampleDecision("D-0000000000B2", "src/**")
	a.Relations = []decision.Relation{{Type: "based_on", Target: b.ID}}
	b.Relations = []decision.Relation{{Type: "refines", Target: a.ID}}
	b.Question = "Q-0000000000Q1"
	mustCreate(t, root, a)
	mustCreate(t, root, b)
	c := Load(root)
	if !hasDiagnostic(c.Errors(), "missing-reference", "Q-0000000000Q1") || !hasDiagnostic(c.Errors(), "derivation-cycle", "cycle") {
		t.Fatalf("got %v", c.Diagnostics)
	}
}

func questionIDs(ls []QuestionLink) []string {
	var out []string
	for _, l := range ls {
		out = append(out, l.Question.ID)
	}
	return out
}

// Review P2-3: Q3 is broader than Q1 through Q2 and also directly related to
// Q1. It must still be found as broader, related links are not followed
// further, and a cycle in the hierarchy is an error.
func TestQuestionHierarchy(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	for _, q := range []string{"Q-000000000001", "Q-000000000002", "Q-000000000003", "Q-000000000004"} {
		mustCreate(t, root, question(q))
	}
	mustCreate(t, root, reframing("R-000000000001", "Q-000000000001", "Q-000000000003", "related"))
	mustCreate(t, root, reframing("R-000000000002", "Q-000000000001", "Q-000000000002", "broader"))
	mustCreate(t, root, reframing("R-000000000003", "Q-000000000003", "Q-000000000002", "narrower"))
	mustCreate(t, root, reframing("R-000000000004", "Q-000000000003", "Q-000000000004", "related"))
	c := Load(root)
	if got := questionIDs(c.Ancestors("Q-000000000001")); !slices.Equal(got, []string{"Q-000000000002", "Q-000000000003"}) {
		t.Errorf("ancestors of Q1: %v", got)
	}
	if got := c.Ancestors("Q-000000000001"); len(got) == 2 && !slices.Equal(got[1].Via, []string{"R-000000000002", "R-000000000003"}) {
		t.Errorf("path to Q3: %v", got[1].Via)
	}
	if got := questionIDs(c.Descendants("Q-000000000003")); !slices.Equal(got, []string{"Q-000000000002", "Q-000000000001"}) {
		t.Errorf("descendants of Q3: %v", got)
	}
	if got := questionIDs(c.Related("Q-000000000001")); len(got) != 0 {
		t.Errorf("related of Q1 should exclude the broader Q3 and not reach Q4: %v", got)
	}
	if got := questionIDs(c.Related("Q-000000000003")); !slices.Equal(got, []string{"Q-000000000004"}) {
		t.Errorf("related of Q3: %v", got)
	}
	if len(c.Diagnostics) != 0 {
		t.Fatalf("unexpected %v", c.Diagnostics)
	}
	mustCreate(t, root, reframing("R-000000000005", "Q-000000000001", "Q-000000000003", "narrower"))
	if !hasDiagnostic(Load(root).Errors(), "question-cycle", "Q-000000000001") {
		t.Fatal("hierarchy cycle not reported")
	}
}

// A current decision whose scope names the record directory is never told
// there; one already replaced is history and is left alone.
func TestAScopeInTheRecordDirectoryIsAnError(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	mustCreate(t, root, sampleDecision("D-0000000000A1", "src/**", ".chroniclr/**"))
	if !hasDiagnostic(Load(root).Errors(), "scope-in-corpus", ".chroniclr/**") {
		t.Error("a current scope under .chroniclr/ is not reported")
	}
	next := sampleDecision("D-0000000000A2", "src/**")
	next.Supersedes = []string{"D-0000000000A1"}
	mustCreate(t, root, next)
	if hasDiagnostic(Load(root).Errors(), "scope-in-corpus", "") {
		t.Error("a replaced decision's scope is reported")
	}
}

// A current statement too long for a summary is an error of the corpus,
// so no new record adds one, and superseding it removes it.
func TestAStatementTooLongForASummaryIsAnError(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	long := sampleDecision("D-0000000000A1", "src/**")
	long.Statement = strings.Repeat("s", decision.MaxStatement+1)
	mustCreate(t, root, long)
	if !hasDiagnostic(Load(root).Errors(), "statement-too-long", "D-0000000000A1") {
		t.Error("a statement over the bound is not reported")
	}
	next := sampleDecision("D-0000000000A2", "src/**")
	next.Statement = strings.Repeat("s", decision.MaxStatement)
	next.Supersedes = []string{"D-0000000000A1"}
	mustCreate(t, root, next)
	if hasDiagnostic(Load(root).Errors(), "statement-too-long", "") {
		t.Error("a statement at the bound, or a replaced one, is reported")
	}
	// The bound is on the statement as shown, which is what has to fit:
	// a control character takes four bytes there.
	grown := sampleDecision("D-0000000000A3", "src/**")
	grown.Statement = strings.Repeat("\x01", decision.MaxStatement/4+1)
	mustCreate(t, root, grown)
	if !hasDiagnostic(Load(root).Errors(), "statement-too-long", "D-0000000000A3") {
		t.Error("a statement over the bound as shown is not reported")
	}
}

func raise(id, target string, f decision.Force) *decision.Annotation {
	return &decision.Annotation{ID: id, Target: decision.Target{Decision: target}, Force: f, Text: "built on since",
		Provenance: decision.Provenance{AssertedBy: "agent", RecordedBy: "agent", Extraction: "observation", Source: "code:x"}, Recorded: rec}
}

// A raise is knowledge about the decision, not a new decision: the force it
// binds with is the strongest of its own and its raises, in any order, and
// everything recorded about it stays with it.
func TestARaiseKeepsTheDecision(t *testing.T) {
	t.Parallel()
	const id = "D-0000000000A1"
	for name, c := range map[string]struct {
		raises []decision.Force
		want   decision.Force
		by     int
	}{
		"none":                 {nil, decision.ForcePrecedent, 0},
		"to preferred":         {[]decision.Force{decision.ForcePreferred}, decision.ForcePreferred, 1},
		"strongest, any order": {[]decision.Force{decision.ForceRequired, decision.ForcePreferred}, decision.ForceRequired, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := newRoot(t)
			mustCreate(t, root, question("Q-0000000000Q1"))
			d := claimed("confirmed")
			d.Question = "Q-0000000000Q1"
			d.Relations = []decision.Relation{{Type: "conflicts_with", Target: "D-0000000000B1"}}
			mustCreate(t, root, d)
			b := sampleDecision("D-0000000000B1", "src/**")
			mustCreate(t, root, b)
			mustCreate(t, root, annotation("A-0000000000V1", "C1", "refuted"))
			for i, f := range c.raises {
				mustCreate(t, root, raise(fmt.Sprintf("A-00000000000%d", i), id, f))
			}
			co := Load(root)
			if st := co.Status(id); st.Force != c.want || len(st.RaisedBy) != c.by || st.Lifecycle != Current {
				t.Errorf("status %+v, want force %s raised by %d", st, c.want, c.by)
			}
			if co.Decisions[id].RecordedForce != decision.ForcePrecedent {
				t.Error("the record's own force changed")
			}
			if got := codes(co.DiagnosticsOf(id)); !slices.Contains(got, "conflict") || !slices.Contains(got, "claim-conflict") {
				t.Errorf("a raise hid what is recorded about the decision: %v", got)
			}
		})
	}
}

// A decision binding by a raise names its question like any binding one.
func TestARaisedDecisionNamesItsQuestion(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	mustCreate(t, root, sampleDecision("D-0000000000A1", "src/**"))
	mustCreate(t, root, raise("A-0000000000R1", "D-0000000000A1", decision.ForcePreferred))
	if got := codes(Load(root).DiagnosticsOf("D-0000000000A1")); !slices.Equal(got, []string{"binding-without-question"}) {
		t.Errorf("got %v", got)
	}
}

// A successor written without a raise of what it replaces, as on another
// branch, binds less than that raise; that is told, not carried over.
func TestALostRaiseIsReported(t *testing.T) {
	t.Parallel()
	succ := func(id string, f decision.Force, old string) *decision.Decision {
		d := sampleDecision(id, "src/**")
		d.Question, d.RecordedForce, d.Supersedes = "Q-0000000000Q1", f, []string{old}
		return d
	}
	for name, c := range map[string]struct {
		records []Record
		lost    bool
	}{
		"weaker successor":         {[]Record{succ("D-0000000000S1", decision.ForcePrecedent, "D-0000000000A1")}, true},
		"through a middle one":     {[]Record{succ("D-0000000000S1", decision.ForcePrecedent, "D-0000000000A1"), succ("D-0000000000S2", decision.ForcePrecedent, "D-0000000000S1")}, true},
		"successor as strong":      {[]Record{succ("D-0000000000S1", decision.ForcePreferred, "D-0000000000A1")}, false},
		"successor raised as well": {[]Record{succ("D-0000000000S1", decision.ForcePrecedent, "D-0000000000A1"), raise("A-0000000000R2", "D-0000000000S1", decision.ForcePreferred)}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := newRoot(t)
			mustCreate(t, root, question("Q-0000000000Q1"))
			a := sampleDecision("D-0000000000A1", "src/**")
			a.Question = "Q-0000000000Q1"
			mustCreate(t, root, a)
			mustCreate(t, root, raise("A-0000000000R1", "D-0000000000A1", decision.ForcePreferred))
			var last string
			for _, r := range c.records {
				mustCreate(t, root, r)
				if d, ok := r.(*decision.Decision); ok {
					last = d.ID
				}
			}
			if got := slices.Contains(codes(Load(root).DiagnosticsOf(last)), "raise-lost"); got != c.lost {
				t.Errorf("raise-lost reported: %v, want %v", got, c.lost)
			}
		})
	}
}
