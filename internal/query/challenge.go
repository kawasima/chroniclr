package query

import (
	"slices"
	"strings"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
)

// Challenge collects what an agent needs to question a decision: every
// claim it rests on with what to watch for in each, the questions around
// the one it answers, the options it turned down, the criteria and their
// weight, the conditions it named for revisiting it, the decisions it rests
// on, and what was learned later. Chroniclr does not judge the grounds; it
// makes sure the reader has everything needed to judge them.
type Challenge struct {
	Decision    *decision.Decision  `json:"decision"`
	Status      corpus.Status       `json:"status"`
	Diagnostics []corpus.Diagnostic `json:"diagnostics,omitempty"`
	// Unreadable lists files that could not be read and might hold a
	// record about the decision, such as a refuting annotation.
	Unreadable     []corpus.Diagnostic        `json:"unreadable,omitempty"`
	Claims         []ClaimReview              `json:"claims"`
	Questions      *QuestionContext           `json:"questions,omitempty"`
	Rejected       []RejectedOption           `json:"rejected"`
	Criteria       []decision.Criterion       `json:"criteria"`
	ReconsiderWhen []decision.Reconsideration `json:"reconsiderWhen"`
	Foundations    []Foundation               `json:"foundations"`
	Annotations    []*decision.Annotation     `json:"annotations"`
}

// ClaimReview is one claim with its verdicts, what depends on it, and the
// properties of its status and provenance a reader should weigh.
type ClaimReview struct {
	Claim      decision.Claim             `json:"claim"`
	Verdicts   corpus.Verdicts            `json:"verdicts"`
	Notes      []string                   `json:"notes"`
	Supports   []decision.Argument        `json:"supports,omitempty"`
	Reconsider []decision.Reconsideration `json:"reconsider,omitempty"`
}

// QuestionContext places the decision's question among the others.
type QuestionContext struct {
	Self     *decision.Question `json:"self"`
	Current  []string           `json:"current"`
	Broader  []LinkedQuestion   `json:"broader"`
	Narrower []LinkedQuestion   `json:"narrower"`
	Related  []LinkedQuestion   `json:"related"`
}

// LinkedQuestion is a question reached through reframings, with the current
// decisions answering it.
type LinkedQuestion struct {
	corpus.QuestionLink
	Current []string `json:"current"`
}

// RejectedOption is an option the decision turned down, with its arguments.
type RejectedOption struct {
	Option    decision.Option     `json:"option"`
	Arguments []decision.Argument `json:"arguments,omitempty"`
}

// Foundation is a decision this one is based on, refines or requires.
type Foundation struct {
	Type        string              `json:"type"`
	Decision    *decision.Decision  `json:"decision"`
	Lifecycle   string              `json:"lifecycle"`
	Force       decision.Force      `json:"force"`
	Diagnostics []corpus.Diagnostic `json:"diagnostics,omitempty"`
}

// ChallengeDecision gathers the challenge for the decision named by ref.
func ChallengeDecision(c *corpus.Corpus, ref string) (*Challenge, error) {
	d, err := c.Lookup(ref)
	if err != nil {
		return nil, err
	}
	ch := &Challenge{
		Decision: d, Status: c.Status(d.ID),
		Claims: []ClaimReview{}, Rejected: []RejectedOption{}, Foundations: []Foundation{},
		Criteria: d.Criteria, ReconsiderWhen: d.ReconsiderWhen, Annotations: c.AnnotationsOf(d.ID),
		Unreadable: aroundDecision(c),
	}
	// Each list is gone through once, so a decision costs what it holds
	// rather than its claims times its arguments.
	supports, reconsider, argued := map[string][]decision.Argument{}, map[string][]decision.Reconsideration{}, map[string][]decision.Argument{}
	for _, a := range d.Arguments {
		argued[a.Option] = append(argued[a.Option], a)
		for _, id := range distinct(a.Claims) {
			supports[id] = append(supports[id], a)
		}
	}
	for _, rc := range d.ReconsiderWhen {
		for _, id := range distinct(rc.Claims) {
			reconsider[id] = append(reconsider[id], rc)
		}
	}
	for _, cl := range d.Claims {
		v := c.Verdicts(d.ID, cl)
		ch.Claims = append(ch.Claims, ClaimReview{Claim: cl, Verdicts: v, Notes: ClaimNotes(cl, v), Supports: supports[cl.ID], Reconsider: reconsider[cl.ID]})
	}
	if q := c.Questions[d.Question]; q != nil {
		link := func(ls []corpus.QuestionLink) []LinkedQuestion {
			out := []LinkedQuestion{}
			for _, l := range ls {
				out = append(out, LinkedQuestion{QuestionLink: l, Current: c.CurrentFor(l.Question.ID)})
			}
			return out
		}
		ch.Questions = &QuestionContext{
			Self: q, Current: c.CurrentFor(q.ID),
			Broader: link(c.Ancestors(q.ID)), Narrower: link(c.Descendants(q.ID)), Related: link(c.Related(q.ID)),
		}
	}
	for _, o := range d.Options {
		if o.Chosen {
			continue
		}
		ch.Rejected = append(ch.Rejected, RejectedOption{Option: o, Arguments: argued[o.ID]})
	}
	for _, r := range d.Relations {
		if r.Type == "conflicts_with" {
			continue
		}
		if t := c.Decisions[r.Target]; t != nil {
			ch.Foundations = append(ch.Foundations, Foundation{Type: r.Type, Decision: t, Lifecycle: c.Status(t.ID).Lifecycle, Force: c.Force(t.ID), Diagnostics: c.DiagnosticsOf(t.ID)})
		}
	}
	ch.Diagnostics = c.DiagnosticsFor(ch.sources()...)
	return ch, nil
}

// sources lists the records the challenge was built from, so that problems
// among them, such as a cycle in the question hierarchy, are shown with it.
func (ch *Challenge) sources() []string {
	ids := []string{ch.Decision.ID}
	if q := ch.Questions; q != nil {
		ids = append(ids, q.Self.ID)
		for _, ls := range [][]LinkedQuestion{q.Broader, q.Narrower, q.Related} {
			for _, l := range ls {
				ids = append(ids, l.Question.ID)
				ids = append(ids, l.Via...)
			}
		}
	}
	for _, f := range ch.Foundations {
		ids = append(ids, f.Decision.ID)
	}
	for _, a := range ch.Annotations {
		ids = append(ids, a.ID)
	}
	return ids
}

// ClaimNotes lists what a reader should weigh before relying on a claim:
// facts about its verdicts and provenance, never a judgment of its truth.
func ClaimNotes(cl decision.Claim, v corpus.Verdicts) []string {
	var notes []string
	p := cl.Provenance
	switch {
	case v.Conflicting():
		notes = append(notes, "verdicts disagree: it has been both confirmed and refuted")
	case v.Has("refuted"):
		notes = append(notes, "refuted")
	case v.Has("unverified"):
		notes = append(notes, "not verified")
	}
	if cl.Assumed {
		notes = append(notes, "the decision went ahead assuming it")
	}
	if cl.Kind == "assumption" {
		notes = append(notes, "recorded as an assumption")
	}
	if strings.HasPrefix(p.AssertedBy, "human") && cl.Kind == "fact" && v.Has("confirmed") && p.Extraction != "observation" {
		notes = append(notes, "a person's statement of fact; being confirmed here does not mean it was checked independently")
	}
	if p.AssertedBy != p.RecordedBy {
		switch p.Extraction {
		case "summary":
			notes = append(notes, p.RecordedBy+" summarized what "+p.AssertedBy+" said; compare with the source")
		case "inference":
			notes = append(notes, p.RecordedBy+" inferred it; "+p.AssertedBy+" did not state it")
		}
	} else if p.Extraction == "inference" {
		notes = append(notes, "inferred by "+p.AssertedBy+"; no source states it")
	}
	if p.Source == "" {
		// Only an inference may lack a source (the schema requires one
		// for quotes, summaries and observations).
		notes = append(notes, "no source given; it rests on the recorder's reasoning alone")
	}
	if p.Source != "" && p.Revision == "" && mutableSource(p.Source) {
		notes = append(notes, "the source can change and no revision was recorded; it may no longer read as it did")
	}
	return notes
}

// mutableSource reports whether a source refers to something that changes
// in place, such as a file in the working tree.
func mutableSource(src string) bool {
	return strings.HasPrefix(src, "code:") || strings.HasPrefix(src, "config:") || strings.HasPrefix(src, "doc:")
}

// distinct returns ids without repeats, in their first order.
func distinct(ids []string) []string {
	seen := map[string]bool{}
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool {
		if seen[id] {
			return true
		}
		seen[id] = true
		return false
	})
}
