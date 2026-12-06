package query

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/corpustest"
	"github.com/kawasima/chroniclr/internal/decision"
)

var rec = decision.Recorded{At: "2026-12-05T00:00:00Z", By: "agent:claude-code"}

func mustCreate(t *testing.T, root, id string, v corpus.Record) {
	t.Helper()
	corpustest.Write(t, root, id, v)
}

func newDecision(id, statement string) *decision.Decision {
	return &decision.Decision{ID: id, Statement: statement, Rationale: "r", Force: decision.ForcePrecedent,
		Scope: decision.Scope{Include: []string{"src/**"}}, ReconsiderWhen: []decision.Reconsideration{{Text: "x"}}, Recorded: rec}
}

func fixture(t *testing.T) *corpus.Corpus {
	t.Helper()
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, corpus.DirName), 0o755)
	mustCreate(t, root, "Q-0000000000Q1", &decision.Question{ID: "Q-0000000000Q1", Text: "How are nodes typed?", Recorded: rec})
	mustCreate(t, root, "Q-0000000000Q2", &decision.Question{ID: "Q-0000000000Q2", Text: "How do phases carry guarantees?", Recorded: rec})
	mustCreate(t, root, "Q-0000000000Q3", &decision.Question{ID: "Q-0000000000Q3", Text: "What does the compiler promise users?", Recorded: rec})
	// Q3 is directly related to Q1 and also broader than it through Q2.
	mustCreate(t, root, "R-0000000000R0", &decision.Reframing{ID: "R-0000000000R0", From: "Q-0000000000Q1", To: "Q-0000000000Q3", Relation: "related", Reason: "r", Recorded: rec})
	mustCreate(t, root, "R-0000000000R1", &decision.Reframing{ID: "R-0000000000R1", From: "Q-0000000000Q1", To: "Q-0000000000Q2", Relation: "broader", Reason: "r", Recorded: rec})
	mustCreate(t, root, "R-0000000000R2", &decision.Reframing{ID: "R-0000000000R2", From: "Q-0000000000Q3", To: "Q-0000000000Q2", Relation: "narrower", Reason: "r", Recorded: rec})
	base := newDecision("D-0000000000B1", "Invalid states are unrepresentable")
	mustCreate(t, root, base.ID, base)
	mustCreate(t, root, "W-0000000000W1", &decision.Withdrawal{ID: "W-0000000000W1", Decision: base.ID, Reason: "r", Recorded: rec})
	d := newDecision("D-0000000000D1", "Keep two node types")
	d.Question, d.Force = "Q-0000000000Q1", decision.ForcePreferred
	d.Options = []decision.Option{{ID: "O1", Text: "two", Chosen: true}, {ID: "O2", Text: "one", RejectedBecause: "flag drift"}}
	d.Arguments = []decision.Argument{{Option: "O1", Stance: "pro", Text: "types encode phase", Claims: []string{"C1"}},
		{Option: "O2", Stance: "con", Text: "flag can lie"}}
	d.Claims = []decision.Claim{
		{ID: "C1", Text: "Phases have different invariants", Kind: "fact", Status: "unverified",
			Provenance: decision.Provenance{AssertedBy: "agent:claude-code", RecordedBy: "agent:claude-code", Extraction: "inference"}},
		{ID: "C2", Text: "Seen in code", Kind: "fact", Status: "confirmed",
			Provenance: decision.Provenance{AssertedBy: "agent", RecordedBy: "agent", Extraction: "observation", Source: "code:x", Revision: "git:abc"}},
		{ID: "C3", Text: "The flag version shipped bugs", Kind: "fact", Status: "confirmed",
			Provenance: decision.Provenance{AssertedBy: "human:maintainer", RecordedBy: "agent:claude-code", Extraction: "summary", Source: "github:issue:123"}},
	}
	d.ReconsiderWhen = []decision.Reconsideration{{Text: "invariants converge", Claims: []string{"C1"}}}
	d.Relations = []decision.Relation{{Type: "based_on", Target: base.ID}}
	mustCreate(t, root, d.ID, d)
	mustCreate(t, root, "A-0000000000A1", &decision.Annotation{ID: "A-0000000000A1", Target: decision.Target{Decision: d.ID, Claim: "C3"},
		Status: "confirmed", Text: "Issue 123 shows the bug.", Recorded: rec,
		Provenance: decision.Provenance{AssertedBy: "agent", RecordedBy: "agent:claude-code", Extraction: "observation", Source: "github:issue:123"}})
	c, err := corpus.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func review(ch *Challenge, id string) ClaimReview {
	for _, r := range ch.Claims {
		if r.Claim.ID == id {
			return r
		}
	}
	return ClaimReview{}
}

// Review P2-4: every claim is listed with what to weigh, including a
// confirmed statement made by a person and summarized by an agent.
func TestChallengeReviewsEveryClaim(t *testing.T) {
	t.Parallel()
	ch, err := ChallengeDecision(fixture(t), "D-0000000000D1")
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.Claims) != 3 {
		t.Fatalf("claims: %+v", ch.Claims)
	}
	notes := func(id string) string { return strings.Join(review(ch, id).Notes, "; ") }
	for _, want := range []string{"not verified", "inferred by agent:claude-code", "no source given"} {
		if !strings.Contains(notes("C1"), want) {
			t.Errorf("C1 notes %q lack %q", notes("C1"), want)
		}
	}
	for _, want := range []string{"a person's statement of fact", "agent:claude-code summarized what human:maintainer said"} {
		if !strings.Contains(notes("C3"), want) {
			t.Errorf("C3 notes %q lack %q", notes("C3"), want)
		}
	}
	if notes("C2") != "" {
		t.Errorf("a pinned observation needs no note, got %q", notes("C2"))
	}
	if c1 := review(ch, "C1"); len(c1.Supports) != 1 || len(c1.Reconsider) != 1 {
		t.Errorf("dependents of C1 missing: %+v", c1)
	}
	if len(ch.Rejected) != 1 || ch.Rejected[0].Option.ID != "O2" || len(ch.Rejected[0].Arguments) != 1 {
		t.Errorf("rejected: %+v", ch.Rejected)
	}
	if len(ch.Foundations) != 1 || ch.Foundations[0].Lifecycle != corpus.Withdrawn {
		t.Errorf("foundations: %+v", ch.Foundations)
	}
	if len(ch.Diagnostics) != 1 || ch.Diagnostics[0].Code != "foundation-changed" {
		t.Errorf("diagnostics: %+v", ch.Diagnostics)
	}
}

// Review P2-3.
func TestChallengeFindsBroaderQuestionsPastRelatedLinks(t *testing.T) {
	t.Parallel()
	ch, err := ChallengeDecision(fixture(t), "D-0000000000D1")
	if err != nil {
		t.Fatal(err)
	}
	var broader []string
	for _, l := range ch.Questions.Broader {
		broader = append(broader, l.Question.ID)
	}
	if !slices.Equal(broader, []string{"Q-0000000000Q2", "Q-0000000000Q3"}) {
		t.Fatalf("broader: %v", broader)
	}
	if len(ch.Questions.Related) != 0 {
		t.Fatalf("Q3 listed as related as well: %+v", ch.Questions.Related)
	}
}

func TestClaimNotesFlagUnpinnedMutableSources(t *testing.T) {
	t.Parallel()
	cl := decision.Claim{Kind: "fact", Status: "confirmed",
		Provenance: decision.Provenance{AssertedBy: "agent", RecordedBy: "agent", Extraction: "observation", Source: "code:src/A.java"}}
	notes := strings.Join(ClaimNotes(cl, corpus.Verdicts{Statuses: []string{"confirmed"}}), "; ")
	if !strings.Contains(notes, "no revision") {
		t.Fatalf("notes %q", notes)
	}
}

// Review P2-4 (second round): a problem in a record a query was built from
// is shown with the result, not only with that record.
func TestQuestionCycleIsShownWithTheDecision(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, corpus.DirName), 0o755)
	for _, q := range []string{"Q-0000000000Q1", "Q-0000000000Q2", "Q-0000000000Q3"} {
		mustCreate(t, root, q, &decision.Question{ID: q, Text: "q", Recorded: rec})
	}
	for i, p := range [][2]string{{"Q-0000000000Q1", "Q-0000000000Q2"}, {"Q-0000000000Q2", "Q-0000000000Q3"}, {"Q-0000000000Q3", "Q-0000000000Q1"}} {
		id := fmt.Sprintf("R-00000000000%d", i+1)
		mustCreate(t, root, id, &decision.Reframing{ID: id, From: p[0], To: p[1], Relation: "broader", Reason: "r", Recorded: rec})
	}
	d := newDecision("D-0000000000D1", "x")
	d.Question = "Q-0000000000Q1"
	mustCreate(t, root, d.ID, d)
	c, err := corpus.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	has := func(ds []corpus.Diagnostic) bool {
		for _, x := range ds {
			if x.Code == "question-cycle" {
				return true
			}
		}
		return false
	}
	ch, _ := ChallengeDecision(c, d.ID)
	e, _ := Explain(c, d.ID)
	if !has(ch.Diagnostics) || !has(e.Diagnostics) {
		t.Fatalf("challenge %v, explain %v", ch.Diagnostics, e.Diagnostics)
	}
}
