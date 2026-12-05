// Package query answers questions about a loaded corpus. Everything here is
// a pure function of the corpus.
package query

import (
	"sort"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
)

// Match is a decision whose scope covers a path.
type Match struct {
	Decision  *decision.Decision
	MatchedBy string // the include pattern that matched
	// Diagnostics are the corpus problems that concern the decision.
	Diagnostics []corpus.Diagnostic
}

var forceRank = map[decision.Force]int{
	decision.ForceRequired:  0,
	decision.ForcePreferred: 1,
	decision.ForcePrecedent: 2,
}

// Resolution is the answer to which decisions apply to a path, together
// with whether the corpus could be searched completely.
type Resolution struct {
	Matches []Match
	// Complete is false when decision or withdrawal files could not be
	// read: one of them might cover the path, or withdraw a match. It says
	// nothing about decisions that were never recorded.
	Complete bool
	// Unreadable lists the files that make the resolution incomplete.
	Unreadable []corpus.Diagnostic
}

// Resolve returns the current decisions whose scope covers any of rels (the
// forms of one path, see corpus.RelPaths), strongest force first, then by
// ID. Superseded and withdrawn decisions are history: explain still shows
// them, but they no longer apply. Files under .chroniclr/ are never in scope.
func Resolve(c *corpus.Corpus, rels ...string) Resolution {
	unreadable := c.Unreadable(decision.KindDecision, decision.KindWithdrawal)
	res := Resolution{Complete: len(unreadable) == 0, Unreadable: unreadable}
	for _, rel := range rels {
		if corpus.InCorpusDir(rel) {
			return Resolution{Complete: true}
		}
	}
	for _, d := range c.Decisions {
		if c.Status(d.ID).Lifecycle != corpus.Current {
			continue
		}
		for _, rel := range rels {
			if p, ok := corpus.MatchScope(d.Scope, rel); ok {
				res.Matches = append(res.Matches, Match{Decision: d, MatchedBy: p, Diagnostics: c.DiagnosticsFor(d.ID, d.Question)})
				break
			}
		}
	}
	sort.Slice(res.Matches, func(i, j int) bool {
		a, b := res.Matches[i].Decision, res.Matches[j].Decision
		if forceRank[a.Force] != forceRank[b.Force] {
			return forceRank[a.Force] < forceRank[b.Force]
		}
		return a.ID < b.ID
	})
	return res
}
