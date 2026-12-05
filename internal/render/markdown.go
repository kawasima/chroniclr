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

// Sections are the parts of an explanation that the summary only
// abridges. `chroniclr explain <ID> --section <name>` shows one in full.
var Sections = []string{"context", "arguments", "claims", "annotations", "related"}

// SummaryBudget is the most bytes the summary printed by explain may have,
// receipt included. The summary is what an agent must read before editing
// under a binding decision, so its size is fixed by construction: every
// field is clipped, every list is capped, and what is left out is named
// with the section that has it. A hook asks for at most MaxRequired
// summaries per edit, so reading them always fits in an agent's context.
const SummaryBudget = 8 * 1024

// MaxRequired is the most decisions a single edit can require reading.
const MaxRequired = 8

// Limits for the fields and lists of a summary.
const (
	clipTitle = 300
	clipLong  = 1500 // statement, rationale
	clipShort = 300  // list items
	capList   = 6
)

// ExplainSummary renders the summary of an explanation, ending with its
// receipt. It covers the decision, its status and problems, its rationale,
// the conditions for revisiting it, the options and why they were turned
// down, the criteria, a line per claim, consequences, later annotations and
// related decisions, each abridged to fit SummaryBudget.
func ExplainSummary(e *query.Explanation, inv Invocation) string {
	d := e.Decision
	var b strings.Builder
	fmt.Fprintf(&b, "# %s: %s\n", d.ID, clip(FirstLine(d.Statement), clipTitle))
	summary(&b, e, inv)
	more := fmt.Sprintf("\nMore detail: `%s`.\n", inv.Cmd("explain", d.ID, "--section", "<"+strings.Join(Sections, "|")+">"))
	text := b.String()
	// The caps keep a summary well under the budget; the cut is the last
	// guard, and it keeps the most important parts, which come first.
	limit := SummaryBudget - len(more) - 512 // the receipt and the cut notice
	if len(text) > limit {
		cut := strings.LastIndexByte(text[:limit], '\n')
		if cut < 0 {
			cut = limit
		}
		text = text[:cut] + "\n\n[The summary was cut to fit; the sections have the rest.]\n"
	}
	text += more
	r := Receipt{DecisionID: d.ID, ContentHash: e.ContentHash(), PayloadHash: payloadHash(text)}
	return strings.TrimRight(text, " \t\r\n") + "\n\n" + FormatReceipt(r) + "\n"
}

// ExplainSection renders page n of one section of an explanation in full.
func ExplainSection(e *query.Explanation, section string, n int, inv Invocation) (string, int, error) {
	var b strings.Builder
	d := e.Decision
	switch section {
	case "context":
		if d.Context != "" {
			fmt.Fprintf(&b, "%s\n", block(d.Context))
		}
		if q := e.Question; q != nil {
			fmt.Fprintf(&b, "\nQuestion %s: %s\n", q.ID, block(q.Text))
			if q.Background != "" {
				fmt.Fprintf(&b, "\nBackground:\n%s\n", block(q.Background))
			}
		}
	case "arguments":
		optionsFull(&b, d)
	case "claims":
		claimsFull(&b, e)
	case "annotations":
		annotationsFull(&b, e.Annotations)
	case "related":
		header(&b, e)
		for _, r := range e.Reframings {
			fmt.Fprintf(&b, "\nReframed (%s): %s is %s: %s\n  Reason: %s\n", r.Reframing.ID, r.Other.ID, reframeWord(r, d.Question), indent(r.Other.Text, "  "), indent(r.Reframing.Reason, "  "))
		}
		related(&b, e)
	default:
		return "", 0, fmt.Errorf("unknown section %q; use one of %s", section, strings.Join(Sections, ", "))
	}
	if strings.TrimSpace(b.String()) == "" {
		fmt.Fprintf(&b, "%s records no %s.\n", d.ID, section)
	}
	heading := fmt.Sprintf("# %s: %s (section %s)", d.ID, clip(FirstLine(d.Statement), clipTitle), section)
	return Page(heading, b.String(), n, func(next int) string {
		return inv.Cmd("explain", d.ID, "--section", section, "--page", fmt.Sprint(next))
	})
}

// summary writes the abridged explanation, most important first.
func summary(b *strings.Builder, e *query.Explanation, inv Invocation) {
	d := e.Decision
	b.WriteString("\n")
	fmt.Fprintf(b, "Force: %s\n", d.Force)
	fmt.Fprintf(b, "Scope: %s", clip(strings.Join(d.Scope.Include, ", "), clipShort))
	if len(d.Scope.Exclude) > 0 {
		fmt.Fprintf(b, " (excluding %s)", clip(strings.Join(d.Scope.Exclude, ", "), clipShort))
	}
	fmt.Fprintf(b, "\nRecorded: %s by %s\n", d.Recorded.At, d.Recorded.By)
	fmt.Fprintf(b, "Status: %s\n", e.Status.Lifecycle)
	capped(b, len(e.Successors), "related", func(i int) {
		s := e.Successors[i]
		fmt.Fprintf(b, "Superseded by: %s [%s] %s\n", s.ID, s.Force, clip(FirstLine(s.Statement), clipShort))
	})
	if len(e.InEffect) > 0 && !slices.Equal(e.InEffect, e.Status.SupersededBy) {
		fmt.Fprintf(b, "Now in effect instead: %s\n", clip(strings.Join(e.InEffect, ", "), clipShort))
	}
	capped(b, len(e.Withdrawals), "related", func(i int) {
		w := e.Withdrawals[i]
		fmt.Fprintf(b, "Withdrawn by: %s on %s by %s\n  Reason: %s\n", w.ID, w.Recorded.At, w.Recorded.By, indent(clip(w.Reason, clipShort), "  "))
	})
	if len(d.Supersedes) > 0 {
		fmt.Fprintf(b, "Supersedes: %s\n", clip(strings.Join(d.Supersedes, ", "), clipShort))
	}
	for i, dg := range e.Diagnostics {
		if i == capList {
			fmt.Fprintf(b, "(%d more problem(s): `%s`)\n", len(e.Diagnostics)-i, inv.Cmd("validate", "--page", "1"))
			break
		}
		fmt.Fprintf(b, "%s: %s\n", diagnosticLabel(dg), clip(dg.Message, clipShort))
	}
	incompleteNote(b, len(e.Unreadable), "this explanation", inv)
	if q := e.Question; q != nil {
		fmt.Fprintf(b, "\n## Question %s\n\n%s\n", q.ID, clip(block(q.Text), clipShort))
		if len(e.Reframings) > 0 {
			fmt.Fprintf(b, "Reframed %d time(s); see --section related.\n", len(e.Reframings))
		}
	}
	fmt.Fprintf(b, "\n## Decision\n\n%s\n", clip(block(d.Statement), clipLong))
	fmt.Fprintf(b, "\n## Rationale\n\n%s\n", clip(block(d.Rationale), clipLong))
	b.WriteString("\n## Reconsider when\n\n")
	capped(b, len(d.ReconsiderWhen), "context", func(i int) {
		r := d.ReconsiderWhen[i]
		fmt.Fprintf(b, "- %s", indent(clip(r.Text, clipShort), "  "))
		if len(r.Claims) > 0 {
			fmt.Fprintf(b, " (concerns %s)", strings.Join(r.Claims, ", "))
		}
		b.WriteString("\n")
	})
	if len(d.Options) > 0 {
		b.WriteString("\n## Options\n\n")
		capped(b, len(d.Options), "arguments", func(i int) {
			o := d.Options[i]
			state := "rejected"
			if o.Chosen {
				state = "chosen"
			}
			fmt.Fprintf(b, "- %s (%s) %s\n", o.ID, state, indent(clip(o.Text, clipShort), "  "))
			if o.RejectedBecause != "" {
				fmt.Fprintf(b, "  Rejected because: %s\n", indent(clip(o.RejectedBecause, clipShort), "  "))
			}
			if n := countArguments(d, o.ID); n > 0 {
				fmt.Fprintf(b, "  %d argument(s): see --section arguments\n", n)
			}
		})
	}
	if len(d.Criteria) > 0 {
		b.WriteString("\n## Criteria\n\n")
		capped(b, len(d.Criteria), "arguments", func(i int) {
			c := d.Criteria[i]
			prio := ""
			if c.Priority != "" {
				prio = " [" + c.Priority + "]"
			}
			fmt.Fprintf(b, "- %s%s %s\n", c.ID, prio, indent(clip(c.Text, clipShort), "  "))
		})
	}
	if len(d.Claims) > 0 {
		b.WriteString("\n## Claims\n\n")
		capped(b, len(d.Claims), "claims", func(i int) {
			c := d.Claims[i]
			fmt.Fprintf(b, "- %s [%s] %s\n", c.ID, strings.Join(claimTags(c, e.Verdicts[c.ID]), ", "), clip(FirstLine(c.Text), clipShort))
		})
		b.WriteString("Provenance and later verdicts: see --section claims.\n")
	}
	if cq := d.Consequences; cq != nil && len(cq.Expected)+len(cq.AcceptedTradeoffs) > 0 {
		b.WriteString("\n## Expected consequences\n\n")
		items := append([]string{}, cq.Expected...)
		for _, x := range cq.AcceptedTradeoffs {
			items = append(items, "Accepted trade-off: "+x)
		}
		capped(b, len(items), "context", func(i int) {
			fmt.Fprintf(b, "- %s\n", indent(clip(items[i], clipShort), "  "))
		})
	}
	if len(e.Annotations) > 0 {
		b.WriteString("\n## Added after the decision\n\n")
		b.WriteString("These were not reasons the decision had when it was made.\n\n")
		capped(b, len(e.Annotations), "annotations", func(i int) {
			a := e.Annotations[i]
			fmt.Fprintf(b, "- %s on %s: %s\n", a.ID, annotationTarget(a), clip(FirstLine(a.Text), clipShort))
		})
	}
	if len(e.Related) > 0 {
		b.WriteString("\n## Related decisions\n\n")
		capped(b, len(e.Related), "related", func(i int) {
			r := e.Related[i]
			fmt.Fprintf(b, "- %s %s [%s, %s] %s\n", r.Type, r.Decision.ID, r.Decision.Force, r.Lifecycle, clip(FirstLine(r.Decision.Statement), clipShort))
		})
	}
	if d.Context != "" {
		fmt.Fprintf(b, "\n## Context\n\n%s\n", clip(block(d.Context), clipShort))
		if len(d.Context) > clipShort {
			b.WriteString("Full context: see --section context.\n")
		}
	}
}

// capped writes the first capList items of a list with item, and names the
// section that has the rest.
func capped(b *strings.Builder, n int, section string, item func(int)) {
	for i := range min(n, capList) {
		item(i)
	}
	if n > capList {
		fmt.Fprintf(b, "(%d more: see --section %s)\n", n-capList, section)
	}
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

func countArguments(d *decision.Decision, option string) int {
	n := 0
	for _, a := range d.Arguments {
		if a.Option == option {
			n++
		}
	}
	return n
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
