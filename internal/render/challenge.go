package render

import (
	"fmt"
	"strings"

	"github.com/kawasima/chroniclr/internal/query"
)

// ChallengePage renders page n of what a decision rests on, for questioning
// it, as Markdown, and returns the number of pages.
func ChallengePage(ch *query.Challenge, n int, inv Invocation) (string, int, error) {
	d := ch.Decision
	var b strings.Builder
	fmt.Fprintf(&b, "Force: %s. Status: %s.\n", d.Force, ch.Status.Lifecycle)
	diagnostics(&b, ch.Diagnostics)
	incompleteNote(&b, len(ch.Unreadable), "this list", inv)
	b.WriteString("\nThis lists everything the decision rests on and what was set aside, with what to weigh in each. It does not argue for or against the decision.\n")

	fmt.Fprintf(&b, "\n## Rationale\n\n%s\n", block(d.Rationale))

	b.WriteString("\n## Claims\n\n")
	if len(ch.Claims) == 0 {
		b.WriteString("The decision records no claims; its grounds are only the rationale above.\n")
	}
	for _, r := range ch.Claims {
		b.WriteString(ClaimLine(r.Claim))
		for _, a := range r.Verdicts.Assessments {
			fmt.Fprintf(&b, "  Later verdict: %s (%s)\n", a.Status, a.Annotation)
		}
		for _, n := range r.Notes {
			fmt.Fprintf(&b, "  Note: %s\n", n)
		}
		for _, a := range r.Supports {
			fmt.Fprintf(&b, "  Supports: %s %s", a.Stance, a.Option)
			if a.Criterion != "" {
				fmt.Fprintf(&b, " on %s", a.Criterion)
			}
			fmt.Fprintf(&b, ": %s\n", indent(a.Text, "    "))
		}
		for _, rc := range r.Reconsider {
			fmt.Fprintf(&b, "  Named in reconsider condition: %s\n", indent(rc.Text, "    "))
		}
	}

	if q := ch.Questions; q != nil {
		b.WriteString("\n## Questions\n\n")
		fmt.Fprintf(&b, "- Answers %s: %s\n", q.Self.ID, indent(q.Self.Text, "  "))
		if len(q.Current) > 0 {
			fmt.Fprintf(&b, "  Current decisions: %s\n", strings.Join(q.Current, ", "))
		}
		for _, group := range []struct {
			label string
			links []query.LinkedQuestion
		}{{"Broader", q.Broader}, {"Narrower", q.Narrower}, {"Related", q.Related}} {
			for _, l := range group.links {
				fmt.Fprintf(&b, "- %s %s: %s\n", group.label, l.Question.ID, indent(l.Question.Text, "  "))
				fmt.Fprintf(&b, "  Via reframing %s\n", strings.Join(l.Via, " → "))
				if len(l.Current) > 0 {
					fmt.Fprintf(&b, "  Current decisions: %s\n", strings.Join(l.Current, ", "))
				} else {
					b.WriteString("  No decision answers it yet.\n")
				}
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

	reconsider(&b, d)

	if len(ch.Foundations) > 0 {
		b.WriteString("\n## Decisions it rests on\n\n")
		for _, f := range ch.Foundations {
			fmt.Fprintf(&b, "- %s %s [%s, %s] %s\n", f.Type, f.Decision.ID, f.Decision.Force, f.Lifecycle, FirstLine(f.Decision.Statement))
			for _, dg := range f.Diagnostics {
				fmt.Fprintf(&b, "  %s: %s\n", dg.Severity, dg.Message)
			}
		}
	}
	if len(ch.Annotations) > 0 {
		b.WriteString("\n## Added after the decision\n\n")
		annotationsFull(&b, ch.Annotations)
	}
	heading := fmt.Sprintf("# Challenging %s: %s", d.ID, clip(FirstLine(d.Statement), 300))
	return Page(heading, b.String(), n, func(next int) string {
		return inv.Cmd("challenge", d.ID, "--page", fmt.Sprint(next))
	})
}
