package render

import (
	"fmt"
	"math/rand/v2"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/plain"
	"github.com/kawasima/chroniclr/internal/query"
)

func explanation(statement, context string) *query.Explanation {
	return &query.Explanation{
		Decision: &decision.Decision{
			ID: "D-7K3F9Q2M8X4C", Statement: statement, Rationale: "because", Context: context, RecordedForce: decision.ForceRequired,
			Scope:          decision.Scope{Include: []string{"src/**"}},
			ReconsiderWhen: []decision.Reconsideration{{Text: "never"}},
			Recorded:       decision.Recorded{At: "2026-12-05T00:00:00Z", By: "human"},
		},
		Status: corpus.Status{Lifecycle: corpus.Current, Force: decision.ForceRequired},
	}
}

func page(t *testing.T, e *query.Explanation, _ int) string {
	t.Helper()
	return ExplainSummary(e, DefaultInvocation)
}

func lines(s string) []string { return strings.Split(strings.TrimRight(s, "\n"), "\n") }

func TestReceiptFromCompletePage(t *testing.T) {
	t.Parallel()
	e := explanation("Keep separate types.", "ctx")
	got, ok := ParseReceipt(page(t, e, 1))
	if !ok || got.DecisionID != e.Decision.ID || got.ContentHash != e.ContentHash() {
		t.Fatalf("got %+v %v", got, ok)
	}
}

// Review P2-1: only the page exactly as printed carries a receipt.
func TestNoReceiptFromAlteredOutput(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	long := strings.Repeat("A sentence of a long text that keeps going. ", 400)
	e := explanation(long[:decision.MaxStatement], long+"\n"+strings.Repeat("x", 3*PageBudget))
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
	if !strings.Contains(out, "## Decision\n\n"+d.Statement+"\n") {
		t.Error("the statement, which an edit requires, is not whole")
	}
	for _, name := range []string{"Rationale", "Reconsider when", "Options", "Claims"} {
		if !strings.Contains(out, "## "+name+"\n") && !strings.Contains(out, "\n"+name+": left out for space") {
			t.Errorf("summary neither shows nor names %s", name)
		}
	}
	_, n, err := ExplainSection(e, "context", PageRef{N: 1}, DefaultInvocation)
	if err != nil || n < 3 {
		t.Fatalf("context pages %d, err %v", n, err)
	}
	for i := 1; i <= n; i++ {
		text, _, _ := ExplainSection(e, "context", PageRef{N: i}, DefaultInvocation)
		if len(text) > PageBudget+1024 || strings.Contains(text, ReceiptPrefix) {
			t.Errorf("page %d: %d bytes or has a receipt", i, len(text))
		}
		if i < n && !strings.Contains(text, fmt.Sprintf("--section context --page %d", i+1)) {
			t.Errorf("page %d does not say how to continue", i)
		}
	}
	if _, _, err := ExplainSection(e, "context", PageRef{N: n + 1}, DefaultInvocation); err == nil {
		t.Error("page past the end accepted")
	}
}

func TestCommandsNameTheCorpus(t *testing.T) {
	t.Parallel()
	e := explanation("Keep.", strings.Repeat("y", 3*PageBudget))
	inv := NewInvocation("/elsewhere", "/work/my project", true)
	if out := ExplainSummary(e, inv); !strings.Contains(out, "chroniclr --root '/work/my project' explain D-7K3F9Q2M8X4C --of") {
		t.Fatalf("summary:\n%s", out)
	}
	if out, _, _ := ExplainSection(e, "context", PageRef{N: 1}, inv); !strings.Contains(out, "chroniclr --root '/work/my project' explain D-7K3F9Q2M8X4C --section context --page 2") {
		t.Fatalf("section:\n%.300s", out)
	}
}

// A path in a suggested command is read by the command relative to the
// directory it runs in, not to the repository.
func TestCommandPathsWorkFromTheWorkingDirectory(t *testing.T) {
	t.Parallel()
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
	if got := inv.Cmd("resolve", "--path", inv.Path("src/My File.java")); got != "chroniclr resolve --path 'src/My File.java'" {
		t.Errorf("quoting: %q", got)
	}
}

// Whatever a name holds, a shell reads its Word back as that name, and the
// Word has no line break to start a line of a notice and no backtick to end
// a code span.
func TestAWordIsReadBackAsTheName(t *testing.T) {
	t.Parallel()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	names := []string{"src/a/X.java", "", "My File.java", "it's $HOME;", "`x`.java", "a\nb", "a\\b", "tab\there", "é\u2028x", "'", "$'x'", "\xff\xfe"}
	// And names of any bytes but NUL, which no name holds.
	r := rand.New(rand.NewPCG(5, 6))
	for range 300 {
		b := make([]byte, r.IntN(8))
		for i := range b {
			b[i] = byte(1 + r.IntN(255))
		}
		names = append(names, string(b)+strings.ReplaceAll(recordPieces[r.IntN(len(recordPieces))], "\x00", ""))
	}
	var script strings.Builder
	for _, name := range names {
		w := Word(name)
		if strings.ContainsFunc(w, func(c rune) bool { return c == '`' || unicode.IsControl(c) || c == '\u2028' || c == '\u2029' }) {
			t.Errorf("Word(%q) = %q", name, w)
		}
		fmt.Fprintf(&script, "printf '%%s\\0' %s\n", w)
	}
	// On stdin: a command line on Windows is split by rules of its own,
	// which read backslashes before bash does.
	cmd := exec.Command(bash, "-s")
	cmd.Stdin = strings.NewReader(script.String())
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(got) != len(names) {
		t.Fatalf("read back %d names, want %d", len(got), len(names))
	}
	for i := range names {
		if got[i] != names[i] {
			t.Errorf("Word(%q) = %s, read back as %q", names[i], Word(names[i]), got[i])
		}
	}
}

func TestSectionsHaveNoReceipt(t *testing.T) {
	t.Parallel()
	e := explanation("Keep.", "")
	e.Decision.Claims = []decision.Claim{{ID: "C1", Text: "t", Kind: "fact", Status: "confirmed",
		Provenance: decision.Provenance{AssertedBy: "human:maintainer", RecordedBy: "agent", Extraction: "summary", Source: "github:issue:1", Revision: "git:abc", Excerpt: "quoted"}}}
	out, _, err := ExplainSection(e, "claims", PageRef{N: 1}, DefaultInvocation)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, ReceiptPrefix) || !strings.Contains(out, "at git:abc") || !strings.Contains(out, "quoted") {
		t.Fatalf("section:\n%s", out)
	}
	if _, _, err := ExplainSection(e, "bogus", PageRef{N: 1}, DefaultInvocation); err == nil {
		t.Fatal("unknown section accepted")
	}
}

// Review P3-2: why a decision was withdrawn is part of its explanation.
func TestWithdrawalReasonIsShown(t *testing.T) {
	t.Parallel()
	e := explanation("Keep.", "")
	before := e.ContentHash()
	e.Status = corpus.Status{Lifecycle: corpus.Withdrawn, Force: e.Status.Force, WithdrawnBy: []string{"W-0000000000W1"}}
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

// Review 3, P2-1: whatever the summary leaves out, the sections it names
// restore. Every text recorded about the decision is made long and every
// list longer than the summary shows; each must appear in full in a
// section the summary points to.
func TestSummaryOmissionsAreRestoredByTheSectionsItNames(t *testing.T) {
	t.Parallel()
	n := 0
	text := func() string {
		n++
		return fmt.Sprintf("<marker %d> %s </marker %d>", n, strings.Repeat("words ", 120), n)
	}
	e := explanation(text(), text())
	d := e.Decision
	d.Rationale = text()
	d.Question = "Q-000000000001"
	e.Question = &decision.Question{ID: d.Question, Text: text(), Background: text()}
	other := &decision.Question{ID: "Q-000000000002", Text: text()}
	e.Reframings = []query.ReframedQuestion{{Reframing: &decision.Reframing{ID: "R-000000000001", From: d.Question, To: other.ID, Relation: "broader", Reason: text()}, Other: other}}
	d.ReconsiderWhen = nil
	d.Consequences = &decision.Consequences{Reversal: text()}
	for i := range 9 {
		d.ReconsiderWhen = append(d.ReconsiderWhen, decision.Reconsideration{Text: text()})
		d.Criteria = append(d.Criteria, decision.Criterion{ID: fmt.Sprintf("K%d", i+1), Text: text()})
		d.Options = append(d.Options, decision.Option{ID: fmt.Sprintf("O%d", i+1), Text: text(), Chosen: i == 0})
		if i > 0 {
			d.Options[i].RejectedBecause = text()
		}
		d.Arguments = append(d.Arguments, decision.Argument{Option: fmt.Sprintf("O%d", i+1), Stance: "pro", Text: text()})
		d.Claims = append(d.Claims, decision.Claim{ID: fmt.Sprintf("C%d", i+1), Text: text(), Kind: "fact", Status: "unverified",
			Provenance: decision.Provenance{AssertedBy: "agent", RecordedBy: "agent", Extraction: "observation", Source: text(), Excerpt: text()}})
		d.Consequences.Expected = append(d.Consequences.Expected, text())
		d.Consequences.AcceptedTradeoffs = append(d.Consequences.AcceptedTradeoffs, text())
		e.Annotations = append(e.Annotations, &decision.Annotation{ID: fmt.Sprintf("A-00000000000%d", i), Target: decision.Target{Decision: d.ID}, Text: text(),
			Provenance: decision.Provenance{AssertedBy: "agent", RecordedBy: "agent", Extraction: "observation", Source: text()}, Recorded: decision.Recorded{At: "2026-12-05T00:00:00Z", By: "agent"}})
		e.Withdrawals = append(e.Withdrawals, &decision.Withdrawal{ID: fmt.Sprintf("W-00000000000%d", i), Decision: d.ID, Reason: text(), Recorded: decision.Recorded{At: "2026-12-05T00:00:00Z", By: "agent"}})
		e.Diagnostics = append(e.Diagnostics, corpus.Diagnostic{Severity: corpus.SeverityWarning, Message: text()})
	}
	summary := ExplainSummary(e, DefaultInvocation)
	if len(summary) > SummaryBudget {
		t.Fatalf("summary is %d bytes", len(summary))
	}
	named := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?:it is|they are|all of it is) in section (\w+)`).FindAllStringSubmatch(summary, -1) {
		named[m[1]] = true
	}
	var restored strings.Builder
	for name := range named {
		for p := 1; ; p++ {
			out, pages, err := ExplainSection(e, name, PageRef{N: p}, DefaultInvocation)
			if err != nil {
				t.Fatal(err)
			}
			restored.WriteString(out)
			if p == pages {
				break
			}
		}
	}
	for i := 1; i <= n; i++ {
		open, closing := fmt.Sprintf("<marker %d>", i), fmt.Sprintf("</marker %d>", i)
		full := regexp.MustCompile(regexp.QuoteMeta(open) + ` (words )+ ` + regexp.QuoteMeta(closing))
		if !full.MatchString(restored.String()) && !full.MatchString(summary) {
			t.Errorf("text %d is neither in the summary nor in full in the sections it names (%v)", i, named)
		}
	}
}

// What an edit requires, the whole statement, the force with what it asks
// and the lifecycle, is in every summary however long the rest is; what is
// too long is named, and the rest is shown.
func TestSummaryKeepsTheMainPartsWhateverIsLong(t *testing.T) {
	t.Parallel()
	// Each part alone is over the budget, and so is the number of claims.
	huge := strings.Repeat("x", 2*SummaryBudget)
	statement := "STATEMENT-START " + strings.Repeat("y", decision.MaxStatement-len("STATEMENT-START "))
	e := explanation(statement, huge)
	d := e.Decision
	d.Rationale = "RATIONALE-START " + huge
	d.Recorded.By = "agent:" + huge
	d.ReconsiderWhen = []decision.Reconsideration{{Text: "RECONSIDER-START " + huge, Claims: []string{huge}}}
	for i := range SummaryBudget / 100 {
		d.Claims = append(d.Claims, decision.Claim{ID: fmt.Sprintf("C%d", i+1), Text: huge, Kind: "fact", Status: "unverified",
			Provenance: decision.Provenance{AssertedBy: huge, RecordedBy: "agent", Extraction: "inference"}})
		e.Diagnostics = append(e.Diagnostics, corpus.Diagnostic{Severity: corpus.SeverityError, Message: huge})
	}
	out := ExplainSummary(e, NewInvocation("/x", "/"+strings.Repeat("deep/", 400), true))
	if len(out) > SummaryBudget {
		t.Fatalf("summary is %d bytes", len(out))
	}
	for _, want := range []string{"## Decision\n\n" + statement + "\n", "Force: required. " + decision.ForceRequired.Meaning(), "Status: current", "Chroniclr-Explain-Receipt"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lacks %q", want)
		}
	}
	for _, name := range []string{"Rationale", "Reconsider when", "Claims"} {
		if !strings.Contains(out, "\n"+name+": left out for space") {
			t.Errorf("summary does not name %s, which is too long to show", name)
		}
	}
}

// No part of a summary disappears without a trace, however long the
// repository path in its commands and however long every part is.
func TestEveryPartLeavesATrace(t *testing.T) {
	t.Parallel()
	huge := strings.Repeat("x", 5000)
	e := explanation(huge, huge)
	d := e.Decision
	d.Rationale = huge
	d.Consequences = &decision.Consequences{Expected: []string{huge}}
	e.Annotations = []*decision.Annotation{{ID: "A-000000000001", Text: huge}}
	for i := range 9 {
		d.Options = append(d.Options, decision.Option{ID: fmt.Sprintf("O%d", i+1), Text: huge, Chosen: i == 0})
		d.Claims = append(d.Claims, decision.Claim{ID: fmt.Sprintf("C%d", i+1), Text: huge, Kind: "fact", Status: "unverified", Provenance: decision.Provenance{AssertedBy: "agent", RecordedBy: "agent", Extraction: "inference"}})
		d.Criteria = append(d.Criteria, decision.Criterion{ID: fmt.Sprintf("K%d", i+1), Text: huge})
	}
	for _, root := range []string{"/repo", "/" + strings.Repeat("deep/", 800)} {
		out := ExplainSummary(e, NewInvocation("/x", root, true))
		if len(out) > SummaryBudget {
			t.Fatalf("summary is %d bytes", len(out))
		}
		for _, name := range []string{"Decision", "Rationale", "Reconsider when", "Options", "Criteria", "Claims", "Expected consequences", "Added after the decision", "Context"} {
			if !strings.Contains(out, "## "+name) && !strings.Contains(out, "\n"+name+": left out for space") {
				t.Errorf("root of %d bytes: %s left no trace", len(root), name)
			}
		}
	}
}

// Review 4, P3-1: an omission is noticed however small. Each field in turn
// holds a short text of two lines, the second of which a one-line label
// drops; the summary must then name a section that has it whole.
func TestShortOmissionsAreRestoredToo(t *testing.T) {
	t.Parallel()
	const second = "but only for one deployment."
	text := func(field string) string { return "The " + field + " held.\n" + second }
	prov := func(source string) decision.Provenance {
		return decision.Provenance{AssertedBy: "agent", RecordedBy: "agent", Extraction: "observation", Source: source, Excerpt: "e"}
	}
	claim := func() *decision.Claim {
		return &decision.Claim{ID: "C1", Text: "c", Kind: "fact", Status: "unverified", Provenance: prov("code:a.go")}
	}
	annotation := func() *decision.Annotation {
		return &decision.Annotation{ID: "A-000000000001", Target: decision.Target{Decision: "D-7K3F9Q2M8X4C"}, Text: "a",
			Provenance: prov("code:a.go"), Recorded: decision.Recorded{At: "2026-12-05T00:00:00Z", By: "agent"}}
	}
	for field, set := range map[string]func(e *query.Explanation, s string){
		"question": func(e *query.Explanation, s string) { e.Question = &decision.Question{ID: "Q-000000000001", Text: s} },
		"background": func(e *query.Explanation, s string) {
			e.Question = &decision.Question{ID: "Q-000000000001", Text: "q", Background: s}
		},
		"reconsider": func(e *query.Explanation, s string) { e.Decision.ReconsiderWhen[0].Text = s },
		"option": func(e *query.Explanation, s string) {
			e.Decision.Options = []decision.Option{{ID: "O1", Text: s, Chosen: true}}
		},
		"rejectedBecause": func(e *query.Explanation, s string) {
			e.Decision.Options = []decision.Option{{ID: "O1", Text: "o"}, {ID: "O2", Text: "p", RejectedBecause: s}}
		},
		"criterion": func(e *query.Explanation, s string) { e.Decision.Criteria = []decision.Criterion{{ID: "K1", Text: s}} },
		"claim": func(e *query.Explanation, s string) {
			c := claim()
			c.Text = s
			e.Decision.Claims = []decision.Claim{*c}
		},
		"claim source": func(e *query.Explanation, s string) {
			c := claim()
			c.Provenance.Source = s
			e.Decision.Claims = []decision.Claim{*c}
		},
		"claim verifyBy": func(e *query.Explanation, s string) {
			c := claim()
			c.VerifyBy = s
			e.Decision.Claims = []decision.Claim{*c}
		},
		"expected": func(e *query.Explanation, s string) {
			e.Decision.Consequences = &decision.Consequences{Expected: []string{s}}
		},
		"tradeoff": func(e *query.Explanation, s string) {
			e.Decision.Consequences = &decision.Consequences{AcceptedTradeoffs: []string{s}}
		},
		"reversal": func(e *query.Explanation, s string) {
			e.Decision.Consequences = &decision.Consequences{Reversal: s}
		},
		"annotation": func(e *query.Explanation, s string) {
			a := annotation()
			a.Text = s
			e.Annotations = []*decision.Annotation{a}
		},
		"annotation source": func(e *query.Explanation, s string) {
			a := annotation()
			a.Provenance.Source = s
			e.Annotations = []*decision.Annotation{a}
		},
		"annotation excerpt": func(e *query.Explanation, s string) {
			a := annotation()
			a.Provenance.Excerpt = s
			e.Annotations = []*decision.Annotation{a}
		},
		"withdrawal": func(e *query.Explanation, s string) {
			e.Withdrawals = []*decision.Withdrawal{{ID: "W-000000000001", Reason: s, Recorded: decision.Recorded{At: "2026-12-05T00:00:00Z", By: "agent"}}}
		},
		"diagnostic": func(e *query.Explanation, s string) {
			e.Diagnostics = []corpus.Diagnostic{{Severity: corpus.SeverityWarning, Message: s}}
		},
	} {
		e := explanation("Keep separate types.", "")
		set(e, text(field))
		summary := ExplainSummary(e, DefaultInvocation)
		restored := summary
		for _, m := range regexp.MustCompile(`(?:it is|they are|all of it is) in section (\w+)`).FindAllStringSubmatch(summary, -1) {
			out, _, err := ExplainSection(e, m[1], PageRef{N: 1}, DefaultInvocation)
			if err != nil {
				t.Fatal(err)
			}
			restored += out
		}
		flat := strings.Join(strings.Fields(restored), " ")
		if !strings.Contains(flat, strings.Join(strings.Fields(text(field)), " ")) {
			t.Errorf("%s: its second line is neither in the summary nor in a section it names", field)
		}
	}
}

// A summary never cuts text: what does not fit is left out whole and
// named, so the end of a sentence, where its conditions often are, is
// never lost.
func TestSummaryNeverCutsText(t *testing.T) {
	t.Parallel()
	words := strings.Repeat("alpha beta gamma ", 300)
	e := explanation(words, words)
	d := e.Decision
	d.Rationale = strings.Repeat("設計判断の理由を述べる。", 400)
	for i := range 12 {
		d.Options = append(d.Options, decision.Option{ID: fmt.Sprintf("O%d", i+1), Text: words, Chosen: i == 0})
	}
	out := ExplainSummary(e, DefaultInvocation)
	if len(out) > SummaryBudget {
		t.Errorf("summary is %d bytes", len(out))
	}
	if cut := regexp.MustCompile(`\S…`).FindString(out); cut != "" {
		t.Errorf("text cut at %q:\n%s", cut, out)
	}
	if !strings.Contains(out, "Rationale: left out for space; it is in section context.") {
		t.Errorf("the rationale is not named:\n%s", out)
	}
}

// The budget goes where it is needed: when only one field is too long,
// every other block is shown whole, and the long one is named. Claims
// whose provenance is too long to show are shown by their heads.
func TestSummaryCutsOnlyWhatDoesNotFit(t *testing.T) {
	t.Parallel()
	e := explanation("Keep separate types.", "")
	d := e.Decision
	d.Rationale = "RATIONALE " + strings.Repeat("because of this and that ", 2000)
	for i := range 7 {
		d.Options = append(d.Options, decision.Option{ID: fmt.Sprintf("O%d", i+1), Text: fmt.Sprintf("option %d %s", i+1, strings.Repeat("with some words ", 10)), Chosen: i == 0,
			RejectedBecause: map[bool]string{true: "", false: "rejected for a reason that takes a sentence or two to give."}[i == 0]})
		d.Claims = append(d.Claims, decision.Claim{ID: fmt.Sprintf("C%d", i+1), Text: fmt.Sprintf("claim %d %s", i+1, strings.Repeat("with some words ", 10)), Kind: "fact", Status: "unverified",
			Provenance: decision.Provenance{AssertedBy: "agent", RecordedBy: "agent", Extraction: "quote", Source: "doc:x", Excerpt: strings.Repeat("quoted ", 300)}})
	}
	out := ExplainSummary(e, DefaultInvocation)
	if len(out) > SummaryBudget {
		t.Errorf("summary is %d bytes", len(out))
	}
	for _, k := range blocks(e, DefaultInvocation) {
		switch k.name {
		case "Rationale":
		case "Claims":
			for _, en := range k.entries {
				if !strings.Contains(out, en.head) {
					t.Errorf("claim %q is cut although its head fits", en.head)
				}
			}
		default:
			if !strings.Contains(out, k.full()) {
				t.Errorf("%s is not whole although only the rationale is long", k.name)
			}
		}
	}
	if !strings.Contains(out, "Rationale: left out for space; it is in section context.") {
		t.Error("the rationale is not named")
	}
}

// The digest names the blocks, not their text run together: blocks whose
// text reads the same concatenated, but which fall in other sections or
// across other boundaries, are another explanation, as with a claim's
// source that ends in what reads as the context block (review of PR #19).
func TestTheDigestKeepsTheBlocksApart(t *testing.T) {
	t.Parallel()
	claims := func(text string) block { return block{section: "claims", entries: []entry{{head: text}}} }
	context := func(text string) block { return block{section: "context", entries: []entry{{head: text}}} }
	for _, pair := range [][2][]block{
		{{claims("ABC"), context("DEF")}, {claims("ABCDEF")}},
		{{claims("ABC")}, {context("ABC")}},
		{{claims("AB"), claims("C")}, {claims("A"), claims("BC")}},
	} {
		if shown(pair[0]) == shown(pair[1]) {
			t.Errorf("%+v and %+v have one digest", pair[0], pair[1])
		}
	}
	withSource := func(source, context string) *query.Explanation {
		e := explanation("Keep.", context)
		e.Decision.Claims = []decision.Claim{{ID: "C1", Text: "t", Kind: "fact",
			Provenance: decision.Provenance{AssertedBy: "agent", RecordedBy: "agent", Extraction: "observation", Source: source}}}
		return e
	}
	a := blocks(withSource("test:fixture", "Additional context)"), DefaultInvocation)
	b := blocks(withSource("test:fixture)\n\n## Context\n\nAdditional context", ""), DefaultInvocation)
	if shown(a) == shown(b) {
		t.Error("a source that reads as the context block has the digest of the context block")
	}
}

// A statement within decision.MaxStatement as shown fits the summary
// whole, however its text grows when shown: escapes of control characters
// and backslashes before lines that would open a block.
func TestAStatementAtTheBoundAsShownFits(t *testing.T) {
	t.Parallel()
	pieces := []string{"a", "\x01", "\u0085", " ", "\n", "\n#", "\n- ", "\n1. ", "\t", " ", "日本", "```"}
	r := rand.New(rand.NewPCG(7, 8))
	huge := strings.Repeat("x", 2*SummaryBudget)
	for i := range len(pieces) + 20 {
		// Each piece alone, which makes the text that grows the most, and
		// then mixtures.
		some := pieces[i%len(pieces) : i%len(pieces)+1]
		if i >= len(pieces) {
			some = pieces[:1+r.IntN(len(pieces))]
			r.Shuffle(len(pieces), func(i, j int) { pieces[i], pieces[j] = pieces[j], pieces[i] })
		}
		// The longest run of pieces that fits as shown, found by halving:
		// a statement grows as shown with each piece it gains.
		run := make([]string, decision.MaxStatement+1)
		for k := range run {
			run[k] = some[r.IntN(len(some))]
		}
		n := sort.Search(len(run), func(n int) bool {
			return len(plain.Text(strings.Join(run[:n+1], ""))) > decision.MaxStatement
		})
		statement := strings.Join(run[:n], "")
		e := explanation(statement, huge)
		e.Decision.Rationale = huge
		out := ExplainSummary(e, NewInvocation("/x", "/"+strings.Repeat("deep/", 400), true))
		if len(out) > SummaryBudget {
			t.Fatalf("summary is %d bytes for a statement of %d bytes as shown", len(out), len(plain.Text(statement)))
		}
		if shown := "## Decision\n\n" + strings.TrimRight(plain.Text(statement), "\n") + "\n"; !strings.Contains(out, shown) {
			t.Fatalf("summary lacks the whole statement %q", statement)
		}
	}
}
