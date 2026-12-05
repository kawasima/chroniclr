package corpus

import (
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
)

var rec = decision.Recorded{At: "2026-12-05T00:00:00Z", By: "human"}

func successor(id string, olds ...string) *decision.Decision {
	d := sampleDecision(id, "src/**")
	d.Supersedes = olds
	return d
}

func problemsContain(c *Corpus, want string) bool {
	for _, p := range c.Validate() {
		if strings.Contains(p.Err.Error(), want) {
			return true
		}
	}
	return false
}

func TestForkedSupersessionIsReportedUntilMerged(t *testing.T) {
	root := newRoot(t)
	Create(root, "D-0000000000A1", sampleDecision("D-0000000000A1", "src/**"))
	// Two branches each replaced A1; Git merges the files without conflict.
	Create(root, "D-0000000000B1", successor("D-0000000000B1", "D-0000000000A1"))
	Create(root, "D-0000000000B2", successor("D-0000000000B2", "D-0000000000A1"))
	c, _ := Load(root)
	if !problemsContain(c, "competing current decisions") {
		t.Fatal("fork not reported")
	}
	if st := c.Status("D-0000000000A1"); len(st.Warnings) == 0 {
		t.Fatal("fork not warned on the superseded decision")
	}
	Create(root, "D-0000000000C1", successor("D-0000000000C1", "D-0000000000B1", "D-0000000000B2"))
	c, _ = Load(root)
	if ps := c.Validate(); len(ps) != 0 {
		t.Fatalf("merge decision did not resolve the fork: %v", ps)
	}
}

func TestWithdrawingSuccessorDoesNotRevivePredecessor(t *testing.T) {
	root := newRoot(t)
	Create(root, "D-0000000000A1", sampleDecision("D-0000000000A1", "src/**"))
	Create(root, "D-0000000000B1", successor("D-0000000000B1", "D-0000000000A1"))
	Create(root, "W-0000000000W1", &decision.Withdrawal{ID: "W-0000000000W1", Decision: "D-0000000000B1", Reason: "r", Recorded: rec})
	c, _ := Load(root)
	if got := c.Status("D-0000000000A1").Lifecycle; got != Superseded {
		t.Fatalf("predecessor is %s, want superseded", got)
	}
	if got := c.Status("D-0000000000B1").Lifecycle; got != Withdrawn {
		t.Fatalf("successor is %s, want withdrawn", got)
	}
}

func annotation(id, claim, status string) *decision.Annotation {
	return &decision.Annotation{ID: id, Target: decision.Target{Decision: "D-0000000000A1", Claim: claim}, Status: status, Text: "t",
		Provenance: decision.Provenance{AssertedBy: "human", RecordedBy: "human", Extraction: "observation"}, Recorded: rec}
}

func TestRefutedClaimWarnsButKeepsDecisionCurrent(t *testing.T) {
	root := newRoot(t)
	d := sampleDecision("D-0000000000A1", "src/**")
	d.Force = decision.ForceRequired
	d.Claims = []decision.Claim{{ID: "C1", Text: "t", Kind: "assumption", Status: "unverified",
		Provenance: decision.Provenance{AssertedBy: "agent", RecordedBy: "agent", Extraction: "inference"}}}
	Create(root, d.ID, d)
	Create(root, "A-0000000000A1", annotation("A-0000000000A1", "C1", "refuted"))
	c, _ := Load(root)
	st := c.Status(d.ID)
	if st.Lifecycle != Current || len(st.Warnings) != 1 || !strings.Contains(st.Warnings[0], "refuted") {
		t.Fatalf("unexpected status %+v", st)
	}
	Create(root, "A-0000000000A2", annotation("A-0000000000A2", "C1", "confirmed"))
	c, _ = Load(root)
	st = c.Status(d.ID)
	if len(st.Warnings) != 1 || !strings.Contains(st.Warnings[0], "conflicting") {
		t.Fatalf("conflicting assessments not reported: %+v", st)
	}
	if as := c.Assessments(d.ID, "C1"); len(as) != 2 {
		t.Fatalf("an assessment was dropped: %v", as)
	}
}

func TestAnnotationOnMissingClaimIsInvalid(t *testing.T) {
	root := newRoot(t)
	Create(root, "D-0000000000A1", sampleDecision("D-0000000000A1", "src/**"))
	Create(root, "A-0000000000A1", annotation("A-0000000000A1", "C9", "confirmed"))
	c, _ := Load(root)
	if !problemsContain(c, "does not have") {
		t.Fatal("annotation on a missing claim not reported")
	}
}
