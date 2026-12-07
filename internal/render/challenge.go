package render

import (
	"fmt"
	"strings"

	"github.com/kawasima/chroniclr/internal/query"
)

// ChallengePage renders page n of what a decision rests on, for questioning
// it, as Markdown, and returns the number of pages.
func ChallengePage(ch *query.Challenge, at PageRef, inv Invocation) (string, int, error) {
	ch = readable(ch)
	d := ch.Decision
	var b strings.Builder
	fmt.Fprintf(&b, "Force: %s. %s Status: %s.\n", d.Force, d.Force.Meaning(), ch.Status.Lifecycle)
	diagnostics(&b, ch.Diagnostics)
	incompleteNote(&b, len(ch.Unreadable), "this list", inv)
	b.WriteString("\nThis lists everything the decision rests on and what was set aside, with what to weigh in each. It does not argue for or against the decision.\n")

	fmt.Fprintf(&b, "\n## Rationale\n\n%s", para(d.Rationale))

	b.WriteString("\n## Claims\n\n")
	if len(ch.Claims) == 0 {
		b.WriteString("The decision records no claims; its grounds are only the rationale above.\n")
	}
	for _, r := range ch.Claims {
		en := claimEntry(r.Claim, r.Verdicts)
		b.WriteString(en.head + en.detail)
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

	b.WriteString(list("Options that were turned down", "", len(ch.Rejected), func(i int) entry {
		return optionEntry(ch.Rejected[i].Option, ch.Rejected[i].Arguments)
	}).written())
	b.WriteString(criteriaBlock("Criteria and their weight at the time", ch.Criteria).written())
	b.WriteString(reconsiderBlock(d).written())
	b.WriteString(list("Decisions it rests on", "", len(ch.Foundations), func(i int) entry {
		f := ch.Foundations[i]
		en := decisionEntry(f.Type, f.Decision, f.Lifecycle)
		for _, dg := range f.Diagnostics {
			en.detail += "  " + diagnosticLabel(dg) + ": " + indent(dg.Message, "    ") + "\n"
		}
		return en
	}).written())
	b.WriteString(annotationsBlock(ch.Annotations).written())
	heading := fmt.Sprintf("# Challenging %s", d.ID)
	return Page(heading, b.String(), at, inv, "challenge", d.ID)
}
