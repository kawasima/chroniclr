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

// Sections are the parts of an explanation that the default view only
// summarizes. `chroniclr explain <ID> --section <name>` shows one in full.
var Sections = []string{"arguments", "claims", "annotations"}

// ExplainPage renders page n (from 1) of the default view of an
// explanation, ending with its receipt, and returns the number of pages.
//
// The default view is what an agent must receive before editing under a
// binding decision: the decision, its rationale, status and problems, the
// question, the options with why each was turned down, a line per claim,
// the expected consequences and the conditions for revisiting it. Full
// arguments, claim provenance and annotations are in the sections.
func ExplainPage(e *query.Explanation, n int) (string, int, error) {
	var b strings.Builder
	brief(&b, e)
	fmt.Fprintf(&b, "\nMore detail: `chroniclr explain %s --section <%s>`.\n", e.Decision.ID, strings.Join(Sections, "|"))
	pages := paginate(b.String(), PageBudget)
	if n < 1 || n > len(pages) {
		return "", len(pages), fmt.Errorf("page %d does not exist; the explanation has %d page(s)", n, len(pages))
	}
	text := pageText(e.Decision, "", pages, n)
	r := Receipt{DecisionID: e.Decision.ID, ContentHash: e.ContentHash(), Page: n, Pages: len(pages), PayloadHash: payloadHash(text)}
	return strings.TrimRight(text, " \t\r\n") + "\n\n" + FormatReceipt(r) + "\n", len(pages), nil
}

// ExplainSection renders page n of one section of an explanation.
func ExplainSection(e *query.Explanation, section string, n int) (string, int, error) {
	var b strings.Builder
	switch section {
	case "arguments":
		optionsFull(&b, e.Decision)
	case "claims":
		claimsFull(&b, e)
	case "annotations":
		annotationsFull(&b, e.Annotations)
	default:
		return "", 0, fmt.Errorf("unknown section %q; use one of %s", section, strings.Join(Sections, ", "))
	}
	if b.Len() == 0 {
		fmt.Fprintf(&b, "%s records no %s.\n", e.Decision.ID, section)
	}
	pages := paginate(b.String(), PageBudget)
	if n < 1 || n > len(pages) {
		return "", len(pages), fmt.Errorf("page %d does not exist; the section has %d page(s)", n, len(pages))
	}
	return pageText(e.Decision, section, pages, n) + "\n", len(pages), nil
}

func pageText(d *decision.Decision, section string, pages []string, n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s: %s", d.ID, clip(FirstLine(d.Statement), 300))
	if section != "" {
		fmt.Fprintf(&b, " (section %s)", section)
	}
	if len(pages) > 1 {
		fmt.Fprintf(&b, " (page %d of %d)", n, len(pages))
	}
	b.WriteString("\n\n")
	b.WriteString(strings.TrimLeft(pages[n-1], "\n"))
	b.WriteString("\n")
	if n < len(pages) {
		cmd := "chroniclr explain " + d.ID
		if section != "" {
			cmd += " --section " + section
		}
		fmt.Fprintf(&b, "\nContinued: run `%s --page %d` (page %d of %d).\n", cmd, n+1, n, len(pages))
	}
	return b.String()
}

// Document writes the whole explanation as a stand-alone Markdown document
// for people, in the spirit of an architecture decision record.
func Document(w io.Writer, e *query.Explanation) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s: %s\n", e.Decision.ID, FirstLine(e.Decision.Statement))
	header(&b, e)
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

func brief(b *strings.Builder, e *query.Explanation) {
	d := e.Decision
	header(b, e)
	question(b, e)
	decisionBody(b, d)
	criteria(b, d)
	if len(d.Options) > 0 {
		b.WriteString("\n## Options\n\n")
		for _, o := range d.Options {
			state := "rejected"
			if o.Chosen {
				state = "chosen"
			}
			fmt.Fprintf(b, "- %s (%s) %s\n", o.ID, state, indent(o.Text, "  "))
			if o.RejectedBecause != "" {
				fmt.Fprintf(b, "  Rejected because: %s\n", indent(o.RejectedBecause, "  "))
			}
			if n := countArguments(d, o.ID); n > 0 {
				fmt.Fprintf(b, "  %d argument(s): see --section arguments\n", n)
			}
		}
	}
	if len(d.Claims) > 0 {
		b.WriteString("\n## Claims\n\n")
		for _, c := range d.Claims {
			fmt.Fprintf(b, "- %s [%s] %s\n", c.ID, strings.Join(claimTags(c, e.Verdicts[c.ID]), ", "), indent(c.Text, "  "))
		}
		b.WriteString("Provenance and later verdicts: see --section claims.\n")
	}
	consequences(b, d)
	reconsider(b, d)
	if len(e.Annotations) > 0 {
		b.WriteString("\n## Added after the decision\n\n")
		b.WriteString("These were not reasons the decision had when it was made.\n\n")
		for _, a := range e.Annotations {
			fmt.Fprintf(b, "- %s on %s: %s\n", a.ID, annotationTarget(a), clip(FirstLine(a.Text), 200))
		}
		b.WriteString("Full text and provenance: see --section annotations.\n")
	}
	related(b, e)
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
		label := "Warning"
		if d.Severity == corpus.SeverityError {
			label = "Problem"
		}
		fmt.Fprintf(b, "%s: %s\n", label, d.Message)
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

// FirstLine returns the first line of s, marking that more follows.
func FirstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i] + " …"
	}
	return s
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
