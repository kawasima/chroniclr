package render

import (
	"fmt"
	"io"
	"strings"

	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/query"
)

// Explain writes the explanation as Markdown and ends with the receipt line.
func Explain(w io.Writer, e *query.Explanation) error {
	return explain(w, e, true)
}

// Document writes the explanation as a stand-alone Markdown document for
// people, in the spirit of an architecture decision record. It carries no
// receipt.
func Document(w io.Writer, e *query.Explanation) error {
	return explain(w, e, false)
}

func explain(w io.Writer, e *query.Explanation, receipt bool) error {
	d := e.Decision
	var b strings.Builder
	fmt.Fprintf(&b, "# %s: %s\n\n", d.ID, FirstLine(d.Statement))
	fmt.Fprintf(&b, "Force: %s\n", d.Force)
	fmt.Fprintf(&b, "Scope: %s", strings.Join(d.Scope.Include, ", "))
	if len(d.Scope.Exclude) > 0 {
		fmt.Fprintf(&b, " (excluding %s)", strings.Join(d.Scope.Exclude, ", "))
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "Recorded: %s by %s\n", d.Recorded.At, d.Recorded.By)
	fmt.Fprintf(&b, "Status: %s\n", e.Status.Lifecycle)
	for _, s := range e.Successors {
		fmt.Fprintf(&b, "Superseded by: %s [%s] %s\n", s.ID, s.Force, FirstLine(s.Statement))
	}
	if len(e.Status.WithdrawnBy) > 0 {
		fmt.Fprintf(&b, "Withdrawn by: %s\n", strings.Join(e.Status.WithdrawnBy, ", "))
	}
	if len(d.Supersedes) > 0 {
		fmt.Fprintf(&b, "Supersedes: %s\n", strings.Join(d.Supersedes, ", "))
	}
	for _, w := range e.Status.Warnings {
		fmt.Fprintf(&b, "Warning: %s\n", w)
	}

	if q := e.Question; q != nil {
		fmt.Fprintf(&b, "\n## Question %s\n\n%s\n", q.ID, block(q.Text))
		if q.Background != "" {
			fmt.Fprintf(&b, "\n%s\n", block(q.Background))
		}
		for _, r := range e.Reframings {
			fmt.Fprintf(&b, "\nReframed (%s): %s is %s: %s\n  Reason: %s\n", r.Reframing.ID, r.Other.ID, reframeWord(r, q.ID), FirstLine(r.Other.Text), indent(r.Reframing.Reason, "  "))
		}
	}
	fmt.Fprintf(&b, "\n## Decision\n\n%s\n", block(d.Statement))
	if d.Context != "" {
		fmt.Fprintf(&b, "\n## Context\n\n%s\n", block(d.Context))
	}
	if len(d.Criteria) > 0 {
		b.WriteString("\n## Criteria\n\n")
		for _, c := range d.Criteria {
			prio := ""
			if c.Priority != "" {
				prio = " [" + c.Priority + "]"
			}
			fmt.Fprintf(&b, "- %s%s %s\n", c.ID, prio, indent(c.Text, "  "))
		}
	}
	if len(d.Options) > 0 {
		b.WriteString("\n## Options\n\n")
		for _, o := range d.Options {
			state := "rejected"
			if o.Chosen {
				state = "chosen"
			}
			fmt.Fprintf(&b, "- %s (%s) %s\n", o.ID, state, indent(o.Text, "  "))
			if o.RejectedBecause != "" {
				fmt.Fprintf(&b, "  Rejected because: %s\n", indent(o.RejectedBecause, "  "))
			}
			for _, a := range d.Arguments {
				if a.Option != o.ID {
					continue
				}
				fmt.Fprintf(&b, "  - %s", a.Stance)
				if a.Criterion != "" {
					fmt.Fprintf(&b, " on %s", a.Criterion)
				}
				fmt.Fprintf(&b, ": %s", indent(a.Text, "    "))
				if len(a.Claims) > 0 {
					fmt.Fprintf(&b, " (rests on %s)", strings.Join(a.Claims, ", "))
				}
				b.WriteString("\n")
			}
		}
	}
	if len(d.Claims) > 0 {
		b.WriteString("\n## Claims\n\n")
		for _, c := range d.Claims {
			b.WriteString(ClaimLine(c))
		}
	}
	if cq := d.Consequences; cq != nil && (len(cq.Expected) > 0 || len(cq.AcceptedTradeoffs) > 0) {
		b.WriteString("\n## Expected consequences\n\n")
		for _, x := range cq.Expected {
			fmt.Fprintf(&b, "- %s\n", indent(x, "  "))
		}
		for _, x := range cq.AcceptedTradeoffs {
			fmt.Fprintf(&b, "- Accepted trade-off: %s\n", indent(x, "  "))
		}
	}
	if len(d.ReconsiderWhen) > 0 {
		b.WriteString("\n## Reconsider when\n\n")
		for _, r := range d.ReconsiderWhen {
			fmt.Fprintf(&b, "- %s", indent(r.Text, "  "))
			if len(r.Claims) > 0 {
				fmt.Fprintf(&b, " (concerns %s)", strings.Join(r.Claims, ", "))
			}
			b.WriteString("\n")
		}
	}
	if len(e.Annotations) > 0 {
		b.WriteString("\n## Added after the decision\n\n")
		b.WriteString("These were not reasons the decision had when it was made.\n\n")
		for _, a := range e.Annotations {
			target := "the decision"
			if a.Target.Claim != "" {
				target = "claim " + a.Target.Claim
			}
			verdict := ""
			if a.Status != "" {
				verdict = " marks it " + a.Status
			}
			fmt.Fprintf(&b, "- %s on %s%s: %s\n", a.ID, target, verdict, indent(a.Text, "  "))
			p := a.Provenance
			fmt.Fprintf(&b, "  Asserted by %s, recorded by %s at %s (%s", p.AssertedBy, p.RecordedBy, a.Recorded.At, p.Extraction)
			if p.Source != "" {
				fmt.Fprintf(&b, " of %s", p.Source)
			}
			b.WriteString(")\n")
		}
	}
	if len(e.Related) > 0 {
		b.WriteString("\n## Related decisions\n\n")
		for _, r := range e.Related {
			fmt.Fprintf(&b, "- %s %s [%s] %s\n", r.Type, r.Decision.ID, r.Decision.Force, FirstLine(r.Decision.Statement))
		}
	}
	if receipt {
		b.WriteString("\n")
		b.WriteString(FormatReceipt(Receipt{DecisionID: d.ID, ContentHash: e.ContentHash()}))
		b.WriteString("\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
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

// ClaimLine renders one claim with its status and provenance.
func ClaimLine(c decision.Claim) string {
	var b strings.Builder
	tags := []string{c.Kind, c.Status}
	if c.Assumed {
		tags = append(tags, "assumed")
	}
	fmt.Fprintf(&b, "- %s [%s] %s\n", c.ID, strings.Join(tags, ", "), indent(c.Text, "  "))
	p := c.Provenance
	fmt.Fprintf(&b, "  Asserted by %s, recorded by %s (%s", p.AssertedBy, p.RecordedBy, p.Extraction)
	if p.Source != "" {
		fmt.Fprintf(&b, " of %s", p.Source)
	}
	b.WriteString(")\n")
	if c.VerifyBy != "" {
		fmt.Fprintf(&b, "  Verify by: %s\n", indent(c.VerifyBy, "  "))
	}
	return b.String()
}

// FirstLine returns the first line of s, marking that more follows.
func FirstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i] + " …"
	}
	return s
}

func block(s string) string { return strings.TrimRight(s, "\n") }

func indent(s, prefix string) string {
	return strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n"+prefix)
}
