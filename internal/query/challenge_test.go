package query

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
)

var rec = decision.Recorded{At: "2026-12-05T00:00:00Z", By: "agent:claude-code"}

func mustCreate(t *testing.T, root, id string, v any) {
	t.Helper()
	if _, err := corpus.Create(root, id, v); err != nil {
		t.Fatal(err)
	}
}

func TestChallengeSurfacesAgentGuessesAndBroaderQuestions(t *testing.T) {
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, corpus.DirName), 0o755)
	mustCreate(t, root, "Q-0000000000Q1", &decision.Question{ID: "Q-0000000000Q1", Text: "How are nodes typed?", Recorded: rec})
	mustCreate(t, root, "Q-0000000000Q2", &decision.Question{ID: "Q-0000000000Q2", Text: "How do phases carry guarantees?", Recorded: rec})
	mustCreate(t, root, "Q-0000000000Q3", &decision.Question{ID: "Q-0000000000Q3", Text: "What does the compiler promise users?", Recorded: rec})
	mustCreate(t, root, "R-0000000000R1", &decision.Reframing{ID: "R-0000000000R1", From: "Q-0000000000Q1", To: "Q-0000000000Q2", Relation: "broader", Reason: "r", Recorded: rec})
	mustCreate(t, root, "R-0000000000R2", &decision.Reframing{ID: "R-0000000000R2", From: "Q-0000000000Q3", To: "Q-0000000000Q2", Relation: "narrower", Reason: "r", Recorded: rec})
	base := &decision.Decision{ID: "D-0000000000B1", Statement: "Invalid states are unrepresentable", Force: decision.ForceRequired,
		Scope: decision.Scope{Include: []string{"**"}}, Recorded: rec}
	mustCreate(t, root, base.ID, base)
	mustCreate(t, root, "W-0000000000W1", &decision.Withdrawal{ID: "W-0000000000W1", Decision: base.ID, Reason: "r", Recorded: rec})
	guess := decision.Provenance{AssertedBy: "agent:claude-code", RecordedBy: "agent:claude-code", Extraction: "inference"}
	d := &decision.Decision{
		ID: "D-0000000000D1", Question: "Q-0000000000Q1", Statement: "Keep two node types", Force: decision.ForcePreferred,
		Scope:   decision.Scope{Include: []string{"src/**"}},
		Options: []decision.Option{{ID: "O1", Text: "two", Chosen: true}, {ID: "O2", Text: "one", RejectedBecause: "flag drift"}},
		Arguments: []decision.Argument{{Option: "O1", Stance: "pro", Text: "types encode phase", Claims: []string{"C1"}},
			{Option: "O2", Stance: "con", Text: "flag can lie"}},
		Claims: []decision.Claim{
			{ID: "C1", Text: "Phases have different invariants", Kind: "fact", Status: "unverified", Provenance: guess},
			{ID: "C2", Text: "Seen in code", Kind: "fact", Status: "confirmed",
				Provenance: decision.Provenance{AssertedBy: "agent", RecordedBy: "agent", Extraction: "observation", Source: "code:x"}},
		},
		ReconsiderWhen: []decision.Reconsideration{{Text: "invariants converge", Claims: []string{"C1"}}},
		Relations:      []decision.Relation{{Type: "based_on", Target: base.ID}},
		Recorded:       rec,
	}
	mustCreate(t, root, d.ID, d)
	c, err := corpus.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := ChallengeDecision(c, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ch.OpenClaims) != 1 || ch.OpenClaims[0].Claim.ID != "C1" {
		t.Fatalf("open claims: %+v", ch.OpenClaims)
	}
	why := strings.Join(ch.OpenClaims[0].Why, "; ")
	for _, want := range []string{"unverified", "inferred by agent:claude-code", "no source given"} {
		if !strings.Contains(why, want) {
			t.Errorf("why %q lacks %q", why, want)
		}
	}
	if len(ch.OpenClaims[0].Supports) != 1 || len(ch.OpenClaims[0].Reconsider) != 1 {
		t.Errorf("dependents of C1 missing: %+v", ch.OpenClaims[0])
	}
	rels := map[string]string{}
	for _, l := range ch.Questions {
		rels[l.Question.ID] = l.Relation
	}
	if rels["Q-0000000000Q2"] != "broader" || rels["Q-0000000000Q3"] != "broader" || rels["Q-0000000000Q1"] != "self" {
		t.Errorf("question graph: %v", rels)
	}
	if len(ch.Rejected) != 1 || ch.Rejected[0].Option.ID != "O2" || len(ch.Rejected[0].Arguments) != 1 {
		t.Errorf("rejected: %+v", ch.Rejected)
	}
	if len(ch.Foundations) != 1 || ch.Foundations[0].Lifecycle != corpus.Withdrawn {
		t.Errorf("foundations: %+v", ch.Foundations)
	}
}
