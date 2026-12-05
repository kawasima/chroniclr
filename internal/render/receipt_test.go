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

func page(t *testing.T, e *query.Explanation, _ int) string {
	t.Helper()
	return ExplainSummary(e, DefaultInvocation)
}

func lines(s string) []string { return strings.Split(strings.TrimRight(s, "\n"), "\n") }

func TestReceiptFromCompletePage(t *testing.T) {
	e := explanation("Keep separate types.", "ctx")
	got, ok := ParseReceipt(page(t, e, 1))
	if !ok || got.DecisionID != e.Decision.ID || got.ContentHash != e.ContentHash() {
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

// Review P1-1 (second round): what an agent must read before an edit has a
// fixed size, however large the decision; the rest is in sections, which
// are paged and carry no receipt.
func TestSummaryIsBoundedAndSectionsArePaged(t *testing.T) {
	long := strings.Repeat("A sentence of a long text that keeps going. ", 400)
	e := explanation(long, long+"\n"+strings.Repeat("x", 3*PageBudget))
	d := e.Decision
	d.Rationale = long
	for i := range 40 {
		id := fmt.Sprint(i + 1)
		d.Options = append(d.Options, decision.Option{ID: "O" + id, Text: long, Chosen: i == 0, RejectedBecause: map[bool]string{true: "", false: long}[i == 0]})
		d.Claims = append(d.Claims, decision.Claim{ID: "C" + id, Text: long, Kind: "fact", Status: "unverified",
			Provenance: decision.Provenance{AssertedBy: "agent", RecordedBy: "agent", Extraction: "inference"}})
		d.ReconsiderWhen = append(d.ReconsiderWhen, decision.Reconsideration{Text: long})
		e.Diagnostics = append(e.Diagnostics, corpus.Diagnostic{Severity: corpus.SeverityError, Message: long})
	}
	out := ExplainSummary(e, DefaultInvocation)
	if len(out) > SummaryBudget {
		t.Fatalf("summary is %d bytes, budget %d", len(out), SummaryBudget)
	}
	if r, ok := ParseReceipt(out); !ok || r.ContentHash != e.ContentHash() {
		t.Fatalf("summary has no valid receipt")
	}
	for _, want := range []string{"## Decision", "## Rationale", "## Reconsider when", "more: see --section"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lacks %q", want)
		}
	}
	_, n, err := ExplainSection(e, "context", 1, DefaultInvocation)
	if err != nil || n < 3 {
		t.Fatalf("context pages %d, err %v", n, err)
	}
	for i := 1; i <= n; i++ {
		text, _, _ := ExplainSection(e, "context", i, DefaultInvocation)
		if len(text) > PageBudget+1024 || strings.Contains(text, ReceiptPrefix) {
			t.Errorf("page %d: %d bytes or has a receipt", i, len(text))
		}
		if i < n && !strings.Contains(text, fmt.Sprintf("--section context --page %d", i+1)) {
			t.Errorf("page %d does not say how to continue", i)
		}
	}
	if _, _, err := ExplainSection(e, "context", n+1, DefaultInvocation); err == nil {
		t.Error("page past the end accepted")
	}
}

func TestCommandsNameTheCorpus(t *testing.T) {
	e := explanation("Keep.", strings.Repeat("y", 3*PageBudget))
	inv := NewInvocation("/elsewhere", "/work/my project", true)
	if out := ExplainSummary(e, inv); !strings.Contains(out, "chroniclr --root '/work/my project' explain D-7K3F9Q2M8X4C --section") {
		t.Fatalf("summary:\n%s", out)
	}
	if out, _, _ := ExplainSection(e, "context", 1, inv); !strings.Contains(out, "chroniclr --root '/work/my project' explain D-7K3F9Q2M8X4C --section context --page 2") {
		t.Fatalf("section:\n%.300s", out)
	}
}

// A path in a suggested command is read by the command relative to the
// directory it runs in, not to the repository.
func TestCommandPathsWorkFromTheWorkingDirectory(t *testing.T) {
	cases := []struct {
		inv  Invocation
		want string
	}{
		{NewInvocation("/repo", "/repo", false), "chroniclr resolve --path src/a/X.java"},
		{NewInvocation("/repo/src", "/repo", false), "chroniclr resolve --path a/X.java"},
		{NewInvocation("/repo/docs", "/repo", false), "chroniclr resolve --path /repo/src/a/X.java"},
		{NewInvocation("/elsewhere", "/repo", true), "chroniclr --root /repo resolve --path /repo/src/a/X.java"},
	}
	for _, c := range cases {
		if got := c.inv.Cmd("resolve", "--path", c.inv.Path("src/a/X.java")); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
	inv := NewInvocation("/work/my project", "/work/my project", false)
	if got := inv.Cmd("resolve", "--path", inv.Path("src/My File.java"), "<ID>"); got != "chroniclr resolve --path 'src/My File.java' <ID>" {
		t.Errorf("quoting: %q", got)
	}
}

func TestSectionsHaveNoReceipt(t *testing.T) {
	e := explanation("Keep.", "")
	e.Decision.Claims = []decision.Claim{{ID: "C1", Text: "t", Kind: "fact", Status: "confirmed",
		Provenance: decision.Provenance{AssertedBy: "human:maintainer", RecordedBy: "agent", Extraction: "summary", Source: "github:issue:1", Revision: "git:abc", Excerpt: "quoted"}}}
	out, _, err := ExplainSection(e, "claims", 1, DefaultInvocation)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, ReceiptPrefix) || !strings.Contains(out, "at git:abc") || !strings.Contains(out, "quoted") {
		t.Fatalf("section:\n%s", out)
	}
	if _, _, err := ExplainSection(e, "bogus", 1, DefaultInvocation); err == nil {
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
