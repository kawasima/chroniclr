package query

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
)

// Explanation is everything explain shows about one decision. Its content
// hash changes whenever any record that contributes to it changes.
type Explanation struct {
	Decision    *decision.Decision  `json:"decision"`
	Status      corpus.Status       `json:"status"`
	Diagnostics []corpus.Diagnostic `json:"diagnostics,omitempty"`
	Question    *decision.Question  `json:"question,omitempty"`
	Reframings  []ReframedQuestion  `json:"reframings,omitempty"`
	Related     []RelatedDecision   `json:"related,omitempty"`
	// Successors are the decisions that directly supersede this one.
	Successors []RelatedDecision `json:"successors,omitempty"`
	// InEffect are the current decisions that replace this one, directly
	// or through later decisions.
	InEffect    []string                   `json:"inEffect,omitempty"`
	Withdrawals []*decision.Withdrawal     `json:"withdrawals,omitempty"`
	Annotations []*decision.Annotation     `json:"annotations,omitempty"`
	Verdicts    map[string]corpus.Verdicts `json:"verdicts,omitempty"`
	// Unreadable lists files that could not be read. Any of them might hold
	// a record that belongs here (see aroundDecision), so the explanation
	// may be incomplete while they exist. They are left out
	// of the content hash: a broken file elsewhere does not change what was
	// recorded about this decision.
	Unreadable []corpus.Diagnostic `json:"-"`
}

// ReframedQuestion is a reframing of the decision's question together with the other question.
type ReframedQuestion struct {
	Reframing *decision.Reframing `json:"reframing"`
	Other     *decision.Question  `json:"other"`
}

// RelatedDecision is the target of one of the decision's relations.
type RelatedDecision struct {
	Type      string             `json:"type"`
	Decision  *decision.Decision `json:"decision"`
	Lifecycle string             `json:"lifecycle"`
	Force     decision.Force     `json:"force"`
}

// related labels another decision with how it stands now.
func related(c *corpus.Corpus, typ string, d *decision.Decision) RelatedDecision {
	st := c.Status(d.ID)
	return RelatedDecision{Type: typ, Decision: d, Lifecycle: st.Lifecycle, Force: st.Force}
}

// Explain gathers the explanation for the decision named by ref (a full ID or unique prefix).
func Explain(c *corpus.Corpus, ref string) (*Explanation, error) {
	d, err := c.Lookup(ref)
	if err != nil {
		return nil, err
	}
	e := &Explanation{
		Decision:    d,
		Status:      c.Status(d.ID),
		Question:    c.Questions[d.Question],
		Withdrawals: c.WithdrawalsOf(d.ID),
		Annotations: c.AnnotationsOf(d.ID),
	}
	if d.Question != "" {
		for _, r := range c.ReframingsOf(d.Question) {
			other := r.To
			if other == d.Question {
				other = r.From
			}
			if q := c.Questions[other]; q != nil {
				e.Reframings = append(e.Reframings, ReframedQuestion{Reframing: r, Other: q})
			}
		}
	}
	for _, s := range e.Status.SupersededBy {
		e.Successors = append(e.Successors, related(c, "superseded_by", c.Decisions[s]))
	}
	if e.Status.Lifecycle == corpus.Superseded {
		e.InEffect = c.CurrentSuccessors(d.ID)
	}
	for _, r := range d.Relations {
		if t := c.Decisions[r.Target]; t != nil {
			e.Related = append(e.Related, related(c, r.Type, t))
		}
	}
	e.Diagnostics = c.DiagnosticsFor(e.sources()...)
	e.Unreadable = aroundDecision(c)
	for _, cl := range d.Claims {
		if v := c.Verdicts(d.ID, cl); len(v.Assessments) > 0 {
			if e.Verdicts == nil {
				e.Verdicts = map[string]corpus.Verdicts{}
			}
			e.Verdicts[cl.ID] = v
		}
	}
	return e, nil
}

// sources lists every record the explanation shows, so that their problems
// are shown with it: a cycle among the questions, a conflict of a related
// decision, a dangling annotation.
func (e *Explanation) sources() []string {
	ids := []string{e.Decision.ID}
	if e.Question != nil {
		ids = append(ids, e.Question.ID)
	}
	for _, r := range e.Reframings {
		ids = append(ids, r.Reframing.ID, r.Other.ID)
	}
	for _, r := range e.Related {
		ids = append(ids, r.Decision.ID)
	}
	for _, s := range e.Successors {
		ids = append(ids, s.Decision.ID)
	}
	ids = append(ids, e.InEffect...)
	for _, w := range e.Withdrawals {
		ids = append(ids, w.ID)
	}
	for _, a := range e.Annotations {
		ids = append(ids, a.ID)
	}
	return ids
}

// ContentHash returns "sha256:<hex>" over the canonical JSON form of the explanation.
func (e *Explanation) ContentHash() string {
	data, err := json.Marshal(e)
	if err != nil {
		panic(err) // the explanation contains only JSON-safe values
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// aroundDecision returns the files that could not be read and might hold a
// record about a decision: its question or a broader one, a reframing, a
// withdrawal, a successor, a related decision or an annotation. Explain and
// challenge both read all of those, so they share this list.
func aroundDecision(c *corpus.Corpus) []corpus.Diagnostic {
	return c.Unreadable(decision.KindQuestion, decision.KindDecision, decision.KindWithdrawal, decision.KindAnnotation, decision.KindReframing)
}
