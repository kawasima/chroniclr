package render

import (
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/query"
)

// Review P2-4: annotations in a challenge show where they came from.
func TestChallengeShowsAnnotationProvenance(t *testing.T) {
	e := explanation("Keep.", "")
	ch := &query.Challenge{Decision: e.Decision, Status: e.Status, Annotations: []*decision.Annotation{{
		ID: "A-0000000000A1", Target: decision.Target{Decision: e.Decision.ID}, Text: "Found later.",
		Provenance: decision.Provenance{AssertedBy: "human:maintainer", RecordedBy: "agent:claude-code", Extraction: "quote", Source: "slack:thread-1"},
		Recorded:   decision.Recorded{At: "2026-12-06T00:00:00Z", By: "agent:claude-code"},
	}}}
	var b strings.Builder
	if err := Challenge(&b, ch); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "Asserted by human:maintainer, recorded by agent:claude-code at 2026-12-06T00:00:00Z (quote of slack:thread-1)") {
		t.Fatalf("provenance missing:\n%s", b.String())
	}
}
