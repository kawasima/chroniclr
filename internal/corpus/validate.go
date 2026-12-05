package corpus

import (
	"fmt"
	"path/filepath"
	"sort"

	"github.com/kawasima/chroniclr/internal/decision"
)

// Validate returns every problem in the corpus: files that failed to load
// (syntax, schema, single-record rules) followed by problems that involve
// more than one record. The order is deterministic.
func (c *Corpus) Validate() []Problem {
	out := append([]Problem{}, c.Problems...)
	for _, id := range sortedIDs(c.Decisions) {
		d := c.Decisions[id]
		p := c.RecordPath(id)
		if d.Question != "" && c.Questions[d.Question] == nil {
			out = append(out, Problem{p, fmt.Errorf("question %s does not exist", d.Question)})
		}
		for _, r := range d.Relations {
			if c.Decisions[r.Target] == nil {
				out = append(out, Problem{p, fmt.Errorf("%s target %s does not exist", r.Type, r.Target)})
			}
		}
	}
	for _, id := range sortedIDs(c.Decisions) {
		d := c.Decisions[id]
		for _, old := range d.Supersedes {
			if c.Decisions[old] == nil {
				out = append(out, Problem{c.RecordPath(id), fmt.Errorf("supersedes %s, which does not exist", old)})
			}
		}
		for _, r := range d.Relations {
			if r.Type == "conflicts_with" && c.Decisions[r.Target] != nil &&
				c.Status(id).Lifecycle == Current && c.Status(r.Target).Lifecycle == Current {
				out = append(out, Problem{c.RecordPath(id), fmt.Errorf("conflicts with %s and both are current", r.Target)})
			}
		}
		if succ := c.currentSuccessors(id); len(succ) > 1 {
			out = append(out, Problem{c.RecordPath(id), fmt.Errorf("superseded by competing current decisions %v; record one decision that supersedes them", succ)})
		}
	}
	for _, q := range sortedIDs(c.Questions) {
		if cur := c.CurrentFor(q); len(cur) > 1 {
			out = append(out, Problem{c.RecordPath(q), fmt.Errorf("more than one current decision answers this question: %v", cur)})
		}
	}
	for _, id := range sortedIDs(c.Withdrawals) {
		if w := c.Withdrawals[id]; c.Decisions[w.Decision] == nil {
			out = append(out, Problem{c.RecordPath(id), fmt.Errorf("withdraws %s, which does not exist", w.Decision)})
		}
	}
	for _, id := range sortedIDs(c.Annotations) {
		a := c.Annotations[id]
		d := c.Decisions[a.Target.Decision]
		switch {
		case d == nil:
			out = append(out, Problem{c.RecordPath(id), fmt.Errorf("annotates %s, which does not exist", a.Target.Decision)})
		case a.Target.Claim != "" && d.Claim(a.Target.Claim) == nil:
			out = append(out, Problem{c.RecordPath(id), fmt.Errorf("annotates claim %s, which %s does not have", a.Target.Claim, d.ID)})
		}
	}
	for _, id := range sortedIDs(c.Reframings) {
		r := c.Reframings[id]
		for _, q := range []string{r.From, r.To} {
			if c.Questions[q] == nil {
				out = append(out, Problem{c.RecordPath(id), fmt.Errorf("refers to question %s, which does not exist", q)})
			}
		}
	}
	out = append(out, c.derivationCycles()...)
	out = append(out, c.supersessionCycles()...)
	return out
}

func (c *Corpus) supersessionCycles() []Problem {
	var out []Problem
	for _, id := range sortedIDs(c.Decisions) {
		seen := map[string]bool{}
		var walk func(string) bool
		walk = func(cur string) bool {
			d := c.Decisions[cur]
			if d == nil {
				return false
			}
			for _, next := range d.Supersedes {
				if next == id {
					return true
				}
				if !seen[next] {
					seen[next] = true
					if walk(next) {
						return true
					}
				}
			}
			return false
		}
		if walk(id) {
			out = append(out, Problem{c.RecordPath(id), fmt.Errorf("supersedes cycle through %s", id)})
		}
	}
	return out
}

// RecordPath returns where the record with id is stored.
func (c *Corpus) RecordPath(id string) string {
	k, _ := decision.ParseID(id)
	return filepath.Join(c.Root, DirName, KindDir(k), id+".yaml")
}

// derivationCycles reports cycles through based_on and refines, which
// together must form a DAG.
func (c *Corpus) derivationCycles() []Problem {
	const (
		unvisited = iota
		active
		done
	)
	mark := map[string]int{}
	var out []Problem
	var visit func(id string, path []string)
	visit = func(id string, path []string) {
		switch mark[id] {
		case active:
			out = append(out, Problem{c.RecordPath(id), fmt.Errorf("based_on/refines cycle: %v", append(path, id))})
			return
		case done:
			return
		}
		mark[id] = active
		d := c.Decisions[id]
		for _, r := range d.Relations {
			if (r.Type == "based_on" || r.Type == "refines") && c.Decisions[r.Target] != nil {
				visit(r.Target, append(path, id))
			}
		}
		mark[id] = done
	}
	for _, id := range sortedIDs(c.Decisions) {
		visit(id, nil)
	}
	return out
}

func sortedIDs[V any](m map[string]V) []string {
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
