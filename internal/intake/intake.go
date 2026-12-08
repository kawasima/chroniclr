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
	"io"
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
		data, err := readUntracked(filepath.Join(top, filepath.FromSlash(f)))
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			skipped = append(skipped, f)
		case data == nil || bytes.IndexByte(data, 0) >= 0:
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

// readUntracked reads a file Git does not track, if it is a regular file
// within untrackedLimit: a symbolic link, which may lead out of the
// working tree, and anything larger are not read, and nil is returned. No
// more than the limit is read even when the file grows meanwhile.
func readUntracked(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > untrackedLimit {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fo, err := f.Stat(); err != nil || !os.SameFile(fi, fo) {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, untrackedLimit+1))
	if err != nil || len(data) > untrackedLimit {
		return nil, err
	}
	return data, nil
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
		span, whole := tip, true
		if sc.Tip != "" {
			// A canonical branch rewritten since is searched again whole.
			if _, err := w.Git("merge-base", "--is-ancestor", sc.Tip, tip); err == nil {
				span, whole = sc.Tip+".."+tip, false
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
		// What a search of the whole branch did not find is no longer on
		// it: a rewritten branch drops what only its old commits named.
		if whole {
			sc.Found = map[string]source.Reference{}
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
	// undescribed says, for a kind whose latest attempt to describe it
	// failed, why: nothing observed of it before is known to hold now.
	undescribed map[string]string
	problems    []string
}

func (v *view) fail(format string, args ...any) {
	v.problems = append(v.problems, fmt.Sprintf(format, args...))
}

// noGrant is the problem of a kind named in config.yaml from which the
// user's imports.yaml permits nothing.
func noGrant(kind string) string {
	return fmt.Sprintf("%s is named in config.yaml, but imports.yaml grants this corpus nothing of %s: its adapter is not run and its references are not searched", kind, kind)
}

// load reads what the cache holds of the corpus's kinds, each as the
// account its latest description names: the account sources pending last
// observed as. A catalog listed as another account is not this account's.
func (w *Work) load() *view {
	v := &view{descriptions: map[string]source.Description{}, accounts: map[string]string{}, obs: map[string]*sourcecache.Observations{}, listed: map[string]bool{}, undescribed: map[string]string{}}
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
		if f, ok := cc.Undescribed[kind]; ok {
			v.undescribed[kind] = fmt.Sprintf("%s could not be described on %s, so nothing observed of it before is known to hold: %s", kind, f.At.UTC().Format(time.DateOnly), f.Reason)
			v.fail("%s", v.undescribed[kind])
		}
		d, ok := cc.Descriptions[kind]
		if !ok {
			v.fail("%s has never been listed", kind)
			continue
		}
		v.descriptions[kind], v.accounts[kind] = d, d.Account
		o, err := w.Store.Observations(sourcecache.Account{Kind: kind, Name: d.Account})
		if err != nil {
			v.fail("what was observed of %s cannot be read (%v)", kind, err)
			continue
		}
		v.obs[kind] = o
		k, ok := cc.Catalogs[kind]
		switch {
		case !ok:
			v.fail("%s has never been listed", kind)
			continue
		case k.Account != d.Account:
			v.fail("%s has never been listed as %s", kind, d.Account)
			continue
		}
		if k.Scopes != sourcecache.ScopesDigest(scopes) {
			v.fail("imports.yaml changed since %s was last listed", kind)
		}
		cat, err := w.Store.Catalog(k)
		if err != nil {
			v.fail("the catalog of %s cannot be read (%v)", kind, err)
			continue
		}
		switch {
		case cat.Failure != "":
			v.fail("the last listing of %s failed: %s", kind, cat.Failure)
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
				refs[l] = source.Reference{Kind: source.KindOf(l), Locator: l, Scope: source.ScopeOf(l, w.Identity, v.descriptions)}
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
		// What a reference was found to name is followed only where the
		// reference may be: a scope known before resolving is checked
		// before anything learned by resolving.
		if res, ok := v.resolved(l); ok && res.Answered() && res.Source != "" && w.refused(v, r.Kind, r.Scope) == "" {
			sources[res.Source] = sources[res.Source] || cur[l]
			continue
		}
		unresolved = append(unresolved, r)
	}
	return sources, unresolved
}

// refused says why the corpus may not import from scope of kind, or ""
// when it may: from a kind it is granted nothing of, never; from an
// unknown scope, until the scope is known.
func (w *Work) refused(v *view, kind, scope string) string {
	switch {
	case len(w.Policy.Scopes(w.Identity, kind)) == 0:
		return "imports.yaml grants this corpus nothing of " + kind
	case scope != "" && !w.Policy.Allows(w.Identity, kind, scope, v.descriptions[kind].FoldScopes):
		return notPermitted + scope
	}
	return ""
}

// fact is what is derived of one source from what was observed of it.
type fact struct {
	scope    string
	observed bool
	// revision is the current revision, "" when not known.
	revision string
	// why says why the revision is not known; failed is set when it is
	// because an attempt failed.
	why    string
	failed bool
	// changedAt is when its content last changed, or the hint of a source
	// never read, which stands in for it until it is read; createdAt when
	// it was created.
	changedAt, createdAt time.Time
	read                 *sourcecache.Read
}

// derive derives, in one place, what is known of a source now. Its scope
// is that of the later of its observation and its read. Its revision is
// the read's, unless the source was not observed by a later attempt (a
// failed observation after both), its content was not read by a later
// one (a failed read after the read: an observation since says nothing of
// the content), or an observation after the read gives another hint. The
// hint is compared for equality only: it changes whenever the source
// does, and may go back, as when the latest comment is deleted.
func derive(r *sourcecache.Records) fact {
	var f fact
	if r == nil {
		return f
	}
	after := func(x *sourcecache.Failure, seq int64) bool { return x != nil && x.Seq > seq }
	var seq int64
	if r.Meta != nil {
		f.scope, seq, f.changedAt, f.createdAt = r.Meta.Scope, r.Meta.Seq, r.Meta.UpdatedAt, r.Meta.CreatedAt
	}
	rd := r.Read
	if rd != nil && rd.Seq > seq {
		f.scope, seq = rd.Scope, rd.Seq
	}
	f.observed = r.Meta != nil || rd != nil
	switch {
	case after(r.MetaFailure, seq):
		f.why, f.failed = r.MetaFailure.Reason, true
	case rd == nil && r.ReadFailure != nil:
		f.why, f.failed = r.ReadFailure.Reason, true
	case rd == nil:
		f.why = "not read"
	case after(r.ReadFailure, rd.Seq):
		f.why, f.failed = r.ReadFailure.Reason, true
	case r.Meta != nil && r.Meta.Seq > rd.Seq && !r.Meta.UpdatedAt.Equal(rd.UpdatedAt):
		f.why = "changed or touched since it was last read"
	default:
		f.revision, f.changedAt = rd.Revision, rd.ContentChangedAt
	}
	if rd != nil {
		f.read = rd
		f.createdAt = cmp.Or(f.createdAt, rd.CreatedAt)
	}
	return f
}

// fact derives what is known of a source now, from its records and from
// whether its kind could be described: when it could not, no revision
// observed before is known to hold.
func (v *view) fact(id string) fact {
	f := derive(v.records(id))
	if why := v.undescribed[source.KindOf(id)]; why != "" && f.revision != "" {
		f.revision, f.why, f.failed = "", why, true
	}
	return f
}

// Survey reports, from the cache and the corpus alone, every source the
// corpus tracks that needs examining or cannot be told, and every
// reference not resolved or not permitted. current holds the references
// of current work, and urgent sources the agent asked for by name: both
// are due at once. It keeps when each need it finds began, and forgets
// those of sources examined since (see sourcecache.Periods).
func (w *Work) Survey(current []source.Reference, urgent ...string) Report {
	v := w.load()
	r := Report{Accounts: v.accounts}
	sources, unresolved := w.tracked(v, current, urgent)
	cur := map[string]bool{}
	for _, ref := range current {
		cur[ref.Locator] = true
	}
	for _, ref := range unresolved {
		e := Entry{Kind: ref.Kind, Locator: ref.Locator, Scope: ref.Scope, Current: cur[ref.Locator]}
		res, _ := v.resolved(ref.Locator)
		switch why := w.refused(v, ref.Kind, ref.Scope); {
		case why != "":
			e.Status, e.Reason = NotAuthorized, why
		case !res.Answered() && res.Failure != nil:
			e.Status, e.Reason = Unresolved, "could not be resolved: "+res.Failure.Reason
		case res.Missing:
			e.Status, e.Reason = Unresolved, "names nothing the adapter can see"
		default:
			e.Status, e.Reason = Unresolved, "not yet resolved to a source"
		}
		r.Entries = append(r.Entries, e)
	}
	periods, err := w.Store.Periods(w.Identity)
	if err != nil {
		r.Problems = append(r.Problems, fmt.Sprintf("when sources started needing examination cannot be read (%v)", err))
		periods = &sourcecache.Periods{Since: map[string]map[string]time.Time{}}
	}
	type change struct {
		id, heads string
		begin     bool
	}
	var changes []change
	for id, urgent := range sources {
		kind := source.KindOf(id)
		f := v.fact(id)
		heads := Heads(w.Corpus, id)
		e := Entry{Kind: kind, Source: id, Scope: f.scope, Revision: f.revision, Current: urgent}
		if rec := v.records(id); rec != nil && rec.Meta != nil {
			e.Locator = rec.Meta.Locator
		}
		for _, h := range heads {
			e.Heads = append(e.Heads, h.ID)
		}
		if why := w.refused(v, kind, f.scope); why != "" {
			e.Status, e.Reason = NotAuthorized, why
			r.Entries = append(r.Entries, e)
			continue
		}
		key := sourcecache.HeadsKey(e.Heads)
		since, begun := periods.Since[id][key]
		e.Need = source.Need(f.revision, heads)
		switch e.Need {
		case source.Examined:
			if begun {
				changes = append(changes, change{id, key, false})
			}
			continue
		case source.Unknown:
			e.Status, e.Reason = Unknown, cmp.Or(f.why, "examined, but not observed since")
			r.Entries = append(r.Entries, e)
			continue
		case source.Unexamined, source.Changed:
			if !begun {
				since = w.Now
				changes = append(changes, change{id, key, true})
			}
		}
		due, at := source.Due(e.Need, f.changedAt, since, w.schedule(kind), urgent, w.Now)
		if due {
			e.Status, e.Reason = Due, reason(e.Need)
		} else {
			e.Status, e.DueAt, e.Reason = Deferred, at, reason(e.Need)+", still under discussion"
		}
		r.Entries = append(r.Entries, e)
	}
	if len(changes) > 0 {
		// What this survey loaded may be older than what another command
		// kept since; a period is begun or ended only if what is kept now,
		// read under the lock of the periods, still says so.
		if err := w.Store.UpdatePeriods(w.Identity, func(p *sourcecache.Periods) error {
			now := w.load()
			for _, c := range changes {
				f := now.fact(c.id)
				if w.refused(now, source.KindOf(c.id), f.scope) != "" {
					continue
				}
				switch need := source.Need(f.revision, Heads(w.Corpus, c.id)); {
				case c.begin && (need == source.Unexamined || need == source.Changed):
					p.Begin(c.id, c.heads, w.Now)
				case !c.begin && need == source.Examined:
					p.End(c.id, c.heads)
				}
			}
			return nil
		}); err != nil {
			r.Problems = append(r.Problems, fmt.Sprintf("when sources started needing examination could not be kept, so their longest deferral counts from now (%v)", err))
		}
	}
	slices.SortFunc(r.Entries, func(a, b Entry) int {
		return cmp.Or(cmp.Compare(rank[a.Status], rank[b.Status]), compareBool(b.Current, a.Current),
			a.DueAt.Compare(b.DueAt), cmp.Compare(a.Name(), b.Name()), cmp.Compare(a.Source, b.Source))
	})
	r.Problems = append(v.problems, r.Problems...)
	return r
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
		d, err := w.describe(ctx, a, kind)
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
	// What this run observed, by source: a source observed moments ago
	// needs no second question about its scope before it is read. A source
	// this run failed to observe is not read.
	observed := map[string]source.Observation{}
	failed := map[string]bool{}
	for _, kind := range slices.Sorted(maps.Keys(described)) {
		_, listed, err := sourcecache.Refresh(ctx, a, w.Store, kind, described[kind], w.Now)
		if err != nil {
			fail("%s could not be listed: %v", kind, err)
			continue
		}
		maps.Copy(observed, listed)
	}
	if err := w.Scan(0, descriptions); err != nil {
		fail("commit messages could not be searched: %v", err)
	}
	ask := func(kind string, refs []string, locators bool, what string) {
		got, err := w.resolve(ctx, a, kind, described[kind].Account, refs, locators)
		maps.Copy(observed, got)
		if err != nil {
			fail("%s %s: %v", what, kind, err)
		}
		for _, ref := range refs {
			if _, ok := got[ref]; !ok {
				failed[ref] = true
			}
		}
	}
	v := w.load()
	_, unresolved := w.tracked(v, current, urgent)
	byKind := map[string][]string{}
	for _, r := range unresolved {
		if _, ok := described[r.Kind]; ok && w.refused(v, r.Kind, r.Scope) == "" {
			byKind[r.Kind] = append(byKind[r.Kind], r.Locator)
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(byKind)) {
		ask(kind, byKind[kind], true, "references could not be resolved:")
	}
	// What the listing did not return is asked about by ID: the sources
	// found otherwise, and every examined one, whose move or loss no
	// incremental listing shows.
	v = w.load()
	sources, _ := w.tracked(v, current, urgent)
	again := map[string][]string{}
	for _, id := range slices.Sorted(maps.Keys(sources)) {
		kind := source.KindOf(id)
		if _, ok := described[kind]; !ok {
			continue
		}
		if _, ok := observed[id]; ok {
			continue
		}
		if f := v.fact(id); w.refused(v, kind, f.scope) != "" {
			continue
		}
		if len(w.Corpus.ExaminationHeads(id)) > 0 || !v.listed[id] {
			again[kind] = append(again[kind], id)
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(again)) {
		ask(kind, again[kind], false, "could not observe")
	}
	// An examined source whose revision is not known now is read, and so
	// are a few read longer ago than Recheck.
	v = w.load()
	var unknown, stale []string
	readAt := map[string]time.Time{}
	for _, id := range slices.Sorted(maps.Keys(sources)) {
		kind := source.KindOf(id)
		f := v.fact(id)
		switch {
		case described[kind].Protocol == 0, len(w.Corpus.ExaminationHeads(id)) == 0, failed[id]:
		case w.refused(v, kind, f.scope) != "":
		case f.revision == "":
			unknown = append(unknown, id)
		case w.Now.Sub(f.read.At) >= Recheck:
			stale, readAt[id] = append(stale, id), f.read.At
		}
	}
	slices.SortStableFunc(stale, func(x, y string) int { return readAt[x].Compare(readAt[y]) })
	for _, id := range append(unknown, stale[:min(len(stale), recheckPerRun)]...) {
		var known source.Known
		if o, ok := observed[id]; ok {
			known.Observed = &o
		}
		if _, err := w.Read(ctx, a, id, known); err != nil && !errors.Is(err, source.ErrNotAuthorized) {
			fail("%s could not be read: %v", id, err)
		}
	}
	return current, problems
}

// describe returns the description of kind a gives, and keeps what came
// of asking the adapter for it before it is used: the description, or why
// there is none. Only an answer the adapter gave now is kept, never one a
// had from before, and answers are kept in the order they were asked
// for, so the latest description the cache holds is the one asked for
// last. Everything a command observes is kept as the account its
// description names, and the survey and reads of the cache use the
// account the kept description names; a description that cannot be kept
// is not used, and a asks again the next time.
func (w *Work) describe(ctx context.Context, a *source.Access, kind string) (source.Description, error) {
	if d, ok := a.Described(kind); ok || len(a.Scopes(kind)) == 0 {
		if ok {
			return d, nil
		}
		return a.Describe(ctx, kind)
	}
	seq, err := w.Store.BeginDescription(w.Identity)
	if err != nil {
		return source.Description{}, fmt.Errorf("what it is described as could not be kept: %w", err)
	}
	d, err := a.Describe(ctx, kind)
	uerr := w.Store.UpdateCorpus(w.Identity, func(c *sourcecache.Corpus) error {
		if err != nil {
			c.FailDescribe(kind, sourcecache.Failure{Reason: err.Error(), Seq: seq, At: w.Now})
		} else {
			c.Describe(kind, d, seq)
		}
		return nil
	})
	switch {
	case err != nil:
		return d, err
	case uerr != nil:
		a.Forget(kind)
		return source.Description{}, fmt.Errorf("what it was described as could not be kept: %w", uerr)
	}
	return d, nil
}

// resolve asks the adapter of kind, observing as account, about refs,
// keeps what it answers, and returns the observations it answered, by the
// source each names. Every ref asked is answered or failed: a source ID
// that names nothing, or is not answered because the request failed, is a
// failed observation of it; a locator not answered is a failed resolution.
func (w *Work) resolve(ctx context.Context, a *source.Access, kind, account string, refs []string, locators bool) (map[string]source.Observation, error) {
	acct := sourcecache.Account{Kind: kind, Name: account}
	seq, err := w.Store.Begin(acct)
	if err != nil {
		return nil, err
	}
	rs, rerr := a.Resolve(ctx, kind, refs)
	got := map[string]source.Observation{}
	answered := map[string]bool{}
	err = w.Store.UpdateObservations(acct, func(o *sourcecache.Observations) error {
		for _, r := range rs {
			answered[r.Ref] = true
			if r.Observation != nil {
				o.Observe(sourcecache.Meta{Observation: *r.Observation, Seq: seq, At: w.Now})
				got[r.Observation.Source] = *r.Observation
			}
			switch {
			case locators && r.Observation != nil:
				o.Resolve(r.Ref, sourcecache.Resolved{Source: r.Observation.Source, Seq: seq, At: w.Now})
			case locators && r.Missing:
				o.Resolve(r.Ref, sourcecache.Resolved{Missing: true, Seq: seq, At: w.Now})
			case r.Missing:
				o.FailMeta(r.Ref, sourcecache.Failure{Reason: "the adapter can no longer see it: deleted, or not visible to " + cmp.Or(account, "this account"), Seq: seq, At: w.Now})
			}
		}
		if rerr == nil {
			return nil
		}
		f := sourcecache.Failure{Reason: rerr.Error(), Seq: seq, At: w.Now}
		for _, ref := range refs {
			switch {
			case answered[ref]:
			case locators:
				o.FailResolve(ref, f)
			default:
				o.FailMeta(ref, f)
			}
		}
		return nil
	})
	return got, cmp.Or(rerr, err)
}

// Read reads a source through a, as the account a describes the kind as,
// and keeps what came of it: the read, the observation a refusal carries,
// or the failure, of the source if it was observed and of ref if not. A
// locator, when the source was asked for by one, is kept as resolved to
// it. A scope known before resolving is checked first: the one known
// gives, or else the one the reference was found with.
func (w *Work) Read(ctx context.Context, a *source.Access, ref string, known source.Known) (source.Snapshot, error) {
	kind := source.KindOf(ref)
	d, err := w.describe(ctx, a, kind)
	if err != nil {
		return source.Snapshot{}, err
	}
	if known.Scope == "" && known.Observed == nil {
		known.Scope = w.scopeOf(ref, d)
	}
	acct := sourcecache.Account{Kind: kind, Name: d.Account}
	seq, err := w.Store.Begin(acct)
	if err != nil {
		return source.Snapshot{}, err
	}
	s, rerr := a.Read(ctx, ref, known)
	// A read that resolved ref itself keeps what ref named, even when it
	// is the source's own ID, so that a reference to it is followed.
	resolved := known.Observed == nil
	err = w.Store.UpdateObservations(acct, func(o *sourcecache.Observations) error {
		var na *source.NotAuthorizedError
		var re *source.ReadError
		switch {
		case rerr == nil:
			o.PutRead(sourcecache.Read{Observation: s.Observation, Revision: s.Revision, Seq: seq, At: w.Now}, source.LastChange(s.Items))
			if resolved {
				o.Resolve(ref, sourcecache.Resolved{Source: s.Source, Seq: seq, At: w.Now})
			}
		case errors.As(rerr, &na):
			if na.Fresh && na.Observation.Source != "" {
				o.Observe(sourcecache.Meta{Observation: na.Observation, Seq: seq, At: w.Now})
			}
		case errors.As(rerr, &re) && re.Observation != nil:
			if re.Fresh {
				o.Observe(sourcecache.Meta{Observation: *re.Observation, Seq: seq, At: w.Now})
			}
			o.FailRead(re.Observation.Source, sourcecache.Failure{Reason: rerr.Error(), Seq: seq, At: w.Now})
			if resolved {
				o.Resolve(ref, sourcecache.Resolved{Source: re.Observation.Source, Seq: seq, At: w.Now})
			}
		case errors.As(rerr, &re):
			f := sourcecache.Failure{Reason: rerr.Error(), Seq: seq, At: w.Now}
			if res, ok := o.Resolved[ref]; ok {
				o.FailResolve(ref, f)
				if res.Source != "" {
					o.FailMeta(res.Source, f)
				}
			} else {
				o.FailMeta(ref, f)
			}
		}
		return nil
	})
	if rerr != nil {
		return s, rerr
	}
	return s, err
}

// scopeOf returns the scope of ref known before resolving it, as kind's
// description d gives it: the one its patterns write when they read ref,
// or else the one a scan of the canonical branch found it with.
func (w *Work) scopeOf(ref string, d source.Description) string {
	ds := map[string]source.Description{source.KindOf(ref): d}
	if s := source.ScopeOf(ref, w.Identity, ds); s != "" {
		return s
	}
	if r, ok := w.found(ds)[ref]; ok {
		return r.Scope
	}
	return ""
}

// Kept returns the snapshot of a source at a revision, if one was kept
// and both the scope it was read in and the scope the source was last
// observed in may be imported.
func (w *Work) Kept(a *source.Access, id, revision string) (source.Snapshot, bool, error) {
	v := w.load()
	return a.Kept(id, revision, v.fact(id).scope)
}
