package query

import (
	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
)

// Challenge collects what an agent needs to question a decision: claims that
// are not settled, the questions above the one it answers, the options it
// turned down, the criteria and their weight, the conditions it named for
// revisiting it, and the decisions it rests on. It generates no arguments of
// its own and ranks nothing; judging is left to the reader.
type Challenge struct {
	Decision       *decision.Decision         `json:"decision"`
	Status         corpus.Status              `json:"status"`
	OpenClaims     []OpenClaim                `json:"openClaims"`
	Questions      []QuestionLink             `json:"questions"`
	Rejected       []RejectedOption           `json:"rejected"`
	Criteria       []decision.Criterion       `json:"criteria"`
	ReconsiderWhen []decision.Reconsideration `json:"reconsiderWhen"`
	Foundations    []Foundation               `json:"foundations"`
	Annotations    []*decision.Annotation     `json:"annotations"`
}

// OpenClaim is a claim whose truth is not settled, with what depends on it.
type OpenClaim struct {
	Claim       decision.Claim             `json:"claim"`
	Why         []string                   `json:"why"`
	Assessments []corpus.ClaimAssessment   `json:"assessments,omitempty"`
	Supports    []decision.Argument        `json:"supports,omitempty"`
	Reconsider  []decision.Reconsideration `json:"reconsider,omitempty"`
}

// QuestionLink is the decision's own question or one reached by following reframings.
type QuestionLink struct {
	Question *decision.Question `json:"question"`
	// Via is the chain of reframing IDs from the decision's question; empty for the question itself.
	Via []string `json:"via,omitempty"`
	// Relation of this question to the decision's question: self, broader, narrower or related.
	Relation string   `json:"relation"`
	Current  []string `json:"current,omitempty"` // current decisions answering it
}

// RejectedOption is an option the decision turned down, with its arguments.
type RejectedOption struct {
	Option    decision.Option     `json:"option"`
	Arguments []decision.Argument `json:"arguments,omitempty"`
}

// Foundation is a decision this one is based on, refines or requires.
type Foundation struct {
	Type      string             `json:"type"`
	Decision  *decision.Decision `json:"decision"`
	Lifecycle string             `json:"lifecycle"`
	Warnings  []string           `json:"warnings,omitempty"`
}

// ChallengeDecision gathers the challenge for the decision named by ref.
func ChallengeDecision(c *corpus.Corpus, ref string) (*Challenge, error) {
	d, err := c.Lookup(ref)
	if err != nil {
		return nil, err
	}
	ch := &Challenge{Decision: d, Status: c.Status(d.ID), Criteria: d.Criteria, ReconsiderWhen: d.ReconsiderWhen, Annotations: c.AnnotationsOf(d.ID)}
	for _, cl := range d.Claims {
		as := c.Assessments(d.ID, cl.ID)
		why := doubts(cl, as)
		if len(why) == 0 {
			continue
		}
		oc := OpenClaim{Claim: cl, Why: why, Assessments: as}
		for _, a := range d.Arguments {
			if contains(a.Claims, cl.ID) {
				oc.Supports = append(oc.Supports, a)
			}
		}
		for _, r := range d.ReconsiderWhen {
			if contains(r.Claims, cl.ID) {
				oc.Reconsider = append(oc.Reconsider, r)
			}
		}
		ch.OpenClaims = append(ch.OpenClaims, oc)
	}
	if q := c.Questions[d.Question]; q != nil {
		ch.Questions = questionGraph(c, q)
	}
	for _, o := range d.Options {
		if o.Chosen {
			continue
		}
		ro := RejectedOption{Option: o}
		for _, a := range d.Arguments {
			if a.Option == o.ID {
				ro.Arguments = append(ro.Arguments, a)
			}
		}
		ch.Rejected = append(ch.Rejected, ro)
	}
	for _, r := range d.Relations {
		if r.Type == "conflicts_with" {
			continue
		}
		if t := c.Decisions[r.Target]; t != nil {
			st := c.Status(t.ID)
			ch.Foundations = append(ch.Foundations, Foundation{Type: r.Type, Decision: t, Lifecycle: st.Lifecycle, Warnings: st.Warnings})
		}
	}
	return ch, nil
}

// doubts lists why a claim is open to question. A confirmed fact asserted
// and observed directly has none.
func doubts(cl decision.Claim, as []corpus.ClaimAssessment) []string {
	var why []string
	status := cl.Status
	if n := len(as); n > 0 {
		status = as[n-1].Status
		for _, a := range as {
			if a.Status != status {
				why = append(why, "later verdicts disagree")
				break
			}
		}
	}
	switch status {
	case "refuted":
		why = append(why, "refuted")
	case "unverified":
		why = append(why, "unverified")
	}
	if cl.Assumed {
		why = append(why, "the decision went ahead assuming it")
	}
	if cl.Kind == "assumption" {
		why = append(why, "recorded as an assumption")
	}
	if cl.Provenance.Extraction == "inference" {
		why = append(why, "inferred by "+cl.Provenance.AssertedBy+", not stated by a source")
	}
	if cl.Provenance.Source == "" && cl.Provenance.Extraction != "observation" {
		why = append(why, "no source given")
	}
	return why
}

// questionGraph walks reframings out from q, breadth first, in ID order.
func questionGraph(c *corpus.Corpus, q *decision.Question) []QuestionLink {
	out := []QuestionLink{{Question: q, Relation: "self", Current: c.CurrentFor(q.ID)}}
	seen := map[string]bool{q.ID: true}
	type item struct {
		id       string
		via      []string
		relation string
	}
	queue := []item{{id: q.ID, relation: "self"}}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, r := range c.ReframingsOf(cur.id) {
			other, rel := r.To, r.Relation
			if r.To == cur.id {
				other, rel = r.From, invert(r.Relation)
			}
			if seen[other] || c.Questions[other] == nil {
				continue
			}
			seen[other] = true
			// Direction relative to the decision's question: keep the first
			// hop's direction unless the walk turns around.
			if cur.relation != "self" && cur.relation != rel {
				rel = "related"
			}
			via := append(append([]string{}, cur.via...), r.ID)
			out = append(out, QuestionLink{Question: c.Questions[other], Via: via, Relation: rel, Current: c.CurrentFor(other)})
			queue = append(queue, item{id: other, via: via, relation: rel})
		}
	}
	return out
}

func invert(rel string) string {
	switch rel {
	case "broader":
		return "narrower"
	case "narrower":
		return "broader"
	}
	return rel
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
