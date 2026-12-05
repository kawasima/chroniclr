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
	out = append(out, c.derivationCycles()...)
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
