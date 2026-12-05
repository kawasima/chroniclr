package render

import (
	"fmt"
	"io"
	"strings"

	"github.com/kawasima/chroniclr/internal/query"
)

// Challenge writes what can be questioned about a decision as Markdown.
func Challenge(w io.Writer, ch *query.Challenge) error {
	d := ch.Decision
	var b strings.Builder
	fmt.Fprintf(&b, "# Challenging %s: %s\n\n", d.ID, FirstLine(d.Statement))
	fmt.Fprintf(&b, "Force: %s. Status: %s.\n", d.Force, ch.Status.Lifecycle)
	for _, w := range ch.Status.Warnings {
		fmt.Fprintf(&b, "Warning: %s\n", w)
	}
	b.WriteString("\nThis lists what the decision rests on and what was set aside. It does not argue for or against the decision.\n")

	b.WriteString("\n## Claims open to question\n\n")
	if len(ch.OpenClaims) == 0 {
		b.WriteString("None recorded. Every claim is confirmed and directly sourced, or the decision records no claims.\n")
	}
	for _, oc := range ch.OpenClaims {
		b.WriteString(ClaimLine(oc.Claim))
		fmt.Fprintf(&b, "  Open because: %s\n", strings.Join(oc.Why, "; "))
		for _, a := range oc.Assessments {
			fmt.Fprintf(&b, "  Later verdict %s: %s\n", a.Annotation, a.Status)
		}
		for _, a := range oc.Supports {
			fmt.Fprintf(&b, "  Supports: %s %s", a.Stance, a.Option)
			if a.Criterion != "" {
				fmt.Fprintf(&b, " on %s", a.Criterion)
			}
			fmt.Fprintf(&b, ": %s\n", indent(a.Text, "    "))
		}
		for _, r := range oc.Reconsider {
			fmt.Fprintf(&b, "  Named in reconsider condition: %s\n", indent(r.Text, "    "))
		}
	}

	if len(ch.Questions) > 0 {
		b.WriteString("\n## Questions\n\n")
		for _, l := range ch.Questions {
			label := "Answers"
			if l.Relation != "self" {
				label = strings.ToUpper(l.Relation[:1]) + l.Relation[1:]
			}
			fmt.Fprintf(&b, "- %s %s: %s\n", label, l.Question.ID, indent(l.Question.Text, "  "))
			if len(l.Via) > 0 {
				fmt.Fprintf(&b, "  Via reframing %s\n", strings.Join(l.Via, " → "))
			}
			if len(l.Current) > 0 {
				fmt.Fprintf(&b, "  Current decisions: %s\n", strings.Join(l.Current, ", "))
			} else if l.Relation != "self" {
				b.WriteString("  No decision answers it yet.\n")
			}
		}
	}

	if len(ch.Rejected) > 0 {
		b.WriteString("\n## Options that were turned down\n\n")
		for _, r := range ch.Rejected {
			fmt.Fprintf(&b, "- %s %s\n", r.Option.ID, indent(r.Option.Text, "  "))
			if r.Option.RejectedBecause != "" {
				fmt.Fprintf(&b, "  Rejected because: %s\n", indent(r.Option.RejectedBecause, "  "))
			}
			for _, a := range r.Arguments {
				fmt.Fprintf(&b, "  - %s", a.Stance)
				if a.Criterion != "" {
					fmt.Fprintf(&b, " on %s", a.Criterion)
				}
				fmt.Fprintf(&b, ": %s\n", indent(a.Text, "    "))
			}
		}
	}

	if len(ch.Criteria) > 0 {
		b.WriteString("\n## Criteria and their weight at the time\n\n")
		for _, c := range ch.Criteria {
			prio := c.Priority
			if prio == "" {
				prio = "unstated"
			}
			fmt.Fprintf(&b, "- %s [%s] %s\n", c.ID, prio, indent(c.Text, "  "))
		}
	}

	b.WriteString("\n## Reconsider when\n\n")
	if len(ch.ReconsiderWhen) == 0 {
		b.WriteString("The decision names no condition for revisiting it.\n")
	}
	for _, r := range ch.ReconsiderWhen {
		fmt.Fprintf(&b, "- %s\n", indent(r.Text, "  "))
	}

	if len(ch.Foundations) > 0 {
		b.WriteString("\n## Decisions it rests on\n\n")
		for _, f := range ch.Foundations {
			fmt.Fprintf(&b, "- %s %s [%s, %s] %s\n", f.Type, f.Decision.ID, f.Decision.Force, f.Lifecycle, FirstLine(f.Decision.Statement))
			for _, w := range f.Warnings {
				fmt.Fprintf(&b, "  Warning: %s\n", w)
			}
		}
	}
	if len(ch.Annotations) > 0 {
		b.WriteString("\n## Added after the decision\n\n")
		for _, a := range ch.Annotations {
			fmt.Fprintf(&b, "- %s: %s\n", a.ID, indent(a.Text, "  "))
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}
