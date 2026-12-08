// Package intake finds the sources outside the corpus that need examining:
// it brings the cache up to date for the CLI, and surveys, from the cache
// and the corpus alone, what the CLI and the hooks report. Hooks never run
// adapters, so a survey never does; both derive every status by the same
// functions from the facts the cache keeps. Like the record layer, it
// suggests no command.
package intake

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/digest"
	"github.com/kawasima/chroniclr/internal/gitcmd"
	"github.com/kawasima/chroniclr/internal/source"
	"github.com/kawasima/chroniclr/internal/source/github"
	"github.com/kawasima/chroniclr/internal/sourcecache"
	"github.com/kawasima/chroniclr/internal/worktree"
)

// Stale is how old the last complete listing of a kind may be before a
// survey says so.
const Stale = 24 * time.Hour

// Recheck is how long the revision read of an examined source is trusted
// while nothing observed of it moves: a removal may change its content
// without moving the hint. At most recheckPerRun such sources are read
// again in one refresh, those read longest ago first.
const Recheck = 7 * 24 * time.Hour

const recheckPerRun = 20

// untrackedLimit bounds how much of an untracked file is searched.
const untrackedLimit = 1 << 20

// Canonical is the canonical branch as the local repository knows it.
const Canonical = "refs/remotes/origin/HEAD"

// Work is what intake needs of one corpus.
type Work struct {
	Corpus *corpus.Corpus
	// Identity is the corpus's origin, such as github.com/owner/repo; ""
	// when it cannot be established, and then nothing is permitted.
	Identity string
	Config   corpus.Config
	Policy   source.Policy
	Store    *sourcecache.Store
	// Git runs git at the corpus's directory and returns its output
	// without the final line break.
	Git func(args ...string) (string, error)
	// Dirty returns the top of the working tree, the files that hold
	// something else than HEAD, untracked ones included, relative to it,
	// and the places that could not be read.
	Dirty func() (top string, files []string, unknown []string, err error)
	Now   time.Time
	// repo is the repository's common directory, once asked (commonDir).
	repo string
}

// commonDir returns the repository's common directory, which every working
// tree of it shares, asking Git once.
func (w *Work) commonDir() (string, error) {
	if w.repo == "" {
		repo, err := w.Git("rev-parse", "--path-format=absolute", "--git-common-dir")
		if err != nil {
			return "", err
		}
		w.repo = repo
	}
	return w.repo, nil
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
	return &Work{Corpus: c, Identity: identity, Config: cfg, Policy: policy, Store: store, Git: git(c.Root), Dirty: dirty(c.Root), Now: now}, nil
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

// dirty observes the working tree as the hooks do, with worktree.
func dirty(dir string) func() (string, []string, []string, error) {
	return func() (string, []string, []string, error) {
		s, err := worktree.Take(dir, nil)
		var inc *worktree.Incomplete
		if err != nil && !errors.As(err, &inc) {
			return "", nil, nil, err
		}
		if s == nil {
			return "", nil, slices.Sorted(maps.Keys(inc.Unknown)), nil
		}
		return Observed(s)()
	}
}

// Observed gives Dirty from a snapshot already taken, as a hook that has
// just observed the working tree has one.
func Observed(s *worktree.Snapshot) func() (string, []string, []string, error) {
	return func() (string, []string, []string, error) {
		return s.Top, slices.Sorted(maps.Keys(s.Dirty)), slices.Sorted(maps.Keys(s.Unknown)), nil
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
// PATH for any other. A kind with no adapter cannot be observed. How each
// kind's scopes compare is taken from its cached description until it is
// described again.
func (w *Work) Access() *source.Access {
	a := &source.Access{Corpus: w.Identity, Policy: w.Policy, Adapters: map[string]source.Adapter{}, Snapshots: w.Store, Fold: map[string]bool{}}
	for k, d := range w.descriptions() {
		a.Fold[k] = d.FoldScopes
	}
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

// descriptions returns the descriptions the cache holds of the corpus's
// kinds.
func (w *Work) descriptions() map[string]source.Description {
	if cc, err := w.Store.Corpus(w.Identity); err == nil {
		return cc.Descriptions
	}
	return map[string]source.Description{}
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

// CurrentWork returns the references in the current work: everything
// HEAD and the working tree hold that the canonical branch does not. The
// messages of the commits after the two parted are searched with every
// pattern; the text added since, the lines git diff adds and the whole of
// each untracked file, only with the patterns that find a reference
// written whole, since in code #333 is as often a colour as an issue. It
// fails, with what it found, when part of the working tree could not be
// read.
func (w *Work) CurrentWork(descriptions map[string]source.Description) ([]source.Reference, error) {
	base, err := w.Git("merge-base", Canonical, "HEAD")
	if err != nil {
		return nil, fmt.Errorf("the canonical branch (%s) cannot be read: %v", Canonical, err)
	}
	msgs, err := w.Git("log", "--format=%B", base+"..HEAD")
	if err != nil {
		return nil, err
	}
	diff, err := w.Git("-c", "core.quotePath=false", "diff", "-U0", "--no-color", "--no-ext-diff", base)
	if err != nil {
		return nil, err
	}
	var added strings.Builder
	for line := range strings.Lines(diff) {
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
			added.WriteString(line[1:])
		}
	}
	var incomplete error
	if w.Dirty != nil {
		incomplete = w.untracked(diffNames(diff), &added)
	}
	refs := source.Find(msgs, w.Identity, descriptions)
	for _, r := range source.Find(added.String(), w.Identity, whole(descriptions)) {
		if !slices.Contains(refs, r) {
			refs = append(refs, r)
		}
	}
	return refs, incomplete
}

// untracked adds to added the text of each dirty file git diff does not
// know, the files in known: an untracked one, whole.
func (w *Work) untracked(known map[string]bool, added *strings.Builder) error {
	top, files, unknown, err := w.Dirty()
	if err != nil {
		return fmt.Errorf("the working tree could not be observed: %v", err)
	}
	var skipped []string
	for _, f := range files {
		if known[f] || strings.HasSuffix(f, "/") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(top, filepath.FromSlash(f)))
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			skipped = append(skipped, f)
		case len(data) > untrackedLimit || bytes.IndexByte(data, 0) >= 0:
		default:
			added.Write(data)
			added.WriteString("\n")
		}
	}
	if places := append(unknown, skipped...); len(places) > 0 {
		return fmt.Errorf("part of the working tree could not be read: %s", strings.Join(places, ", "))
	}
	return nil
}

// diffNames returns the files a diff of git, run with core.quotePath
// false, shows on its new side: each "diff --git" header names the file,
// twice when it was not renamed, and a rename names it on its "rename to"
// line. A name git quotes, as one holding a line break, is unquoted as git
// writes it, with C escapes.
func diffNames(diff string) map[string]bool {
	names := map[string]bool{}
	var header string
	add := func() {
		if header == "" {
			return
		}
		if strings.HasPrefix(header, `"`) {
			if a, err := strconv.QuotedPrefix(header); err == nil {
				if b, err := strconv.Unquote(strings.TrimPrefix(header[len(a):], " ")); err == nil {
					names[strings.TrimPrefix(b, "b/")] = true
				}
			}
		} else if n := (len(header) - 5) / 2; n > 0 && len(header) == 2*n+5 {
			// a/<name> b/<name>, the same name twice.
			names[header[2:2+n]] = true
		}
		header = ""
	}
	for line := range strings.Lines(diff) {
		line = strings.TrimSuffix(line, "\n")
		switch {
		case strings.HasPrefix(line, "diff --git "):
			add()
			header = line[len("diff --git "):]
		case strings.HasPrefix(line, "rename to "):
			name := line[len("rename to "):]
			if u, err := strconv.Unquote(name); err == nil {
				name = u
			}
			names[name], header = true, ""
		case strings.HasPrefix(line, "@@"):
			add()
		}
	}
	add()
	return names
}

// whole keeps the patterns that find a reference written whole, leaving
// out those that read a short one, such as #12, against the corpus's own
// origin.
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

// patternsDigest identifies what finding references in a commit message
// depends on: the corpus's identity and every kind's patterns.
func (w *Work) patternsDigest(descriptions map[string]source.Description) string {
	fields := []string{w.Identity}
	for _, k := range slices.Sorted(maps.Keys(descriptions)) {
		for _, p := range descriptions[k].Patterns {
			fields = append(fields, k, p.Regexp, p.Locator, p.Scope)
		}
	}
	sum := digest.Fields(fields...)
	return fmt.Sprintf("%x", sum[:8])
}

// Scan searches the messages of the canonical branch's commits not yet
// searched for references with the patterns of descriptions, and keeps
// what it finds. What was found holds for the patterns it was found with:
// when they differ, the whole branch is searched again. A limit above zero
// is the most commits it searches; with more it searches none.
func (w *Work) Scan(limit int, descriptions map[string]source.Description) error {
	repo, err := w.commonDir()
	if err != nil {
		return fmt.Errorf("the repository cannot be read: %v", err)
	}
	patterns := w.patternsDigest(descriptions)
	return w.Store.UpdateScan(w.Identity, repo, func(sc *sourcecache.Scan) error {
		tip, err := w.Git("rev-parse", "--verify", "--quiet", Canonical)
		if err != nil {
			return fmt.Errorf("the canonical branch (%s) cannot be read: %v", Canonical, err)
		}
		if sc.Patterns != patterns {
			sc.Tip, sc.Found = "", map[string]source.Reference{}
		}
		if tip == sc.Tip {
			return nil
		}
		span := tip
		if sc.Tip != "" {
			// A canonical branch rewritten since is searched again whole.
			if _, err := w.Git("merge-base", "--is-ancestor", sc.Tip, tip); err == nil {
				span = sc.Tip + ".." + tip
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
		for _, r := range source.Find(msgs, w.Identity, descriptions) {
			sc.Found[r.Locator] = r
		}
		sc.Tip, sc.Patterns = tip, patterns
		return nil
	})
}

// found returns the references the last scan found, if it found them with
// the patterns of descriptions.
func (w *Work) found(descriptions map[string]source.Description) map[string]source.Reference {
	repo, err := w.commonDir()
	if err != nil {
		return nil
	}
	sc, err := w.Store.Scan(w.Identity, repo)
	if err != nil || sc.Patterns != w.patternsDigest(descriptions) {
		return nil
	}
	return sc.Found
}

// Status is what a survey says of a source or a reference.
type Status string

const (
	// Due: it needs examining now.
	Due Status = "pending"
	// Unresolved: a reference not resolved to a source.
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
	// Accounts holds, for each kind, the account it was last observed as.
	Accounts map[string]string `json:"accounts,omitempty"`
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

// view is what the cache holds for the corpus: for each kind in use and
// permitted, the account it was last listed as, what that account
// observed, and what its listings found.
type view struct {
	descriptions map[string]source.Description
	accounts     map[string]string
	obs          map[string]*sourcecache.Observations
	listed       map[string]bool
	problems     []string
}

func (v *view) fail(format string, args ...any) {
	v.problems = append(v.problems, fmt.Sprintf(format, args...))
}

// noGrant is the problem of a kind named in config.yaml from which the
// user's imports.yaml permits nothing.
func noGrant(kind string) string {
	return fmt.Sprintf("%s is named in config.yaml, but imports.yaml grants this corpus nothing of %s: its adapter is not run and its references are not searched", kind, kind)
}

func (w *Work) load() *view {
	v := &view{descriptions: map[string]source.Description{}, accounts: map[string]string{}, obs: map[string]*sourcecache.Observations{}, listed: map[string]bool{}}
	cc, err := w.Store.Corpus(w.Identity)
	if err != nil {
		v.fail("the cache of sources cannot be read (%v)", err)
		return v
	}
	for _, kind := range w.Kinds() {
		scopes := w.Policy.Scopes(w.Identity, kind)
		if len(scopes) == 0 {
			v.fail("%s", noGrant(kind))
			continue
		}
		k, ok := cc.Catalogs[kind]
		if !ok {
			v.fail("%s has never been listed", kind)
			continue
		}
		v.descriptions[kind], v.accounts[kind] = cc.Descriptions[kind], k.Account
		if k.Scopes != sourcecache.ScopesDigest(scopes) {
			v.fail("imports.yaml changed since %s was last listed", kind)
		}
		o, err := w.Store.Observations(sourcecache.Account{Kind: kind, Name: k.Account})
		if err != nil {
			v.fail("what was observed of %s cannot be read (%v)", kind, err)
			continue
		}
		v.obs[kind] = o
		cat, err := w.Store.Catalog(k)
		if err != nil {
			v.fail("the catalog of %s cannot be read (%v)", kind, err)
			continue
		}
		switch {
		case cat.LastSuccess.IsZero():
			v.fail("%s has never been listed completely", kind)
		case w.Now.Sub(cat.LastSuccess) > Stale:
			v.fail("%s was last listed completely on %s", kind, cat.LastSuccess.UTC().Format(time.DateOnly))
		}
		maps.Copy(v.listed, cat.Listed)
	}
	return v
}

// resolved returns what a locator was found to name, if it was asked.
func (v *view) resolved(locator string) (sourcecache.Resolved, bool) {
	if o := v.obs[source.KindOf(locator)]; o != nil {
		r, ok := o.Resolved[locator]
		return r, ok
	}
	return sourcecache.Resolved{}, false
}

// records returns what was observed of a source, if anything.
func (v *view) records(id string) *sourcecache.Records {
	if o := v.obs[source.KindOf(id)]; o != nil {
		return o.Sources[id]
	}
	return nil
}

// references returns every reference to consider: those found on the
// canonical branch, in examinations and in current work.
func (w *Work) references(v *view, current []source.Reference) map[string]source.Reference {
	refs := map[string]source.Reference{}
	maps.Copy(refs, w.found(v.descriptions))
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

// tracked returns the sources the corpus tracks, each with whether the
// current work or the agent asked for it (urgent), and the references not
// resolved to one: what the listings found, what references resolve to,
// the sources of examinations, and urgent. Refresh observes exactly these
// and Survey reports exactly these.
func (w *Work) tracked(v *view, current []source.Reference, urgent []string) (map[string]bool, []source.Reference) {
	sources := map[string]bool{}
	for id := range v.listed {
		sources[id] = false
	}
	for _, x := range w.Corpus.Examinations {
		sources[x.Source] = sources[x.Source] || false
	}
	for _, id := range urgent {
		sources[id] = true
	}
	cur := map[string]bool{}
	for _, r := range current {
		cur[r.Locator] = true
	}
	var unresolved []source.Reference
	refs := w.references(v, current)
	for _, l := range slices.Sorted(maps.Keys(refs)) {
		r := refs[l]
		if _, ok := w.Config.Sources[r.Kind]; !ok {
			continue
		}
		if res, ok := v.resolved(l); ok && !res.Missing {
			sources[res.Source] = sources[res.Source] || cur[l]
			continue
		}
		unresolved = append(unresolved, r)
	}
	return sources, unresolved
}

// fact is what is derived of one source from what was observed of it.
type fact struct {
	scope    string
	observed bool
	// revision is the current revision, "" when not known.
	revision string
	// why says why the revision is not known; failed is set when it is
	// because the latest attempt failed.
	why    string
	failed bool
	// changedAt is when its content last changed, or the hint of a source
	// never read; createdAt when it was created.
	changedAt, createdAt time.Time
	read                 *sourcecache.Read
}

// derive derives, in one place, what is known of a source now: its scope
// is that of the later of its observation and its read; its revision is
// the read's, unless an attempt failed after both, or an observation
// after the read moved the hint.
func derive(r *sourcecache.Records) fact {
	var f fact
	if r == nil || (r.Meta == nil && r.Read == nil) {
		if r != nil && r.Failure != nil {
			f.why, f.failed = r.Failure.Reason, true
		}
		return f
	}
	f.observed = true
	var seq int64
	if r.Meta != nil {
		f.scope, seq, f.changedAt, f.createdAt = r.Meta.Scope, r.Meta.Seq, r.Meta.UpdatedAt, r.Meta.CreatedAt
	}
	if rd := r.Read; rd != nil {
		f.read = rd
		if rd.Seq > seq {
			f.scope, seq = rd.Scope, rd.Seq
		}
		f.createdAt = cmp.Or(f.createdAt, rd.CreatedAt)
		switch {
		case r.Failure != nil && r.Failure.Seq > seq:
			f.why, f.failed = r.Failure.Reason, true
		case r.Meta != nil && r.Meta.Seq > rd.Seq && r.Meta.UpdatedAt.After(rd.UpdatedAt):
			f.why = "changed or touched since it was last read"
		default:
			f.revision, f.changedAt = rd.Revision, rd.ContentChangedAt
		}
		return f
	}
	if r.Failure != nil && r.Failure.Seq > seq {
		f.why, f.failed = r.Failure.Reason, true
	} else {
		f.why = "not read"
	}
	return f
}

// Survey reports, from the cache and the corpus alone, every source the
// corpus tracks that needs examining or cannot be told, and every
// reference not resolved or not permitted. current holds the references
// of current work, and urgent sources the agent asked for by name: both
// are due at once.
func (w *Work) Survey(current []source.Reference, urgent ...string) Report {
	v := w.load()
	r := Report{Accounts: v.accounts}
	sources, unresolved := w.tracked(v, current, urgent)
	cur := map[string]bool{}
	for _, ref := range current {
		cur[ref.Locator] = true
	}
	fold := func(kind string) bool { return v.descriptions[kind].FoldScopes }
	for _, ref := range unresolved {
		e := Entry{Kind: ref.Kind, Locator: ref.Locator, Scope: ref.Scope, Current: cur[ref.Locator]}
		res, asked := v.resolved(ref.Locator)
		switch {
		case len(w.Policy.Scopes(w.Identity, ref.Kind)) == 0:
			e.Status, e.Reason = NotAuthorized, "imports.yaml grants this corpus nothing of "+ref.Kind
		case ref.Scope != "" && !w.Policy.Allows(w.Identity, ref.Kind, ref.Scope, fold(ref.Kind)):
			e.Status, e.Reason = NotAuthorized, notPermitted+ref.Scope
		case asked && res.Missing:
			e.Status, e.Reason = Unresolved, "names nothing the adapter can see"
		default:
			e.Status, e.Reason = Unresolved, "not yet resolved to a source"
		}
		r.Entries = append(r.Entries, e)
	}
	for id, urgent := range sources {
		kind := source.KindOf(id)
		f := derive(v.records(id))
		heads := Heads(w.Corpus, id)
		e := Entry{Kind: kind, Source: id, Scope: f.scope, Revision: f.revision, Current: urgent}
		if rec := v.records(id); rec != nil && rec.Meta != nil {
			e.Locator = rec.Meta.Locator
		}
		for _, h := range heads {
			e.Heads = append(e.Heads, h.ID)
		}
		if f.scope != "" && !w.Policy.Allows(w.Identity, kind, f.scope, fold(kind)) {
			e.Status, e.Reason = NotAuthorized, notPermitted+f.scope
			r.Entries = append(r.Entries, e)
			continue
		}
		e.Need = source.Need(f.revision, heads)
		if e.Need == source.Examined {
			continue
		}
		if e.Need == source.Unknown {
			e.Status, e.Reason = Unknown, cmp.Or(f.why, "examined, but not observed since")
			r.Entries = append(r.Entries, e)
			continue
		}
		due, at := source.Due(e.Need, f.changedAt, w.since(id, e.Need, f, heads), w.schedule(kind), urgent, w.Now)
		if due {
			e.Status, e.Reason = Due, reason(e.Need)
		} else {
			e.Status, e.DueAt, e.Reason = Deferred, at, reason(e.Need)+", still under discussion"
		}
		r.Entries = append(r.Entries, e)
	}
	slices.SortFunc(r.Entries, func(a, b Entry) int {
		return cmp.Or(cmp.Compare(rank[a.Status], rank[b.Status]), compareBool(b.Current, a.Current),
			a.DueAt.Compare(b.DueAt), cmp.Compare(a.Name(), b.Name()), cmp.Compare(a.Source, b.Source))
	})
	r.Problems = v.problems
	return r
}

// since returns when a source started needing examination, derived from
// the source and the corpus, so that no working tree's examining it and
// no cache lost moves it: a source never examined since it was created; a
// changed one since the first change after its head was recorded that its
// current snapshot shows, or, when it shows none, as after a removal,
// since its content last changed.
func (w *Work) since(id string, st source.State, f fact, heads []source.Head) time.Time {
	switch {
	case st == source.Unexamined:
		return f.createdAt
	case st != source.Changed || len(heads) != 1 || f.read == nil:
		return f.changedAt
	}
	recorded, err := time.Parse(time.RFC3339, w.Corpus.Examinations[heads[0].ID].Recorded.At)
	if err != nil {
		return f.changedAt
	}
	s, ok, err := w.Store.Snapshot(id, f.read.Revision)
	if err != nil || !ok {
		return f.changedAt
	}
	var first time.Time
	for _, it := range s.Items {
		if it.ChangedAt.After(recorded) && (first.IsZero() || it.ChangedAt.Before(first)) {
			first = it.ChangedAt
		}
	}
	return cmp.Or(first, f.changedAt)
}

const notPermitted = "no grant in imports.yaml lets this corpus import from "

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

// Refresh brings what the cache knows up to date for the CLI and returns
// the references of the current work, found with the descriptions it
// fetched, and what it could not do; then the answer is incomplete. It
// describes and lists each kind the user permits anything of, searches
// the canonical branch, resolves the references not resolved, observes
// again the tracked sources the listing did not return, and reads each
// examined source whose revision is not known or was read longer ago than
// Recheck. A source whose last observed scope is not permitted is not
// asked about again until the policy permits it.
func (w *Work) Refresh(ctx context.Context, a *source.Access, urgent ...string) ([]source.Reference, []string) {
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	descriptions := w.descriptions()
	described := map[string]source.Description{}
	for _, kind := range w.Kinds() {
		if len(a.Scopes(kind)) == 0 {
			continue
		}
		d, err := a.Describe(ctx, kind)
		if err != nil {
			fail("%s could not be described: %v", kind, err)
			continue
		}
		descriptions[kind], described[kind] = d, d
	}
	current, err := w.CurrentWork(descriptions)
	if err != nil {
		fail("current work could not be read: %v", err)
	}
	listedNow := map[string]bool{}
	for _, kind := range slices.Sorted(maps.Keys(described)) {
		_, listed, err := sourcecache.Refresh(ctx, a, w.Store, kind, described[kind], w.Now)
		if err != nil {
			fail("%s could not be listed: %v", kind, err)
			continue
		}
		maps.Copy(listedNow, listed)
	}
	if err := w.Scan(0, descriptions); err != nil {
		fail("commit messages could not be searched: %v", err)
	}
	v := w.load()
	_, unresolved := w.tracked(v, current, urgent)
	byKind := map[string][]string{}
	for _, r := range unresolved {
		if r.Scope == "" || a.Allows(r.Kind, r.Scope) {
			byKind[r.Kind] = append(byKind[r.Kind], r.Locator)
		}
	}
	for kind, refs := range byKind {
		if err := w.resolve(ctx, a, kind, v.accounts[kind], refs, true); err != nil {
			fail("references to %s could not be resolved: %v", kind, err)
		}
	}
	// What the listing did not return is asked about by ID: the sources
	// found otherwise, and every examined one, whose move or loss no
	// incremental listing shows.
	v = w.load()
	sources, _ := w.tracked(v, current, urgent)
	again, asked := map[string][]string{}, map[string]bool{}
	for _, id := range slices.Sorted(maps.Keys(sources)) {
		kind := source.KindOf(id)
		if _, ok := described[kind]; !ok || listedNow[id] {
			continue
		}
		if f := derive(v.records(id)); f.scope != "" && !a.Allows(kind, f.scope) {
			continue
		}
		if len(w.Corpus.ExaminationHeads(id)) > 0 || !v.listed[id] {
			again[kind], asked[id] = append(again[kind], id), true
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(again)) {
		if err := w.resolve(ctx, a, kind, v.accounts[kind], again[kind], false); err != nil {
			fail("%s could not be observed: %v", kind, err)
		}
	}
	// An examined source whose revision is not known now is read, and so
	// are a few read longer ago than Recheck.
	v = w.load()
	var unknown, stale []string
	readAt := map[string]time.Time{}
	for _, id := range slices.Sorted(maps.Keys(sources)) {
		kind := source.KindOf(id)
		f := derive(v.records(id))
		switch {
		case described[kind].Protocol == 0, len(w.Corpus.ExaminationHeads(id)) == 0:
		case f.scope != "" && !a.Allows(kind, f.scope), f.failed:
		case f.revision == "":
			unknown = append(unknown, id)
		case w.Now.Sub(f.read.At) >= Recheck:
			stale, readAt[id] = append(stale, id), f.read.At
		}
	}
	slices.SortStableFunc(stale, func(x, y string) int { return readAt[x].Compare(readAt[y]) })
	for _, id := range append(unknown, stale[:min(len(stale), recheckPerRun)]...) {
		// A source this run listed or asked about was observed moments ago,
		// with a sequence number above any before: its scope needs no
		// second question before it is read.
		var observed *source.Observation
		if m := v.records(id); m != nil && m.Meta != nil && (listedNow[id] || asked[id]) {
			observed = &m.Meta.Observation
		}
		if _, err := w.Read(ctx, a, id, observed); err != nil && !errors.Is(err, source.ErrNotAuthorized) {
			fail("%s could not be read: %v", id, err)
		}
	}
	return current, problems
}

// resolve asks the adapter of kind, observing as account, about refs and
// keeps what it answers: observations, and for locators what they name; a
// source ID that names nothing is a failed attempt.
func (w *Work) resolve(ctx context.Context, a *source.Access, kind, account string, refs []string, locators bool) error {
	acct := sourcecache.Account{Kind: kind, Name: account}
	seq, err := w.Store.Begin(acct)
	if err != nil {
		return err
	}
	rs, err := a.Resolve(ctx, kind, refs)
	if uerr := w.Store.UpdateObservations(acct, func(o *sourcecache.Observations) error {
		for _, r := range rs {
			if r.Observation != nil {
				o.Observe(sourcecache.Meta{Observation: *r.Observation, Seq: seq, At: w.Now})
			}
			switch {
			case locators && r.Observation != nil && r.Observation.Source != r.Ref:
				o.Resolve(r.Ref, sourcecache.Resolved{Source: r.Observation.Source, Seq: seq, At: w.Now})
			case locators && r.Missing:
				o.Resolve(r.Ref, sourcecache.Resolved{Missing: true, Seq: seq, At: w.Now})
			case r.Missing:
				o.Fail(r.Ref, sourcecache.Failure{Reason: "the adapter can no longer see it: deleted, or not visible to " + cmp.Or(account, "this account"), Seq: seq, At: w.Now})
			}
		}
		return nil
	}); uerr != nil {
		return uerr
	}
	return err
}

// Read reads a source through a, as the account its kind was last
// listed as, and keeps what came of it: the read, the observation a
// refusal carries, or the failure. locator, when the source was asked for
// by one, is kept as resolved to it.
func (w *Work) Read(ctx context.Context, a *source.Access, ref string, observed *source.Observation) (source.Snapshot, error) {
	kind := source.KindOf(ref)
	account, err := w.account(ctx, a, kind)
	if err != nil {
		return source.Snapshot{}, err
	}
	acct := sourcecache.Account{Kind: kind, Name: account}
	seq, err := w.Store.Begin(acct)
	if err != nil {
		return source.Snapshot{}, err
	}
	s, rerr := a.Read(ctx, ref, observed)
	err = w.Store.UpdateObservations(acct, func(o *sourcecache.Observations) error {
		var na *source.NotAuthorizedError
		switch {
		case rerr == nil:
			o.PutRead(sourcecache.Read{Observation: s.Observation, Revision: s.Revision, Seq: seq, At: w.Now}, source.LastChange(s.Items))
			if ref != s.Source {
				o.Resolve(ref, sourcecache.Resolved{Source: s.Source, Seq: seq, At: w.Now})
			}
		case errors.As(rerr, &na) && na.Observation.Source != "":
			o.Observe(sourcecache.Meta{Observation: na.Observation, Seq: seq, At: w.Now})
		case errors.As(rerr, &na):
		default:
			o.Fail(ref, sourcecache.Failure{Reason: rerr.Error(), Seq: seq, At: w.Now})
		}
		return nil
	})
	if rerr != nil {
		return s, rerr
	}
	return s, err
}

// account returns the account kind was last listed as, describing the
// kind when it never was.
func (w *Work) account(ctx context.Context, a *source.Access, kind string) (string, error) {
	if cc, err := w.Store.Corpus(w.Identity); err == nil {
		if k, ok := cc.Catalogs[kind]; ok {
			return k.Account, nil
		}
	}
	d, err := a.Describe(ctx, kind)
	if err != nil {
		return "", err
	}
	return d.Account, nil
}

// Kept returns the snapshot of a source at a revision, if one was kept
// and both the scope it was read in and the scope the source was last
// observed in may be imported.
func (w *Work) Kept(a *source.Access, id, revision string) (source.Snapshot, bool, error) {
	v := w.load()
	return a.Kept(id, revision, derive(v.records(id)).scope)
}
