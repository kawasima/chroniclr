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
	Decision    *decision.Decision     `json:"decision"`
	Status      corpus.Status          `json:"status"`
	Question    *decision.Question     `json:"question,omitempty"`
	Reframings  []ReframedQuestion     `json:"reframings,omitempty"`
	Related     []RelatedDecision      `json:"related,omitempty"`
	Successors  []*decision.Decision   `json:"successors,omitempty"`
	Annotations []*decision.Annotation `json:"annotations,omitempty"`
}

// ReframedQuestion is a reframing of the decision's question together with the other question.
type ReframedQuestion struct {
	Reframing *decision.Reframing `json:"reframing"`
	Other     *decision.Question  `json:"other"`
}

// RelatedDecision is the target of one of the decision's relations.
type RelatedDecision struct {
	Type     string             `json:"type"`
	Decision *decision.Decision `json:"decision"`
}

// Explain gathers the explanation for the decision named by ref (a full ID or unique prefix).
func Explain(c *corpus.Corpus, ref string) (*Explanation, error) {
	d, err := c.Lookup(ref)
	if err != nil {
		return nil, err
	}
	e := &Explanation{Decision: d, Status: c.Status(d.ID), Question: c.Questions[d.Question], Annotations: c.AnnotationsOf(d.ID)}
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
		if sd := c.Decisions[s]; sd != nil {
			e.Successors = append(e.Successors, sd)
		}
	}
	for _, r := range d.Relations {
		if t := c.Decisions[r.Target]; t != nil {
			e.Related = append(e.Related, RelatedDecision{Type: r.Type, Decision: t})
		}
	}
	return e, nil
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
