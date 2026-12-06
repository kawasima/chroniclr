package render

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/query"
)

// An explanation is shown in two forms: the summary printed by explain,
// which an agent must read before editing under a binding decision and is
// bounded, and sections, which hold everything in full. Both are built from
// one list of parts. Each part has an abridged form for the summary, a
// share of the summary's budget, and the section that holds it in full;
// when the abridged form leaves anything out, the summary names that
// section. So whatever the summary omits, the section it names restores.

// SummaryBudget is the most bytes the summary printed by explain may have,
// receipt included. A hook asks for at most MaxRequired summaries per edit.
const SummaryBudget = 8 * 1024

// MaxRequired is the most decisions a single edit can require reading.
const MaxRequired = 8

// maxTail is the most bytes the closing pointer to the sections may take.
const maxTail = 1024

// receiptRoom is the most bytes the receipt line and the blank line
// before it take.
const receiptRoom = 256

// Limits for the items of a summary.
const (
	clipTitle = 300
	clipShort = 300 // list items
	capList   = 6
)

// A section holds some parts of an explanation in full.
type section struct {
	name string
	full func(b *strings.Builder, e *query.Explanation)
}

var sections = []section{
	{"context", func(b *strings.Builder, e *query.Explanation) {
		question(b, e)
		decisionBody(b, e.Decision)
	}},
	{"reconsider", func(b *strings.Builder, e *query.Explanation) { reconsider(b, e.Decision) }},
	{"arguments", func(b *strings.Builder, e *query.Explanation) {
		criteria(b, e.Decision)
		if len(e.Decision.Options) > 0 {
			b.WriteString("\n## Options and arguments\n\n")
			optionsFull(b, e.Decision)
		}
	}},
	{"claims", func(b *strings.Builder, e *query.Explanation) { claimsFull(b, e) }},
	{"consequences", func(b *strings.Builder, e *query.Explanation) { consequences(b, e.Decision) }},
	{"annotations", func(b *strings.Builder, e *query.Explanation) { annotationsFull(b, e.Annotations) }},
	{"related", func(b *strings.Builder, e *query.Explanation) {
		header(b, e)
		for _, r := range e.Reframings {
			fmt.Fprintf(b, "\nReframed (%s): %s is %s: %s\n  Reason: %s\n", r.Reframing.ID, r.Other.ID, reframeWord(r, e.Decision.Question), indent(r.Other.Text, "  "), indent(r.Reframing.Reason, "  "))
		}
		related(b, e)
	}},
}

// Sections names the sections, for `explain --section`.
var Sections = func() []string {
	var out []string
	for _, s := range sections {
		out = append(out, s.name)
	}
	return out
}()

// A part is a piece of the summary: its abridged form, the bytes it may
// use, and the section that has it in full. The parts come in order of
// importance, and bytes a part does not use go to the parts after it.
type part struct {
	name    string
	section string
	budget  int
	write   func(a *abridger, e *query.Explanation)
}

// stub is the least a part that has anything says: that it exists and
// where it is. Room for it is set aside before the budget is shared, so no
// part disappears from the summary without a trace.
func (p part) stub() string {
	return fmt.Sprintf("\n%s: left out for space; in full: --section %s.\n", p.name, p.section)
}

var parts = []part{
	{"Status", "related", 900, statusPart},
	{"Question", "context", 300, func(a *abridger, e *query.Explanation) {
		if q := e.Question; q != nil {
			a.printf("\n## Question %s\n\n%s\n", q.ID, a.clip(block(q.Text), clipShort))
			if q.Background != "" {
				a.omitted()
			}
		}
	}},
	{"Reframings", "related", 80, func(a *abridger, e *query.Explanation) {
		if n := len(e.Reframings); n > 0 {
			a.printf("The question was reframed %d time(s).\n", n)
			a.omitted()
		}
	}},
	{"Decision", "context", 1000, func(a *abridger, e *query.Explanation) {
		a.printf("\n## Decision\n\n%s\n", block(e.Decision.Statement))
	}},
	{"Rationale", "context", 1000, func(a *abridger, e *query.Explanation) {
		a.printf("\n## Rationale\n\n%s\n", block(e.Decision.Rationale))
	}},
	{"Reconsider when", "reconsider", 600, func(a *abridger, e *query.Explanation) {
		a.printf("\n## Reconsider when\n\n")
		a.list(len(e.Decision.ReconsiderWhen), func(i int) {
			r := e.Decision.ReconsiderWhen[i]
			a.printf("- %s", indent(a.clip(r.Text, clipShort), "  "))
			if len(r.Claims) > 0 {
				a.printf(" (concerns %s)", a.clip(strings.Join(r.Claims, ", "), 60))
			}
			a.printf("\n")
		})
	}},
	{"Options", "arguments", 650, func(a *abridger, e *query.Explanation) {
		d := e.Decision
		if len(d.Options) == 0 {
			return
		}
		a.printf("\n## Options\n\n")
		a.list(len(d.Options), func(i int) {
			o := d.Options[i]
			state := "rejected"
			if o.Chosen {
				state = "chosen"
			}
			a.printf("- %s (%s) %s\n", o.ID, state, indent(a.clip(o.Text, clipShort), "  "))
			if o.RejectedBecause != "" {
				a.printf("  Rejected because: %s\n", indent(a.clip(o.RejectedBecause, clipShort), "  "))
			}
		})
		if len(d.Arguments) > 0 {
			a.printf("%d argument(s) for and against them.\n", len(d.Arguments))
			a.omitted()
		}
	}},
	{"Criteria", "arguments", 300, func(a *abridger, e *query.Explanation) {
		d := e.Decision
		if len(d.Criteria) == 0 {
			return
		}
		a.printf("\n## Criteria\n\n")
		a.list(len(d.Criteria), func(i int) {
			c := d.Criteria[i]
			prio := ""
			if c.Priority != "" {
				prio = " [" + c.Priority + "]"
			}
			a.printf("- %s%s %s\n", c.ID, prio, indent(a.clip(c.Text, clipShort), "  "))
		})
	}},
	{"Claims", "claims", 550, func(a *abridger, e *query.Explanation) {
		d := e.Decision
		if len(d.Claims) == 0 {
			return
		}
		a.printf("\n## Claims\n\n")
		a.list(len(d.Claims), func(i int) {
			c := d.Claims[i]
			a.printf("- %s [%s] %s\n", c.ID, a.clip(strings.Join(claimTags(c, e.Verdicts[c.ID]), ", "), 120), a.line(c.Text, clipShort))
		})
		a.omitted() // provenance is only in the section
	}},
	{"Expected consequences", "consequences", 300, func(a *abridger, e *query.Explanation) {
		cq := e.Decision.Consequences
		if cq == nil || len(cq.Expected)+len(cq.AcceptedTradeoffs) == 0 {
			return
		}
		a.printf("\n## Expected consequences\n\n")
		items := append([]string{}, cq.Expected...)
		for _, x := range cq.AcceptedTradeoffs {
			items = append(items, "Accepted trade-off: "+x)
		}
		a.list(len(items), func(i int) { a.printf("- %s\n", indent(a.clip(items[i], clipShort), "  ")) })
	}},
	{"Added after the decision", "annotations", 400, func(a *abridger, e *query.Explanation) {
		if len(e.Annotations) == 0 {
			return
		}
		// Newest first: when a new annotation is what changed, it is shown.
		as := slices.Clone(e.Annotations)
		slices.SortStableFunc(as, func(x, y *decision.Annotation) int { return strings.Compare(y.Recorded.At, x.Recorded.At) })
		a.printf("\n## Added after the decision\n\nThese were not reasons the decision had when it was made. Newest first.\n\n")
		a.list(len(as), func(i int) {
			x := as[i]
			a.printf("- %s on %s: %s\n", x.ID, annotationTarget(x), a.line(x.Text, clipShort))
		})
		a.omitted() // provenance is only in the section
	}},
	{"Related decisions", "related", 250, func(a *abridger, e *query.Explanation) {
		if len(e.Related) == 0 {
			return
		}
		a.printf("\n## Related decisions\n\n")
		a.list(len(e.Related), func(i int) {
			r := e.Related[i]
			a.printf("- %s %s [%s, %s] %s\n", r.Type, r.Decision.ID, r.Decision.Force, r.Lifecycle, a.clip(FirstLine(r.Decision.Statement), clipShort))
		})
	}},
	{"Context", "context", 150, func(a *abridger, e *query.Explanation) {
		if c := e.Decision.Context; c != "" {
			a.printf("\n## Context\n\n%s\n", block(c))
		}
	}},
}

// statusPart writes how the decision stands: force, scope, lifecycle,
// replacements and withdrawals, problems and whether the corpus could be
// read whole. Its section, related, has all of it.
func statusPart(a *abridger, e *query.Explanation) {
	d := e.Decision
	a.printf("\nForce: %s\n", d.Force)
	a.printf("Scope: %s", a.clip(strings.Join(d.Scope.Include, ", "), 150))
	if len(d.Scope.Exclude) > 0 {
		a.printf(" (excluding %s)", a.clip(strings.Join(d.Scope.Exclude, ", "), 150))
	}
	a.printf("\nRecorded: %s by %s\n", d.Recorded.At, a.clip(d.Recorded.By, 80))
	a.printf("Status: %s\n", e.Status.Lifecycle)
	if n := len(e.Unreadable); n > 0 {
		a.printf("Incomplete: %d record file(s) could not be read, so this explanation may lack a withdrawal, successor, annotation or reframing; validate lists them.\n", n)
	}
	a.list(len(e.Successors), func(i int) {
		s := e.Successors[i]
		a.printf("Superseded by: %s [%s] %s\n", s.ID, s.Force, a.clip(FirstLine(s.Statement), 150))
	})
	if len(e.InEffect) > 0 && !slices.Equal(e.InEffect, e.Status.SupersededBy) {
		a.printf("Now in effect instead: %s\n", a.clip(strings.Join(e.InEffect, ", "), 150))
	}
	a.list(len(e.Withdrawals), func(i int) {
		w := e.Withdrawals[i]
		a.printf("Withdrawn by: %s on %s by %s\n  Reason: %s\n", w.ID, w.Recorded.At, a.clip(w.Recorded.By, 80), indent(a.clip(w.Reason, clipShort), "  "))
	})
	if len(d.Supersedes) > 0 {
		a.printf("Supersedes: %s\n", a.clip(strings.Join(d.Supersedes, ", "), 150))
	}
	a.list(len(e.Diagnostics), func(i int) {
		dg := e.Diagnostics[i]
		a.printf("%s: %s\n", diagnosticLabel(dg), a.clip(dg.Message, clipShort))
	})
}

// abridger writes one part of a summary and notes whether it left
// anything out.
type abridger struct {
	b   strings.Builder
	cut bool
}

func (a *abridger) printf(format string, args ...any) { fmt.Fprintf(&a.b, format, args...) }

// omitted notes that the part leaves out something its section has.
func (a *abridger) omitted() { a.cut = true }

// line labels a text of this decision by its first line, clipped to n
// bytes, and notes when that leaves anything out. Labels of other records
// need no note: their ID is how to read them in full.
func (a *abridger) line(s string, n int) string {
	l := a.clip(FirstLine(s), n)
	if l != strings.TrimSpace(s) {
		a.cut = true
	}
	return l
}

func (a *abridger) clip(s string, n int) string {
	if len(s) > n {
		a.cut = true
	}
	return clip(s, n)
}

// list writes the first capList items.
func (a *abridger) list(n int, item func(int)) {
	for i := range min(n, capList) {
		item(i)
	}
	if n > capList {
		a.printf("(%d more)\n", n-capList)
		a.cut = true
	}
}

// render returns the part within budget bytes, naming its section if
// anything was left out.
func (a *abridger) render(section string, budget int) string {
	more := fmt.Sprintf("(Abridged; in full: --section %s.)\n", section)
	text := a.b.String()
	if !a.cut && len(text) <= budget {
		return text
	}
	if limit := budget - len(more) - len("…\n"); len(text) > limit {
		limit = max(limit, 0)
		for limit > 0 && !utf8.RuneStart(text[limit]) {
			limit--
		}
		text = text[:limit] + "…\n"
	}
	return text + more
}

// ExplainSummary renders the summary of an explanation, ending with its
// receipt.
func ExplainSummary(e *query.Explanation, inv Invocation) string {
	d := e.Decision
	var b strings.Builder
	fmt.Fprintf(&b, "# %s: %s\n", d.ID, FirstLine(d.Statement))
	tail := fmt.Sprintf("\nIn full: `%s`.\n", inv.Cmd("explain", d.ID, "--section", "<"+strings.Join(Sections, "|")+">"))
	if len(tail) > maxTail {
		// A repository path too long to repeat; the agent has it already.
		tail = fmt.Sprintf("\nIn full: run this command again, with the same --root, as `explain %s --section <%s>`.\n", d.ID, strings.Join(Sections, "|"))
	}
	// Each part is written in full first. The title, the tail, the receipt
	// and a stub for every part that has anything are set aside; the rest
	// is shared in order of importance. A part gets its own share plus what
	// earlier parts left, as far as the rest goes; one that cannot fit even
	// abridged is replaced by its stub.
	written := make([]abridger, len(parts))
	stubs := 0
	for i, p := range parts {
		p.write(&written[i], e)
		if written[i].b.Len() > 0 {
			stubs += len(p.stub())
		}
	}
	left := SummaryBudget - b.Len() - len(tail) - receiptRoom - stubs
	carry := 0
	for i, p := range parts {
		a := &written[i]
		if a.b.Len() == 0 {
			carry += p.budget
			continue
		}
		stub := p.stub()
		allowed := min(p.budget+carry, left+len(stub))
		text := a.render(p.section, allowed)
		if len(text) > allowed {
			text = stub
		}
		left -= len(text) - len(stub)
		carry = max(p.budget+carry-len(text), 0)
		b.WriteString(text)
	}
	b.WriteString(tail)
	text := b.String()
	r := Receipt{DecisionID: d.ID, ContentHash: e.ContentHash(), PayloadHash: payloadHash(text)}
	return strings.TrimRight(text, " \t\r\n") + "\n\n" + FormatReceipt(r) + "\n"
}

// ExplainSection renders page n of one section of an explanation in full.
func ExplainSection(e *query.Explanation, name string, at PageRef, inv Invocation) (string, int, error) {
	d := e.Decision
	i := slices.IndexFunc(sections, func(s section) bool { return s.name == name })
	if i < 0 {
		return "", 0, fmt.Errorf("unknown section %q; use one of %s", name, strings.Join(Sections, ", "))
	}
	var b strings.Builder
	sections[i].full(&b, e)
	if strings.TrimSpace(b.String()) == "" {
		fmt.Fprintf(&b, "%s records no %s.\n", d.ID, name)
	}
	heading := fmt.Sprintf("# %s: %s (section %s)", d.ID, FirstLine(d.Statement), name)
	return Page(heading, b.String(), at, inv, "explain", d.ID, "--section", name)
}

func diagnosticLabel(d corpus.Diagnostic) string {
	if d.Severity == corpus.SeverityError {
		return "Problem"
	}
	return "Warning"
}

// Document writes the whole explanation as a stand-alone Markdown document
// for people, in the spirit of an architecture decision record.
func Document(w io.Writer, e *query.Explanation) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s: %s\n", e.Decision.ID, FirstLine(e.Decision.Statement))
	header(&b, e)
	incompleteNote(&b, len(e.Unreadable), "this document", DefaultInvocation)
	question(&b, e)
	decisionBody(&b, e.Decision)
	criteria(&b, e.Decision)
	if len(e.Decision.Options) > 0 {
		b.WriteString("\n## Options\n\n")
		optionsFull(&b, e.Decision)
	}
	if len(e.Decision.Claims) > 0 {
		b.WriteString("\n## Claims\n\n")
		claimsFull(&b, e)
	}
	consequences(&b, e.Decision)
	reconsider(&b, e.Decision)
	if len(e.Annotations) > 0 {
		b.WriteString("\n## Added after the decision\n\n")
		b.WriteString("These were not reasons the decision had when it was made.\n\n")
		annotationsFull(&b, e.Annotations)
	}
	related(&b, e)
	_, err := io.WriteString(w, b.String())
	return err
}

func header(b *strings.Builder, e *query.Explanation) {
	d := e.Decision
	b.WriteString("\n")
	fmt.Fprintf(b, "Force: %s\n", d.Force)
	fmt.Fprintf(b, "Scope: %s", strings.Join(d.Scope.Include, ", "))
	if len(d.Scope.Exclude) > 0 {
		fmt.Fprintf(b, " (excluding %s)", strings.Join(d.Scope.Exclude, ", "))
	}
	b.WriteString("\n")
	fmt.Fprintf(b, "Recorded: %s by %s\n", d.Recorded.At, d.Recorded.By)
	fmt.Fprintf(b, "Status: %s\n", e.Status.Lifecycle)
	for _, s := range e.Successors {
		fmt.Fprintf(b, "Superseded by: %s [%s] %s\n", s.ID, s.Force, FirstLine(s.Statement))
	}
	if len(e.InEffect) > 0 && !slices.Equal(e.InEffect, e.Status.SupersededBy) {
		fmt.Fprintf(b, "Now in effect instead: %s\n", strings.Join(e.InEffect, ", "))
	}
	for _, w := range e.Withdrawals {
		fmt.Fprintf(b, "Withdrawn by: %s on %s by %s\n  Reason: %s\n", w.ID, w.Recorded.At, w.Recorded.By, indent(w.Reason, "  "))
	}
	if len(d.Supersedes) > 0 {
		fmt.Fprintf(b, "Supersedes: %s\n", strings.Join(d.Supersedes, ", "))
	}
	diagnostics(b, e.Diagnostics)
}

// diagnostics writes corpus problems that concern a decision.
func diagnostics(b *strings.Builder, ds []corpus.Diagnostic) {
	for _, d := range ds {
		fmt.Fprintf(b, "%s: %s\n", diagnosticLabel(d), d.Message)
	}
}

func question(b *strings.Builder, e *query.Explanation) {
	q := e.Question
	if q == nil {
		return
	}
	fmt.Fprintf(b, "\n## Question %s\n\n%s\n", q.ID, block(q.Text))
	if q.Background != "" {
		fmt.Fprintf(b, "\n%s\n", block(q.Background))
	}
	for _, r := range e.Reframings {
		fmt.Fprintf(b, "\nReframed (%s): %s is %s: %s\n  Reason: %s\n", r.Reframing.ID, r.Other.ID, reframeWord(r, q.ID), FirstLine(r.Other.Text), indent(r.Reframing.Reason, "  "))
	}
}

func decisionBody(b *strings.Builder, d *decision.Decision) {
	fmt.Fprintf(b, "\n## Decision\n\n%s\n", block(d.Statement))
	fmt.Fprintf(b, "\n## Rationale\n\n%s\n", block(d.Rationale))
	if d.Context != "" {
		fmt.Fprintf(b, "\n## Context\n\n%s\n", block(d.Context))
	}
}

func criteria(b *strings.Builder, d *decision.Decision) {
	if len(d.Criteria) == 0 {
		return
	}
	b.WriteString("\n## Criteria\n\n")
	for _, c := range d.Criteria {
		prio := ""
		if c.Priority != "" {
			prio = " [" + c.Priority + "]"
		}
		fmt.Fprintf(b, "- %s%s %s\n", c.ID, prio, indent(c.Text, "  "))
	}
}

func optionsFull(b *strings.Builder, d *decision.Decision) {
	for _, o := range d.Options {
		state := "rejected"
		if o.Chosen {
			state = "chosen"
		}
		fmt.Fprintf(b, "- %s (%s) %s\n", o.ID, state, indent(o.Text, "  "))
		if o.RejectedBecause != "" {
			fmt.Fprintf(b, "  Rejected because: %s\n", indent(o.RejectedBecause, "  "))
		}
		for _, a := range d.Arguments {
			if a.Option != o.ID {
				continue
			}
			fmt.Fprintf(b, "  - %s", a.Stance)
			if a.Criterion != "" {
				fmt.Fprintf(b, " on %s", a.Criterion)
			}
			fmt.Fprintf(b, ": %s", indent(a.Text, "    "))
			if len(a.Claims) > 0 {
				fmt.Fprintf(b, " (rests on %s)", strings.Join(a.Claims, ", "))
			}
			b.WriteString("\n")
		}
	}
}

func claimTags(c decision.Claim, v corpus.Verdicts) []string {
	tags := []string{c.Kind, c.Status}
	if c.Assumed {
		tags = append(tags, "assumed")
	}
	tags = append(tags, "asserted by "+c.Provenance.AssertedBy, c.Provenance.Extraction)
	for _, a := range v.Assessments {
		tags = append(tags, "later "+a.Status+" ("+a.Annotation+")")
	}
	return tags
}

func claimsFull(b *strings.Builder, e *query.Explanation) {
	for _, c := range e.Decision.Claims {
		b.WriteString(ClaimLine(c))
		for _, a := range e.Verdicts[c.ID].Assessments {
			fmt.Fprintf(b, "  Later verdict: %s (%s)\n", a.Status, a.Annotation)
		}
	}
}

func consequences(b *strings.Builder, d *decision.Decision) {
	cq := d.Consequences
	if cq == nil || len(cq.Expected)+len(cq.AcceptedTradeoffs) == 0 {
		return
	}
	b.WriteString("\n## Expected consequences\n\n")
	for _, x := range cq.Expected {
		fmt.Fprintf(b, "- %s\n", indent(x, "  "))
	}
	for _, x := range cq.AcceptedTradeoffs {
		fmt.Fprintf(b, "- Accepted trade-off: %s\n", indent(x, "  "))
	}
}

func reconsider(b *strings.Builder, d *decision.Decision) {
	b.WriteString("\n## Reconsider when\n\n")
	for _, r := range d.ReconsiderWhen {
		fmt.Fprintf(b, "- %s", indent(r.Text, "  "))
		if len(r.Claims) > 0 {
			fmt.Fprintf(b, " (concerns %s)", strings.Join(r.Claims, ", "))
		}
		b.WriteString("\n")
	}
}

func annotationTarget(a *decision.Annotation) string {
	t := "the decision"
	if a.Target.Claim != "" {
		t = "claim " + a.Target.Claim
	}
	if a.Status != "" {
		t += ", marking it " + a.Status
	}
	return t
}

func annotationsFull(b *strings.Builder, as []*decision.Annotation) {
	for _, a := range as {
		fmt.Fprintf(b, "- %s on %s: %s\n", a.ID, annotationTarget(a), indent(a.Text, "  "))
		fmt.Fprintf(b, "  %s\n", provenanceLine(a.Provenance, a.Recorded.At))
		provenanceDetail(b, a.Provenance)
	}
}

func related(b *strings.Builder, e *query.Explanation) {
	if len(e.Related) == 0 {
		return
	}
	b.WriteString("\n## Related decisions\n\n")
	for _, r := range e.Related {
		fmt.Fprintf(b, "- %s %s [%s, %s] %s\n", r.Type, r.Decision.ID, r.Decision.Force, r.Lifecycle, FirstLine(r.Decision.Statement))
	}
}

// reframeWord says how the other question relates to the decision's question q.
func reframeWord(r query.ReframedQuestion, q string) string {
	rel := r.Reframing.Relation
	if r.Reframing.From != q { // q is the "to" side: invert
		switch rel {
		case "broader":
			rel = "narrower"
		case "narrower":
			rel = "broader"
		}
	}
	if rel == "related" {
		return "related"
	}
	return rel + " than this question"
}

// ClaimLine renders one claim with its status and full provenance.
func ClaimLine(c decision.Claim) string {
	var b strings.Builder
	tags := []string{c.Kind, c.Status}
	if c.Assumed {
		tags = append(tags, "assumed")
	}
	fmt.Fprintf(&b, "- %s [%s] %s\n", c.ID, strings.Join(tags, ", "), indent(c.Text, "  "))
	fmt.Fprintf(&b, "  %s\n", provenanceLine(c.Provenance, ""))
	provenanceDetail(&b, c.Provenance)
	if c.VerifyBy != "" {
		fmt.Fprintf(&b, "  Verify by: %s\n", indent(c.VerifyBy, "  "))
	}
	return b.String()
}

func provenanceLine(p decision.Provenance, at string) string {
	s := fmt.Sprintf("Asserted by %s, recorded by %s", p.AssertedBy, p.RecordedBy)
	if at != "" {
		s += " at " + at
	}
	s += " (" + p.Extraction
	if p.Source != "" {
		s += " of " + p.Source
	}
	if p.Revision != "" {
		s += " at " + p.Revision
	}
	return s + ")"
}

func provenanceDetail(b *strings.Builder, p decision.Provenance) {
	if p.Excerpt != "" {
		fmt.Fprintf(b, "  Excerpt:\n    %s\n", indent(p.Excerpt, "    "))
	}
}

// FirstLine returns the first line of s, at most clipTitle bytes, marking
// that more follows. It is the label of a record in every list.
func FirstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i] + " …"
	}
	return clip(s, clipTitle)
}

// clip shortens s to at most n bytes without splitting a character.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

func block(s string) string { return strings.TrimRight(s, "\n") }

func indent(s, prefix string) string {
	return strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n"+prefix)
}

// incompleteNote says that what follows may lack records that could not be read.
func incompleteNote(b *strings.Builder, n int, what string, inv Invocation) {
	if n > 0 {
		fmt.Fprintf(b, "Incomplete: %d record file(s) could not be read, so %s may lack a withdrawal, successor, annotation or reframing. `%s` lists them.\n", n, what, inv.Cmd("validate", "--page", "1"))
	}
}
