// Package intake finds the sources outside the corpus that need examining:
// it brings the cache up to date for the CLI, and surveys, from the cache
// and the corpus alone, what the CLI and the hooks report. Hooks never run
// adapters, so a survey never does; both use the same pending and
// scheduling functions. Like the record layer, it suggests no command.
package intake

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/gitcmd"
	"github.com/kawasima/chroniclr/internal/source"
	"github.com/kawasima/chroniclr/internal/source/github"
	"github.com/kawasima/chroniclr/internal/sourcecache"
)

// Stale is how old the last complete listing of a kind may be before a
// survey says so.
const Stale = 24 * time.Hour

// Recheck is how long the revision read of an examined source is trusted
// when nothing the listing says of it changes: a deletion may change its
// content without changing when it last changed. At most recheckPerRun
// such sources are read again in one refresh, those read longest ago
// first.
const Recheck = 7 * 24 * time.Hour

const recheckPerRun = 20

// Canonical is the canonical branch as the local repository knows it.
const Canonical = "refs/remotes/origin/HEAD"

// Work is what intake needs of one corpus.
type Work struct {
	Corpus *corpus.Corpus
	// Identity is the corpus's origin, such as github.com/owner/repo; ""
	// when it cannot be established, and then nothing is permitted by
	// default.
	Identity string
	Config   corpus.Config
	Policy   source.Policy
	Store    *sourcecache.Store
	// Git runs git at the top of the corpus's repository and returns its
	// output without the final line break.
	Git func(args ...string) (string, error)
	Now time.Time
}

// Open returns the work of the corpus c as the user's machine has it: its
// configuration, the user's imports.yaml, the cache of sources and the
// repository's origin.
func Open(c *corpus.Corpus, now time.Time) (*Work, error) {
	cfg, err := corpus.ReadConfig(c.Root)
	if err != nil {
		return nil, err
	}
	policy, err := source.LoadPolicy()
	if err != nil {
		return nil, err
	}
	store, err := sourcecache.Open()
	if err != nil {
		return nil, err
	}
	identity, _ := source.Origin(c.Root)
	return &Work{Corpus: c, Identity: identity, Config: cfg, Policy: policy, Store: store, Git: git(c.Root), Now: now}, nil
}

// git returns a function running git in dir, with its output trimmed of
// the final line break and its stderr in the error.
func git(dir string) func(args ...string) (string, error) {
	return func(args ...string) (string, error) {
		cmd := gitcmd.Command(dir, args...)
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			if msg := strings.TrimSpace(stderr.String()); msg != "" {
				return "", fmt.Errorf("%v: %s", err, msg)
			}
			return "", err
		}
		return strings.TrimSuffix(string(out), "\n"), nil
	}
}

// Kinds returns the kinds of source in use: those the configuration names.
func (w *Work) Kinds() []string { return slices.Sorted(maps.Keys(w.Config.Sources)) }

// InUse reports whether the corpus uses sources at all: it names a kind of
// source or holds an examination. A corpus that does neither is never
// told of sources.
func (w *Work) InUse() bool { return len(w.Config.Sources) > 0 || len(w.Corpus.Examinations) > 0 }

func (w *Work) schedule(kind string) source.Schedule {
	c := w.Config.Sources[kind]
	return source.Schedule{
		SettleAfter: corpus.Span(c.SettleAfter, source.DefaultSchedule.SettleAfter),
		MaxDeferral: corpus.Span(c.MaxDeferral, source.DefaultSchedule.MaxDeferral),
	}
}

// Access returns the access layer of the corpus, with the adapter of each
// kind in use: the built-in one for github, chroniclr-source-<kind> on
// PATH for any other. A kind with no adapter cannot be observed.
func (w *Work) Access() *source.Access {
	a := &source.Access{Corpus: w.Identity, Policy: w.Policy, Adapters: map[string]source.Adapter{}, Snapshots: w.Store}
	for _, k := range w.Kinds() {
		if k == github.Kind {
			if strings.Count(w.Identity, "/") >= 2 {
				a.Adapters[k] = github.New(w.Identity)
			}
			continue
		}
		if e, err := source.FindExternal(k); err == nil {
			a.Adapters[k] = e
		}
	}
	return a
}

// Heads returns the heads of a source's examinations with the revisions
// they examined.
func Heads(c *corpus.Corpus, id string) []source.Head {
	var hs []source.Head
	for _, x := range c.ExaminationHeads(id) {
		hs = append(hs, source.Head{ID: x, Revision: c.Examinations[x].Revision})
	}
	return hs
}

// RecordsOf returns the records the examinations of a source named, in ID
// order, each once.
func RecordsOf(c *corpus.Corpus, id string) []string {
	var out []string
	for _, x := range c.ExaminationsOf(id) {
		out = append(out, c.Examinations[x].Records...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// CurrentWork returns the references in the current work: the messages of
// the commits on HEAD that the canonical branch does not hold, and the
// lines added since the two parted, committed or not.
func (w *Work) CurrentWork(descriptions map[string]source.Description) ([]source.Reference, error) {
	base, err := w.Git("merge-base", Canonical, "HEAD")
	if err != nil {
		return nil, fmt.Errorf("the canonical branch (%s) cannot be read: %v", Canonical, err)
	}
	msgs, err := w.Git("log", "--format=%B", base+"..HEAD")
	if err != nil {
		return nil, err
	}
	diff, err := w.Git("diff", "-U0", "--no-color", "--no-ext-diff", base)
	if err != nil {
		return nil, err
	}
	var added strings.Builder
	for line := range strings.Lines(diff) {
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
			added.WriteString(line[1:])
		}
	}
	refs := source.Find(msgs, w.Identity, descriptions)
	for _, r := range source.Find(added.String(), w.Identity, whole(descriptions)) {
		if !slices.Contains(refs, r) {
			refs = append(refs, r)
		}
	}
	return refs, nil
}

// whole keeps the patterns that find a reference written whole, leaving
// out those that read a short one, such as #12, against the corpus's own
// origin: in code, #333 is more often a colour or an anchor than an issue.
func whole(descriptions map[string]source.Description) map[string]source.Description {
	out := map[string]source.Description{}
	for k, d := range descriptions {
		var ps []source.Pattern
		for _, p := range d.Patterns {
			if !strings.Contains(p.Locator, "${origin}") {
				ps = append(ps, p)
			}
		}
		d.Patterns = ps
		out[k] = d
	}
	return out
}

// ErrTooMuchHistory is returned by Scan when more commits wait to be
// searched than it was allowed.
var ErrTooMuchHistory = errors.New("too many commits wait to be searched for references")

// Scan searches the messages of the canonical branch's commits not yet
// searched for references and keeps what it finds in the cache. A limit
// above zero is the most commits it searches; with more it searches none.
func (w *Work) Scan(limit int) error {
	return w.Store.UpdateCorpus(w.Identity, func(cc *sourcecache.Corpus) error {
		tip, err := w.Git("rev-parse", "--verify", "--quiet", Canonical)
		if err != nil {
			return fmt.Errorf("the canonical branch (%s) cannot be read: %v", Canonical, err)
		}
		if tip == cc.Scanned {
			return nil
		}
		span := tip
		if cc.Scanned != "" {
			// A canonical branch rewritten since is searched again whole.
			if _, err := w.Git("merge-base", "--is-ancestor", cc.Scanned, tip); err == nil {
				span = cc.Scanned + ".." + tip
			}
		}
		if limit > 0 {
			n, err := w.Git("rev-list", "--count", span)
			if err != nil {
				return err
			}
			count, err := strconv.Atoi(n)
			if err != nil {
				return fmt.Errorf("git rev-list --count answered %q", n)
			}
			if count > limit {
				return ErrTooMuchHistory
			}
		}
		msgs, err := w.Git("log", "--format=%B", span)
		if err != nil {
			return err
		}
		for _, r := range source.Find(msgs, w.Identity, cc.Descriptions) {
			cc.Found[r.Locator] = r
		}
		cc.Scanned = tip
		return nil
	})
}

// Status is what a survey says of a source or a reference.
type Status string

const (
	// Due: it needs examining now.
	Due Status = "pending"
	// Unresolved: a reference not yet resolved to a source.
	Unresolved Status = "unresolved"
	// Unknown: whether it needs examining cannot be told from what was
	// observed.
	Unknown Status = "unknown"
	// Deferred: it needs examining, but is still under discussion.
	Deferred Status = "deferred"
	// NotAuthorized: it may not be imported into this corpus.
	NotAuthorized Status = "not authorized"
)

var rank = map[Status]int{Due: 0, Unresolved: 1, Unknown: 2, Deferred: 3, NotAuthorized: 4}

// Entry is a source or a reference a survey reports.
type Entry struct {
	Kind    string `json:"kind"`
	Source  string `json:"source,omitempty"`
	Locator string `json:"locator,omitempty"`
	// Scope is the scope of a reference or a source, where known.
	Scope string `json:"scope,omitempty"`
	// Revision is the source's current revision, when known.
	Revision string       `json:"revision,omitempty"`
	Need     source.State `json:"need,omitempty"`
	Status   Status       `json:"status"`
	// DueAt is when a deferred source becomes due.
	DueAt time.Time `json:"dueAt,omitzero"`
	// Current is set when current work refers to it.
	Current bool     `json:"current,omitempty"`
	Heads   []string `json:"heads,omitempty"`
	Reason  string   `json:"reason"`
}

// Name is how an entry is shown: its locator, else its source.
func (e Entry) Name() string { return cmp.Or(e.Locator, e.Source) }

// Report is what a survey found.
type Report struct {
	Entries []Entry `json:"entries"`
	// Problems say what the survey could not see; an answer with none is
	// complete.
	Problems []string `json:"problems,omitempty"`
}

// Count returns how many entries have status st.
func (r Report) Count(st Status) int {
	n := 0
	for _, e := range r.Entries {
		if e.Status == st {
			n++
		}
	}
	return n
}

// cached is what the cache knows of one corpus's sources.
type cached struct {
	corpus *sourcecache.Corpus
	obs    map[string]source.Observation
}

// observe merges observations of one source as a catalog does.
func (c *cached) observe(o source.Observation) {
	cat := sourcecache.Catalog{Sources: map[string]source.Observation{}}
	if old, ok := c.obs[o.Source]; ok {
		cat.Sources[o.Source] = old
	}
	cat.Observe(o)
	c.obs[o.Source] = cat.Sources[o.Source]
}

func (w *Work) load(r *Report) *cached {
	c := &cached{obs: map[string]source.Observation{}}
	cc, err := w.Store.Corpus(w.Identity)
	if err != nil {
		r.Problems = append(r.Problems, fmt.Sprintf("the cache of sources cannot be read (%v)", err))
		return c
	}
	c.corpus = cc
	for _, kind := range w.Kinds() {
		k, ok := cc.Catalogs[kind]
		if !ok {
			r.Problems = append(r.Problems, fmt.Sprintf("%s has never been listed", kind))
			continue
		}
		cat, err := w.Store.Catalog(k)
		if err != nil {
			r.Problems = append(r.Problems, fmt.Sprintf("the catalog of %s cannot be read (%v)", kind, err))
			continue
		}
		switch {
		case cat.LastSuccess.IsZero():
			r.Problems = append(r.Problems, fmt.Sprintf("%s has never been listed completely", kind))
		case w.Now.Sub(cat.LastSuccess) > Stale:
			r.Problems = append(r.Problems, fmt.Sprintf("%s was last listed completely on %s", kind, cat.LastSuccess.UTC().Format(time.DateOnly)))
		}
		for _, o := range cat.Sources {
			c.observe(o)
		}
		if len(cat.Refused) > 0 {
			scopes := slices.Sorted(maps.Values(cat.Refused))
			r.Problems = append(r.Problems, fmt.Sprintf("%d source(s) %s listed are in scopes this corpus may not import, such as a renamed repository: %s",
				len(cat.Refused), kind, strings.Join(slices.Compact(scopes), ", ")))
		}
	}
	for _, o := range cc.Referenced {
		c.observe(o)
	}
	return c
}

// references returns every reference to consider: those found on the
// canonical branch, in examinations and in current work.
func (w *Work) references(cc *sourcecache.Corpus, current []source.Reference) map[string]source.Reference {
	refs := map[string]source.Reference{}
	if cc != nil {
		maps.Copy(refs, cc.Found)
	}
	for _, x := range w.Corpus.Examinations {
		for _, l := range x.References {
			if _, ok := refs[l]; !ok {
				refs[l] = source.Reference{Kind: source.KindOf(l), Locator: l}
			}
		}
	}
	for _, r := range current {
		refs[r.Locator] = r
	}
	return refs
}

const noGrant = "no grant in imports.yaml lets this corpus import from "

// Survey reports, from the cache and the corpus alone, every source that
// needs examining or cannot be told, and every reference not resolved or
// not permitted. current holds the references of current work, and
// urgent sources the agent asked for by name: both are due at once. It
// records when each source was first seen needing examination.
func (w *Work) Survey(current []source.Reference, urgent ...string) Report {
	var r Report
	c := w.load(&r)
	inUse := map[string]bool{}
	for _, k := range w.Kinds() {
		inUse[k] = true
	}
	sources := map[string]bool{}
	for id := range c.obs {
		sources[id] = false
	}
	for _, x := range w.Corpus.Examinations {
		sources[x.Source] = sources[x.Source] || false
	}
	for _, id := range urgent {
		sources[id] = true
	}
	cur := map[string]bool{}
	for _, ref := range current {
		cur[ref.Locator] = true
	}
	refs := w.references(c.corpus, current)
	for _, l := range slices.Sorted(maps.Keys(refs)) {
		ref := refs[l]
		if !inUse[ref.Kind] {
			continue
		}
		if c.corpus != nil {
			if id, ok := c.corpus.Resolved[l]; ok {
				sources[id] = sources[id] || cur[l]
				continue
			}
		}
		e := Entry{Kind: ref.Kind, Locator: l, Scope: ref.Scope, Current: cur[l]}
		if c.corpus != nil && w.refused(c.corpus, l) {
			e.Scope = c.corpus.Refused[l].Scope
		}
		if e.Scope != "" && !w.Policy.Allows(w.Identity, ref.Kind, e.Scope) {
			e.Status, e.Reason = NotAuthorized, noGrant+e.Scope
		} else {
			e.Status, e.Reason = Unresolved, "not yet resolved to a source"
		}
		r.Entries = append(r.Entries, e)
	}

	needing := map[string]time.Time{}
	examined := map[string]bool{}
	for id, current := range sources {
		kind := source.KindOf(id)
		heads := Heads(w.Corpus, id)
		o, observed := c.obs[id]
		e := Entry{Kind: kind, Source: id, Locator: o.Locator, Scope: o.Scope, Revision: o.Revision, Current: current}
		for _, h := range heads {
			e.Heads = append(e.Heads, h.ID)
		}
		if c.corpus != nil && w.refused(c.corpus, id) {
			e.Scope = c.corpus.Refused[id].Scope
		}
		if e.Scope != "" && !w.Policy.Allows(w.Identity, kind, e.Scope) {
			e.Status, e.Reason = NotAuthorized, noGrant+e.Scope
			r.Entries = append(r.Entries, e)
			continue
		}
		e.Need = source.Need(o.Revision, heads)
		if e.Need == source.Examined {
			examined[id] = true
			continue
		}
		first := w.Now
		if c.corpus != nil {
			if t, ok := c.corpus.FirstSeen[id]; ok {
				first = t
			}
		}
		needing[id] = first
		due, at := source.Due(e.Need, o.ChangedAt, first, w.schedule(kind), current, w.Now)
		switch {
		case e.Need == source.Unknown && !observed:
			e.Status, e.Reason = Unknown, "examined, but not observed since"
		case e.Need == source.Unknown:
			e.Status, e.Reason = Unknown, "changed or touched since it was last read"
		case due:
			e.Status, e.Reason = Due, reason(e.Need)
		default:
			e.Status, e.DueAt, e.Reason = Deferred, at, reason(e.Need)+", still under discussion"
		}
		r.Entries = append(r.Entries, e)
	}
	slices.SortFunc(r.Entries, func(a, b Entry) int {
		return cmp.Or(cmp.Compare(rank[a.Status], rank[b.Status]), compareBool(b.Current, a.Current),
			a.DueAt.Compare(b.DueAt), cmp.Compare(a.Name(), b.Name()), cmp.Compare(a.Source, b.Source))
	})
	if c.corpus != nil {
		// When a source was first seen needing examination outlasts later
		// changes; it is forgotten once the source is seen examined, and
		// not because a survey could not see it.
		if err := w.Store.UpdateCorpus(w.Identity, func(cc *sourcecache.Corpus) error {
			maps.DeleteFunc(cc.FirstSeen, func(id string, _ time.Time) bool { return examined[id] })
			for id, t := range needing {
				if _, ok := cc.FirstSeen[id]; !ok {
					cc.FirstSeen[id] = t
				}
			}
			return nil
		}); err != nil {
			r.Problems = append(r.Problems, fmt.Sprintf("when sources were first seen could not be kept (%v)", err))
		}
	}
	return r
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

func reason(st source.State) string {
	switch st {
	case source.Unexamined:
		return "never examined"
	case source.Changed:
		return "changed since it was last examined"
	case source.Diverged:
		return "examined in parallel: one examination must name every head in previous"
	}
	return string(st)
}

// Refresh brings what the cache knows up to date for the CLI: it lists
// each kind in use, searches the canonical branch, resolves the references
// not yet resolved, observes again the sources found by reference, and
// reads each examined source whose revision is not known, so that a
// survey can tell whether it changed. It returns what it could not do;
// then the answer is incomplete.
func (w *Work) Refresh(ctx context.Context, a *source.Access, current []source.Reference) []string {
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	listed := map[string]bool{}
	for _, kind := range w.Kinds() {
		c, err := sourcecache.Refresh(ctx, a, w.Store, kind, w.Now)
		if err != nil {
			fail("%s could not be listed: %v", kind, err)
			continue
		}
		for id := range c.Sources {
			listed[id] = true
		}
	}
	if err := w.Scan(0); err != nil {
		fail("commit messages could not be searched: %v", err)
	}
	var r Report
	c := w.load(&r)
	if c.corpus == nil {
		return append(problems, r.Problems...)
	}
	refs := w.references(c.corpus, current)
	for _, l := range slices.Sorted(maps.Keys(refs)) {
		ref := refs[l]
		if _, ok := a.Adapters[ref.Kind]; !ok {
			continue
		}
		if _, ok := c.corpus.Resolved[l]; ok {
			continue
		}
		if ref.Scope != "" && !a.Allows(ref.Kind, ref.Scope) || w.refused(c.corpus, l) {
			continue
		}
		o, err := a.Resolve(ctx, ref.Kind, l, ref.Scope)
		if w.refuse(l, err, fail) {
			continue
		}
		if err != nil {
			fail("%s could not be resolved: %v", l, err)
			continue
		}
		if err := w.remember(o, l, listed[o.Source]); err != nil {
			fail("the cache could not be written: %v", err)
		}
		c.observe(o)
	}
	// A source found by reference and not listed is observed again by ID.
	for _, id := range slices.Sorted(maps.Keys(c.corpus.Referenced)) {
		if listed[id] {
			continue
		}
		if _, ok := a.Adapters[source.KindOf(id)]; !ok || w.refused(c.corpus, id) {
			continue
		}
		o, err := a.Resolve(ctx, source.KindOf(id), id, "")
		if w.refuse(id, err, fail) {
			continue
		}
		if err != nil {
			fail("%s could not be observed: %v", id, err)
			continue
		}
		if err := w.remember(o, "", false); err != nil {
			fail("the cache could not be written: %v", err)
		}
		c.observe(o)
	}
	// An examined source whose revision is not known is read, and so is
	// one read longer ago than Recheck, a few at a time.
	var unknown, stale []string
	for _, id := range slices.Sorted(maps.Keys(c.obs)) {
		switch {
		case len(w.Corpus.ExaminationHeads(id)) == 0:
		case c.obs[id].Revision == "":
			unknown = append(unknown, id)
		case w.Now.Sub(c.corpus.ReadAt[id]) >= Recheck:
			stale = append(stale, id)
		}
	}
	slices.SortStableFunc(stale, func(a, b string) int { return c.corpus.ReadAt[a].Compare(c.corpus.ReadAt[b]) })
	for _, id := range append(unknown, stale[:min(len(stale), recheckPerRun)]...) {
		o := c.obs[id]
		if _, ok := a.Adapters[source.KindOf(id)]; !ok || w.refused(c.corpus, id) {
			continue
		}
		s, err := a.Read(ctx, id, o.Scope)
		if w.refuse(id, err, fail) {
			continue
		}
		if err != nil {
			fail("%s could not be read: %v", id, err)
			continue
		}
		if err := w.Remember(s.Observation, ""); err != nil {
			fail("the cache could not be written: %v", err)
		}
	}
	return problems
}

// refused reports whether key, a locator or a source ID, was refused
// under the policy in force.
func (w *Work) refused(cc *sourcecache.Corpus, key string) bool {
	r, ok := cc.Refused[key]
	return ok && r.Policy == w.Policy.Digest()
}

// refuse keeps a refusal err reports for key, so that it is reported as
// not authorized and not asked for again until the policy changes. It
// reports whether err was one.
func (w *Work) refuse(key string, err error, fail func(string, ...any)) bool {
	var na *source.NotAuthorizedError
	if !errors.As(err, &na) {
		return false
	}
	if err := w.Store.UpdateCorpus(w.Identity, func(cc *sourcecache.Corpus) error {
		cc.Refused[key] = sourcecache.Refusal{Scope: na.Scope, Policy: w.Policy.Digest()}
		return nil
	}); err != nil {
		fail("the cache could not be written: %v", err)
	}
	return true
}

// Remember keeps what was read of a source, so that a survey knows its
// revision: in its kind's catalog when a listing holds it, and with the
// sources found by reference otherwise; and the locator it was read by,
// if any, resolved to it.
func (w *Work) Remember(o source.Observation, locator string) error {
	if err := w.Store.UpdateCorpus(w.Identity, func(cc *sourcecache.Corpus) error {
		cc.ReadAt[o.Source] = w.Now
		return nil
	}); err != nil {
		return err
	}
	cc, err := w.Store.Corpus(w.Identity)
	if err != nil {
		return err
	}
	if k, ok := cc.Catalogs[source.KindOf(o.Source)]; ok {
		listed := false
		if err := w.Store.UpdateCatalog(k, func(c *sourcecache.Catalog) error {
			if _, listed = c.Sources[o.Source]; listed {
				c.Observe(w.found(c.Sources[o.Source], o))
			}
			return nil
		}); err != nil {
			return err
		}
		if listed {
			return w.remember(o, locator, true)
		}
	}
	return w.remember(o, locator, false)
}

// remember keeps an observation of a source found by reference, and the
// locator resolved to it, if any. A source a listing holds keeps only
// the resolution.
func (w *Work) remember(o source.Observation, locator string, listed bool) error {
	if listed && locator == "" {
		return nil
	}
	return w.Store.UpdateCorpus(w.Identity, func(cc *sourcecache.Corpus) error {
		if locator != "" && locator != o.Source {
			cc.Resolved[locator] = o.Source
		}
		if listed {
			return nil
		}
		cat := sourcecache.Catalog{Sources: map[string]source.Observation{}}
		if old, ok := cc.Referenced[o.Source]; ok {
			cat.Sources[o.Source] = old
			o = w.found(old, o)
		}
		cat.Observe(o)
		cc.Referenced[o.Source] = cat.Sources[o.Source]
		return nil
	})
}

// found dates a read o that found other content than the revision known
// before, old, without a later change: something was deleted, and the time
// it was found stands in for when.
func (w *Work) found(old, o source.Observation) source.Observation {
	if o.Revision != "" && old.Revision != "" && o.Revision != old.Revision && !o.ChangedAt.After(old.ChangedAt) {
		o.ChangedAt = w.Now
	}
	return o
}
