// Package query answers questions about a loaded corpus. Everything here is
// a pure function of the corpus.
package query

import (
	"sort"
	"strings"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
)

// Match is a decision whose scope covers a path.
type Match struct {
	Decision  *decision.Decision
	MatchedBy string // the include pattern that matched
}

var forceRank = map[decision.Force]int{
	decision.ForceRequired:  0,
	decision.ForcePreferred: 1,
	decision.ForcePrecedent: 2,
}

// Resolve returns the current decisions whose scope covers rel, strongest
// force first, then by ID. Superseded and withdrawn decisions are history:
// explain still shows them, but they no longer apply.
func Resolve(c *corpus.Corpus, rel string) []Match {
	if strings.HasPrefix(rel, corpus.DirName+"/") {
		return nil // the corpus is never in scope of the decisions it holds
	}
	var out []Match
	for _, d := range c.Decisions {
		if c.Status(d.ID).Lifecycle != corpus.Current {
			continue
		}
		if p, ok := corpus.MatchScope(d.Scope, rel); ok {
			out = append(out, Match{Decision: d, MatchedBy: p})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].Decision, out[j].Decision
		if forceRank[a.Force] != forceRank[b.Force] {
			return forceRank[a.Force] < forceRank[b.Force]
		}
		return a.ID < b.ID
	})
	return out
}
