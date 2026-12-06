package render

import (
	"fmt"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/query"
)

// Review P2-4: annotations in a challenge show where they came from.
func TestChallengeShowsAnnotationProvenance(t *testing.T) {
	t.Parallel()
	e := explanation("Keep.", "")
	ch := &query.Challenge{Decision: e.Decision, Status: e.Status, Annotations: []*decision.Annotation{{
		ID: "A-0000000000A1", Target: decision.Target{Decision: e.Decision.ID}, Text: "Found later.",
		Provenance: decision.Provenance{AssertedBy: "human:maintainer", RecordedBy: "agent:claude-code", Extraction: "quote", Source: "slack:thread-1"},
		Recorded:   decision.Recorded{At: "2026-12-06T00:00:00Z", By: "agent:claude-code"},
	}}}
	out, _, err := ChallengePage(ch, PageRef{N: 1}, DefaultInvocation)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Asserted by human:maintainer, recorded by agent:claude-code at 2026-12-06T00:00:00Z (quote of slack:thread-1)") {
		t.Fatalf("provenance missing:\n%s", out)
	}
}

// Review P3-1 (second round): a long challenge is paged, and every part of
// it, down to the last annotation, can be read.
func TestLongChallengeIsPaged(t *testing.T) {
	t.Parallel()
	e := explanation("Keep.", "")
	ch := &query.Challenge{Decision: e.Decision, Status: e.Status}
	long := strings.Repeat("A long claim text. ", 200)
	for i := range 60 {
		ch.Claims = append(ch.Claims, query.ClaimReview{Claim: decision.Claim{ID: fmt.Sprint("C", i+1), Text: long, Kind: "fact", Status: "unverified",
			Provenance: decision.Provenance{AssertedBy: "agent", RecordedBy: "agent", Extraction: "inference"}}})
	}
	ch.Annotations = []*decision.Annotation{{ID: "A-0000000000A9", Target: decision.Target{Decision: e.Decision.ID}, Text: "The last thing learned.",
		Provenance: decision.Provenance{AssertedBy: "agent", RecordedBy: "agent", Extraction: "inference"}}}
	_, n, err := ChallengePage(ch, PageRef{N: 1}, DefaultInvocation)
	if err != nil || n < 2 {
		t.Fatalf("pages %d, err %v", n, err)
	}
	var all strings.Builder
	for i := 1; i <= n; i++ {
		p, _, _ := ChallengePage(ch, PageRef{N: i}, DefaultInvocation)
		if len(p) > PageBudget+1024 {
			t.Fatalf("page %d is %d bytes", i, len(p))
		}
		all.WriteString(p)
	}
	for _, want := range []string{"## Reconsider when", "The last thing learned.", fmt.Sprintf("challenge %s --page %d", e.Decision.ID, n)} {
		if !strings.Contains(all.String(), want) {
			t.Errorf("pages lack %q", want)
		}
	}
}
