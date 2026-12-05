package corpus

import (
	"fmt"
	"sort"

	"github.com/kawasima/chroniclr/internal/decision"
)

// Lifecycle of a decision, derived from the records that refer to it.
const (
	Current    = "current"
	Superseded = "superseded"
	Withdrawn  = "withdrawn"
)

// Status is the derived state of one decision.
type Status struct {
	Lifecycle    string   `json:"lifecycle"`
	SupersededBy []string `json:"supersededBy,omitempty"`
	WithdrawnBy  []string `json:"withdrawnBy,omitempty"`
	// Warnings are reasons to look again at a decision that is still in
	// effect. They never change its lifecycle.
	Warnings []string `json:"warnings,omitempty"`
}

// ClaimAssessment is a later verdict on a claim, from an annotation.
type ClaimAssessment struct {
	Annotation string `json:"annotation"`
	Status     string `json:"status"`
}

// index derives the reverse links. It depends only on record contents, never
// on the order files were listed in.
func (c *Corpus) index() {
	c.supersededBy = map[string][]string{}
	c.withdrawnBy = map[string][]string{}
	c.annotationsOf = map[string][]string{}
	for _, id := range sortedIDs(c.Decisions) {
		for _, old := range c.Decisions[id].Supersedes {
			c.supersededBy[old] = append(c.supersededBy[old], id)
		}
	}
	for _, id := range sortedIDs(c.Withdrawals) {
		w := c.Withdrawals[id]
		c.withdrawnBy[w.Decision] = append(c.withdrawnBy[w.Decision], id)
	}
	for _, id := range sortedIDs(c.Annotations) {
		a := c.Annotations[id]
		c.annotationsOf[a.Target.Decision] = append(c.annotationsOf[a.Target.Decision], id)
	}
}

// Status derives the lifecycle of decision id. A superseded decision stays
// superseded even if its successor is later withdrawn: going back to an
// earlier answer is a new decision, not a side effect.
func (c *Corpus) Status(id string) Status {
	s := Status{Lifecycle: Current, SupersededBy: c.supersededBy[id], WithdrawnBy: c.withdrawnBy[id]}
	switch {
	case len(s.WithdrawnBy) > 0:
		s.Lifecycle = Withdrawn
	case len(s.SupersededBy) > 0:
		s.Lifecycle = Superseded
	}
	d := c.Decisions[id]
	if d == nil {
		return s
	}
	for _, cl := range d.Claims {
		v := c.Verdicts(id, cl)
		switch {
		case v.Conflicting():
			s.Warnings = append(s.Warnings, fmt.Sprintf("claim %s has conflicting verdicts (confirmed and refuted)", cl.ID))
		case v.Has("refuted"):
			s.Warnings = append(s.Warnings, fmt.Sprintf("claim %s has been refuted; the decision may need reconsideration", cl.ID))
		}
	}
	if succ := c.currentSuccessors(id); len(succ) > 1 {
		s.Warnings = append(s.Warnings, fmt.Sprintf("superseded by competing current decisions: %v", succ))
	}
	return s
}

// currentSuccessors returns the decisions that directly supersede id and are
// still current. More than one means parallel work forked the decision.
func (c *Corpus) currentSuccessors(id string) []string {
	var out []string
	for _, s := range c.supersededBy[id] {
		if len(c.withdrawnBy[s]) == 0 && len(c.supersededBy[s]) == 0 {
			out = append(out, s)
		}
	}
	return out
}

// Verdicts collects what is known about a claim's truth: its status when the
// decision was recorded and every later verdict. Verdicts are never ordered
// by recency; disagreement is reported as such.
type Verdicts struct {
	Recorded    string            `json:"recorded"`
	Assessments []ClaimAssessment `json:"assessments,omitempty"`
	// Statuses lists the settled verdicts present (confirmed, refuted, in
	// that order), or just "unverified" when nothing settles the claim.
	Statuses []string `json:"statuses"`
}

// Has reports whether status is among the verdicts.
func (v Verdicts) Has(status string) bool {
	for _, s := range v.Statuses {
		if s == status {
			return true
		}
	}
	return false
}

// Conflicting reports whether the claim was both confirmed and refuted.
func (v Verdicts) Conflicting() bool { return v.Has("confirmed") && v.Has("refuted") }

// Verdicts returns the verdicts on one claim of a decision.
func (c *Corpus) Verdicts(decisionID string, cl decision.Claim) Verdicts {
	v := Verdicts{Recorded: cl.Status, Assessments: c.Assessments(decisionID, cl.ID)}
	seen := map[string]bool{cl.Status: true}
	for _, a := range v.Assessments {
		seen[a.Status] = true
	}
	for _, s := range []string{"confirmed", "refuted"} {
		if seen[s] {
			v.Statuses = append(v.Statuses, s)
		}
	}
	if len(v.Statuses) == 0 {
		v.Statuses = []string{"unverified"}
	}
	return v
}

// Assessments returns the later verdicts on one claim of a decision, in ID order.
func (c *Corpus) Assessments(decisionID, claimID string) []ClaimAssessment {
	var out []ClaimAssessment
	for _, aid := range c.annotationsOf[decisionID] {
		a := c.Annotations[aid]
		if a.Target.Claim == claimID && a.Status != "" {
			out = append(out, ClaimAssessment{Annotation: aid, Status: a.Status})
		}
	}
	return out
}

// AnnotationsOf returns every annotation on a decision, in ID order.
func (c *Corpus) AnnotationsOf(decisionID string) []*decision.Annotation {
	var out []*decision.Annotation
	for _, aid := range c.annotationsOf[decisionID] {
		out = append(out, c.Annotations[aid])
	}
	return out
}

// ReframingsOf returns the reframings that involve question q, in ID order.
func (c *Corpus) ReframingsOf(q string) []*decision.Reframing {
	var out []*decision.Reframing
	for _, id := range sortedIDs(c.Reframings) {
		if r := c.Reframings[id]; r.From == q || r.To == q {
			out = append(out, r)
		}
	}
	return out
}

// CurrentFor returns the current decisions answering question q, in ID order.
func (c *Corpus) CurrentFor(q string) []string {
	var out []string
	for _, id := range sortedIDs(c.Decisions) {
		if c.Decisions[id].Question == q && c.Status(id).Lifecycle == Current {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}
