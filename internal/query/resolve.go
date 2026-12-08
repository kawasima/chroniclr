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
	Force     decision.Force // the force it binds with, raises included
	MatchedBy string         // the include pattern that matched
	// Diagnostics are the corpus problems that concern the decision.
	Diagnostics []corpus.Diagnostic
}

// Resolution is the answer to which decisions apply to a path, together
// with whether the corpus could be searched completely.
type Resolution struct {
	Matches []Match
	// Complete is false when a file that could change which decisions apply
	// or their force could not be read (corpus.UnreadableForStatus): it might
	// cover the path, withdraw a match or raise one. It says nothing about
	// decisions that were never recorded.
	Complete bool
	// Unreadable lists the files that make the resolution incomplete.
	Unreadable []corpus.Diagnostic
}

// Resolve returns the current decisions whose scope covers any of rels (the
// forms of one path, see corpus.Names.RelPaths), strongest force first, then by
// ID. Superseded and withdrawn decisions are history: explain still shows
// them, but they no longer apply. Files under .chroniclr/ are never in scope.
func Resolve(c *corpus.Corpus, rels ...string) Resolution {
	unreadable := c.UnreadableForStatus()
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
		if p, ok := corpus.MatchScope(d.Scope, rels...); ok {
			res.Matches = append(res.Matches, Match{Decision: d, Force: c.Force(d.ID), MatchedBy: p, Diagnostics: c.DiagnosticsFor(d.ID, d.Question)})
		}
	}
	sort.Slice(res.Matches, func(i, j int) bool {
		a, b := res.Matches[i], res.Matches[j]
		if a.Force != b.Force {
			return a.Force.Stronger(b.Force) // stronger first
		}
		return a.Decision.ID < b.Decision.ID
	})
	return res
}
