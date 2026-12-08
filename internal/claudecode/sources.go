package claudecode

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/intake"
	"github.com/kawasima/chroniclr/internal/plain"
	"github.com/kawasima/chroniclr/internal/render"
	"github.com/kawasima/chroniclr/internal/session"
	"github.com/kawasima/chroniclr/internal/source"
	"github.com/kawasima/chroniclr/internal/worktree"
)

// scanLimit is the most commits of the canonical branch a hook searches
// for references; more wait for sources pending.
const scanLimit = 500

// survey surveys the sources of the corpus c from the cache alone: hooks
// never run adapters. It returns nil when the corpus uses no source, and
// what it could not see among the report's problems. tree is the working
// tree as the hook has just observed it, or nil to observe it here.
func survey(c *corpus.Corpus, tree *worktree.Snapshot) *intake.Report {
	// A corpus that uses no source is not surveyed, so nothing outside it,
	// the user's imports.yaml included, can trouble its hooks.
	cfg, err := corpus.ReadConfig(c.Root)
	if err != nil {
		return &intake.Report{Problems: []string{fmt.Sprintf("its configuration cannot be read: %v", err)}}
	}
	if len(cfg.Sources) == 0 && len(c.Examinations) == 0 {
		return nil
	}
	w, err := intake.Open(c, time.Now())
	if err != nil {
		return &intake.Report{Problems: []string{fmt.Sprintf("its sources cannot be surveyed: %v", err)}}
	}
	if !w.InUse() {
		return nil
	}
	if tree != nil {
		w.Dirty = intake.Observed(tree)
	}
	var problems []string
	cached := cachedDescriptions(w)
	switch err := w.Scan(scanLimit, cached); {
	case errors.Is(err, intake.ErrTooMuchHistory):
		problems = append(problems, fmt.Sprintf("more than %d commits of the canonical branch wait to be searched for references", scanLimit))
	case err != nil:
		problems = append(problems, fmt.Sprintf("the commit history could not be read: %v", err))
	}
	current, err := w.CurrentWork(cached)
	if err != nil {
		problems = append(problems, fmt.Sprintf("current work could not be read: %v", err))
	}
	r := w.Survey(current)
	r.Problems = append(problems, r.Problems...)
	return &r
}

// cachedDescriptions returns the descriptions of the corpus's kinds the
// cache holds: hooks describe nothing.
func cachedDescriptions(w *intake.Work) map[string]source.Description {
	if cc, err := w.Store.Corpus(w.Identity); err == nil {
		return cc.Descriptions
	}
	return nil
}

// appendSources tells, at the start of a session, how many outside
// sources need examining and what the survey r of the corpus at root could
// not see.
func appendSources(n *notice, root string, r *intake.Report, inv render.Invocation) {
	if r == nil {
		return
	}
	if len(r.Entries) == 0 && len(r.Problems) == 0 {
		return
	}
	head := fmt.Sprintf("Chroniclr: outside sources%s%s: %d pending, %d unresolved, %d unknown, %d deferred, %d not authorized.",
		inCorpus(root, inv, false), observedAs(r), r.Count(intake.Due), r.Count(intake.Unresolved), r.Count(intake.Unknown), r.Count(intake.Deferred), r.Count(intake.NotAuthorized))
	trailer := fmt.Sprintf("Run `%s` to bring them up to date and list them, and examine what is pending (see the chroniclr skill).", inv.Cmd("sources", "pending"))
	if len(r.Problems) == 0 {
		n.add(head + " " + trailer)
		return
	}
	var ls []string
	for _, p := range r.Problems {
		ls = append(ls, "- "+plain.OneLine(p))
	}
	n.list(head+" The survey is incomplete:", ls, nil, "", trailer)
}

// observedAs says as which account each kind was last observed, so that
// a switch of account since shows.
func observedAs(r *intake.Report) string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(r.Accounts)) {
		parts = append(parts, plain.Line(k)+" as "+plain.Line(cmp.Or(r.Accounts[k], "an unnamed account")))
	}
	if len(parts) == 0 {
		return ""
	}
	return " (observed " + strings.Join(parts, ", ") + ")"
}

// appendCurrentSources tells, at the end of a turn, the outside sources
// current work refers to that need examining and that the agent was not
// told of as they are now, from the survey r of the corpus at root.
func appendCurrentSources(n *notice, ctx *session.Context, root string, r *intake.Report, inv render.Invocation) {
	if r == nil {
		return
	}
	var entries, refused []intake.Entry
	var ls, rs []string
	for _, e := range r.Entries {
		if !e.Current || e.Status == intake.Deferred || ctx.ToldSource(root, e.Name(), toldOf(e)) {
			continue
		}
		line := "- " + plain.Line(e.Name()) + ": " + string(e.Status) + ", " + plain.Line(e.Reason)
		if e.Status == intake.NotAuthorized {
			refused, rs = append(refused, e), append(rs, line)
			continue
		}
		entries = append(entries, e)
		ls = append(ls, line)
	}
	if len(ls) > 0 {
		shown, _ := n.list(fmt.Sprintf("Chroniclr: the current work refers to outside sources that need examining%s:", inCorpus(root, inv, false)), ls, nil,
			inv.Cmd("sources", "pending"),
			fmt.Sprintf("Read each with `%s <source>` and record what came of it with `%s` before the work is merged.", inv.Cmd("sources", "read"), inv.Cmd("examine")))
		for _, e := range entries[:shown] {
			ctx.TellSource(root, e.Name(), toldOf(e))
		}
	}
	if len(rs) > 0 {
		// A source the corpus may not import is never to be read; the
		// person decides whether to grant it.
		shown, _ := n.list(fmt.Sprintf("Chroniclr: the current work refers to outside sources this corpus may not import%s:", inCorpus(root, inv, false)), rs, nil,
			inv.Cmd("sources", "pending"),
			"Do not read them. Tell the person: they can be examined only after the person grants their scope in imports.yaml.")
		for _, e := range refused[:shown] {
			ctx.TellSource(root, e.Name(), toldOf(e))
		}
	}
}

// toldOf is what the agent is told of an entry; it is told again when
// this changes.
func toldOf(e intake.Entry) string {
	return strings.Join([]string{string(e.Status), e.Revision, strings.Join(e.Heads, ",")}, "\x00")
}
