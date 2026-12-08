package corpus

import (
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

// A successor that keeps the statement word for word, as when only the
// reversal or the force is restated, leaves what rests on the decision
// standing; other words, a fork or a withdrawal is a change, reported.
func TestARestatedFoundationStillHolds(t *testing.T) {
	t.Parallel()
	const base, dep = "D-0000000000B1", "D-0000000000C1"
	successor := func(id, statement string) *decision.Decision {
		d := sampleDecision(id, "src/**")
		d.Statement = statement
		d.Supersedes = []string{base}
		return d
	}
	same := "statement of " + base
	for name, c := range map[string]struct {
		records []Record
		want    []string
	}{
		"same words":       {[]Record{successor("D-0000000000S1", same)}, nil},
		"other words":      {[]Record{successor("D-0000000000S1", "something else")}, []string{"foundation-changed", "requirement-lapsed"}},
		"fork of the same": {[]Record{successor("D-0000000000S1", same), successor("D-0000000000S2", same)}, []string{"foundation-changed", "requirement-lapsed"}},
		"successor withdrawn": {[]Record{successor("D-0000000000S1", same),
			&decision.Withdrawal{ID: "W-0000000000W1", Decision: "D-0000000000S1", Reason: "r", Recorded: rec}}, []string{"foundation-changed", "requirement-lapsed"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := newRoot(t)
			mustCreate(t, root, sampleDecision(base, "src/**"))
			d := sampleDecision(dep, "src/**")
			d.Relations = []decision.Relation{{Type: "based_on", Target: base}, {Type: "requires", Target: base}}
			mustCreate(t, root, d)
			for _, r := range c.records {
				mustCreate(t, root, r)
			}
			if got := codes(Load(root).DiagnosticsOf(dep)); !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}
