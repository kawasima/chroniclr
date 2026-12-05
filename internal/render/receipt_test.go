package render

import (
	"fmt"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/query"
)

func explanation(statement, context string) *query.Explanation {
	return &query.Explanation{
		Decision: &decision.Decision{
			ID: "D-7K3F9Q2M8X4C", Statement: statement, Rationale: "because", Context: context, Force: decision.ForceRequired,
			Scope:          decision.Scope{Include: []string{"src/**"}},
			ReconsiderWhen: []decision.Reconsideration{{Text: "never"}},
			Recorded:       decision.Recorded{At: "2026-12-05T00:00:00Z", By: "human"},
		},
		Status: corpus.Status{Lifecycle: corpus.Current},
	}
}

func page(t *testing.T, e *query.Explanation, n int) string {
	t.Helper()
	text, _, err := ExplainPage(e, n)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func lines(s string) []string { return strings.Split(strings.TrimRight(s, "\n"), "\n") }

func TestReceiptFromCompletePage(t *testing.T) {
	e := explanation("Keep separate types.", "ctx")
	got, ok := ParseReceipt(page(t, e, 1))
	if !ok || got.DecisionID != e.Decision.ID || got.ContentHash != e.ContentHash() || got.Page != 1 || got.Pages != 1 {
		t.Fatalf("got %+v %v", got, ok)
	}
}

// Review P2-1: only the page exactly as printed carries a receipt.
func TestNoReceiptFromAlteredOutput(t *testing.T) {
	out := page(t, explanation("Keep separate types.", "Line one.\nLine two."), 1)
	ls := lines(out)
	cases := map[string]string{
		"tail -1":            ls[len(ls)-1] + "\n",
		"sed -n '1p;$p'":     ls[0] + "\n" + ls[len(ls)-1] + "\n",
		"grep -v Context":    strings.Replace(out, "Line two.\n", "", 1),
		"followed by output": out + "done\n",
		"preceded by output": "ls output\n" + out,
		"cut short":          out[:len(out)/2],
	}
	for name, text := range cases {
		if got, ok := ParseReceipt(text); ok {
			t.Errorf("%s: accepted %+v", name, got)
		}
	}
	if _, ok := ParseReceipt(strings.TrimRight(out, "\n")); !ok {
		t.Error("output with trailing newlines trimmed was refused")
	}
}

func TestReceiptInRecordTextDoesNotCount(t *testing.T) {
	other := explanation("Other.", "")
	other.Decision.ID = "D-0000000000B2"
	forged := lines(page(t, other, 1))
	e := explanation("Keep.", "See:\n"+forged[len(forged)-1])
	got, ok := ParseReceipt(page(t, e, 1))
	if !ok || got.DecisionID != e.Decision.ID {
		t.Fatalf("got %+v %v", got, ok)
	}
}

// Review P1-1: a decision of any size is delivered in pages that each fit
// and each carry a receipt.
func TestLargeExplanationIsPaged(t *testing.T) {
	big := strings.Repeat("A sentence of a long context that keeps going. ", 40) + "\n"
	e := explanation("Keep separate types.", strings.Repeat(big, 60)+strings.Repeat("x", 3*PageBudget))
	_, n, err := ExplainPage(e, 1)
	if err != nil || n < 3 {
		t.Fatalf("pages %d, err %v", n, err)
	}
	for i := 1; i <= n; i++ {
		out := page(t, e, i)
		if len(out) > 20*1024 {
			t.Errorf("page %d is %d bytes", i, len(out))
		}
		r, ok := ParseReceipt(out)
		if !ok || r.Page != i || r.Pages != n || r.ContentHash != e.ContentHash() {
			t.Errorf("page %d: receipt %+v %v", i, r, ok)
		}
		if i < n && !strings.Contains(out, fmt.Sprintf("--page %d", i+1)) {
			t.Errorf("page %d does not say how to continue", i)
		}
	}
	if _, _, err := ExplainPage(e, n+1); err == nil {
		t.Error("page past the end accepted")
	}
}

func TestSectionsHaveNoReceipt(t *testing.T) {
	e := explanation("Keep.", "")
	e.Decision.Claims = []decision.Claim{{ID: "C1", Text: "t", Kind: "fact", Status: "confirmed",
		Provenance: decision.Provenance{AssertedBy: "human:maintainer", RecordedBy: "agent", Extraction: "summary", Source: "github:issue:1", Revision: "git:abc", Excerpt: "quoted"}}}
	out, _, err := ExplainSection(e, "claims", 1)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, ReceiptPrefix) || !strings.Contains(out, "at git:abc") || !strings.Contains(out, "quoted") {
		t.Fatalf("section:\n%s", out)
	}
	if _, _, err := ExplainSection(e, "bogus", 1); err == nil {
		t.Fatal("unknown section accepted")
	}
}

// Review P3-2: why a decision was withdrawn is part of its explanation.
func TestWithdrawalReasonIsShown(t *testing.T) {
	e := explanation("Keep.", "")
	before := e.ContentHash()
	e.Status = corpus.Status{Lifecycle: corpus.Withdrawn, WithdrawnBy: []string{"W-0000000000W1"}}
	e.Withdrawals = []*decision.Withdrawal{{ID: "W-0000000000W1", Decision: e.Decision.ID, Reason: "The parser was replaced.",
		Recorded: decision.Recorded{At: "2026-12-06T00:00:00Z", By: "human:maintainer"}}}
	out := page(t, e, 1)
	if !strings.Contains(out, "Reason: The parser was replaced.") || !strings.Contains(out, "human:maintainer") {
		t.Fatalf("withdrawal not explained:\n%s", out)
	}
	if e.ContentHash() == before {
		t.Fatal("withdrawal not in the content hash")
	}
}
