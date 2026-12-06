package corpus

import (
	"sort"

	"github.com/kawasima/chroniclr/internal/decision"
)

// The reframings define a hierarchy of questions: "A broader B" and
// "B narrower A" both make A a parent of B. "related" links are kept apart
// and never followed transitively.

// parentsOf returns the questions directly broader than q, in ID order.
func (c *Corpus) parentsOf(q string) []string { return c.neighbours(q, true) }

// childrenOf returns the questions directly narrower than q, in ID order.
func (c *Corpus) childrenOf(q string) []string { return c.neighbours(q, false) }

func (c *Corpus) neighbours(q string, up bool) []string {
	var out []string
	for _, e := range c.hierarchyEdges(q, up) {
		out = append(out, e.to)
	}
	sort.Strings(out)
	return out
}

type hierarchyEdge struct{ to, via string }

// hierarchyEdges returns the broader (up) or narrower questions one
// reframing away from q, in reframing ID order.
func (c *Corpus) hierarchyEdges(q string, up bool) []hierarchyEdge {
	var out []hierarchyEdge
	for _, id := range c.reframingsOf[q] {
		r := c.Reframings[id]
		parent, child := r.To, r.From // broader: To is broader than From
		switch r.Relation {
		case "narrower":
			parent, child = r.From, r.To
		case "related":
			continue
		}
		from, to := child, parent
		if !up {
			from, to = parent, child
		}
		if from == q && c.Questions[to] != nil {
			out = append(out, hierarchyEdge{to: to, via: id})
		}
	}
	return out
}

// QuestionLink is a question reached from another, with the reframings
// that lead there.
type QuestionLink struct {
	Question *decision.Question `json:"question"`
	// Via lists the reframing IDs from the starting question, in order.
	Via []string `json:"via"`
}

// Ancestors returns every question broader than q, nearest first, then by ID.
func (c *Corpus) Ancestors(q string) []QuestionLink { return c.walkHierarchy(q, true) }

// Descendants returns every question narrower than q, nearest first, then by ID.
func (c *Corpus) Descendants(q string) []QuestionLink { return c.walkHierarchy(q, false) }

func (c *Corpus) walkHierarchy(q string, up bool) []QuestionLink {
	seen := map[string]bool{q: true}
	type item struct {
		id  string
		via []string
	}
	var out []QuestionLink
	frontier := []item{{id: q}}
	for len(frontier) > 0 {
		var next []item
		for _, cur := range frontier {
			for _, e := range c.hierarchyEdges(cur.id, up) {
				if seen[e.to] {
					continue
				}
				seen[e.to] = true
				via := append(append([]string{}, cur.via...), e.via)
				out = append(out, QuestionLink{Question: c.Questions[e.to], Via: via})
				next = append(next, item{id: e.to, via: via})
			}
		}
		frontier = next
	}
	return out
}

// Related returns the questions directly related to q, without following
// further links, excluding questions that are broader or narrower than q.
func (c *Corpus) Related(q string) []QuestionLink {
	hier := map[string]bool{}
	for _, l := range append(c.Ancestors(q), c.Descendants(q)...) {
		hier[l.Question.ID] = true
	}
	var out []QuestionLink
	seen := map[string]bool{}
	for _, id := range c.reframingsOf[q] {
		r := c.Reframings[id]
		if r.Relation != "related" {
			continue
		}
		other := r.To
		if other == q {
			other = r.From
		}
		if other == q || hier[other] || seen[other] || c.Questions[other] == nil {
			continue
		}
		seen[other] = true
		out = append(out, QuestionLink{Question: c.Questions[other], Via: []string{r.ID}})
	}
	return out
}

// ReframingsOf returns the reframings that involve question q, in ID order.
func (c *Corpus) ReframingsOf(q string) []*decision.Reframing {
	var out []*decision.Reframing
	for _, id := range c.reframingsOf[q] {
		out = append(out, c.Reframings[id])
	}
	return out
}
