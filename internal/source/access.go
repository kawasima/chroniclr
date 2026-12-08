package source

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Reference is a locator found in local text, with the scope the pattern
// that found it gives.
type Reference struct {
	Kind    string `json:"kind"`
	Locator string `json:"locator"`
	Scope   string `json:"scope"`
}

// Access is the one way Chroniclr reaches sources for a corpus: every
// description, listing, resolution and read goes through it, built-in
// adapters and external ones alike. An adapter of a kind the user permits
// nothing of for the corpus is never run; a listing is asked only for the
// permitted scopes; every answer is checked against the contract here,
// once for every adapter; and nothing of a source's content is returned
// unless the scope the adapter reports now may be imported. What a
// listing or a resolution observes is returned whatever its scope: it is
// a fact about the source, which the caller judges under the policy.
type Access struct {
	// Corpus is the identity of the corpus, as Origin gives it; empty when
	// it could not be established.
	Corpus   string
	Policy   Policy
	Adapters map[string]Adapter
	// Snapshots, when set, keeps every snapshot read and serves kept ones.
	Snapshots Snapshots
	// Fold says, for each kind, whether its scopes compare without case,
	// as its adapter's description says.
	Fold map[string]bool
}

// Snapshots keeps snapshots that were read.
type Snapshots interface {
	Snapshot(source, revision string) (Snapshot, bool, error)
	PutSnapshot(Snapshot) error
}

// batch is how many references one call of Revision is asked about.
const batch = 100

// KindOf returns the kind of a source ID, the name before its first colon.
func KindOf(id string) string {
	k, _, _ := strings.Cut(id, ":")
	return k
}

// Scopes returns the scopes of kind the corpus may import from.
func (a *Access) Scopes(kind string) []string { return a.Policy.Scopes(a.Corpus, kind) }

// Allows reports whether sources of kind in scope may be imported.
func (a *Access) Allows(kind, scope string) bool {
	return a.Policy.Allows(a.Corpus, kind, scope, a.Fold[kind])
}

// adapter returns the adapter of kind, if the corpus may import anything
// of that kind.
func (a *Access) adapter(kind string) (Adapter, error) {
	if len(a.Scopes(kind)) == 0 {
		return nil, fmt.Errorf("%w: imports.yaml grants nothing of %s to %s, so its adapter is not run", ErrNotAuthorized, kind, cmp.Or(a.Corpus, "a corpus whose origin could not be established"))
	}
	ad := a.Adapters[kind]
	if ad == nil {
		return nil, fmt.Errorf("%w: no adapter for %s is in use", ErrUnavailable, kind)
	}
	return ad, nil
}

// Describe asks the adapter of kind to describe itself.
func (a *Access) Describe(ctx context.Context, kind string) (Description, error) {
	ad, err := a.adapter(kind)
	if err != nil {
		return Description{}, err
	}
	d, err := ad.Describe(ctx)
	if err != nil {
		return d, err
	}
	if err := d.check(); err != nil {
		return d, outside(kind, err)
	}
	if a.Fold == nil {
		a.Fold = map[string]bool{}
	}
	a.Fold[kind] = d.FoldScopes
	return d, nil
}

// List lists the sources of the permitted scopes of kind changed since
// cursor.
func (a *Access) List(ctx context.Context, kind, cursor string) (Listing, error) {
	ad, err := a.adapter(kind)
	if err != nil {
		return Listing{}, err
	}
	l, err := ad.List(ctx, a.Scopes(kind), cursor)
	if err != nil {
		return Listing{}, err
	}
	for _, o := range l.Observations {
		if err := o.check(kind); err != nil {
			return Listing{}, outside(kind, err)
		}
	}
	return l, nil
}

// Resolve observes the sources refs name now, a batch at a time. Every ref
// is answered, by an observation or as missing. It reads no content, so it
// returns observations whatever their scope; refs whose scope is known
// and refused are the caller's to leave out.
func (a *Access) Resolve(ctx context.Context, kind string, refs []string) ([]Resolution, error) {
	ad, err := a.adapter(kind)
	if err != nil {
		return nil, err
	}
	var out []Resolution
	for chunk := range slices.Chunk(refs, batch) {
		rs, err := ad.Revision(ctx, chunk)
		if err != nil {
			return out, err
		}
		answered := map[string]bool{}
		for _, r := range rs {
			switch {
			case !slices.Contains(chunk, r.Ref) || answered[r.Ref]:
				return out, outside(kind, fmt.Errorf("it answered %q, which was not asked or was answered twice", r.Ref))
			case r.Missing != (r.Observation == nil):
				return out, outside(kind, fmt.Errorf("%q is answered neither as an observation nor as missing", r.Ref))
			case r.Observation != nil:
				if err := r.Observation.check(kind); err != nil {
					return out, outside(kind, err)
				}
			}
			answered[r.Ref] = true
		}
		if len(answered) != len(chunk) {
			return out, outside(kind, errors.New("it left references unanswered"))
		}
		out = append(out, rs...)
	}
	return out, nil
}

// ErrMissing is returned for a reference that names nothing the account
// can see: deleted, or not visible to it.
var ErrMissing = errors.New("it names nothing the adapter can see")

// Read reads a source whole: it checks the scope the source is in now
// before asking for its content, reads, checks the snapshot's scope again,
// and computes the revision from the items. observed, when the caller has
// one, is the observation of ref this adapter gave in the same run, whose
// scope is checked in place of resolving ref again; nil resolves it. A
// refusal is a NotAuthorizedError carrying what was observed.
func (a *Access) Read(ctx context.Context, ref string, observed *Observation) (Snapshot, error) {
	kind := KindOf(ref)
	var o Observation
	if observed != nil {
		o = *observed
	} else {
		rs, err := a.Resolve(ctx, kind, []string{ref})
		if err != nil {
			return Snapshot{}, err
		}
		if rs[0].Missing {
			return Snapshot{}, fmt.Errorf("%w: %s", ErrMissing, ref)
		}
		o = *rs[0].Observation
	}
	if !a.Allows(kind, o.Scope) {
		return Snapshot{}, a.refusal(o, ref)
	}
	s, err := a.Adapters[kind].Read(ctx, o.Source)
	if err != nil {
		return Snapshot{}, err
	}
	if err := s.check(kind); err != nil {
		return Snapshot{}, outside(kind, err)
	}
	if s.Source != o.Source {
		return Snapshot{}, outside(kind, fmt.Errorf("it read %s when asked for %s", s.Source, o.Source))
	}
	if !a.Allows(kind, s.Scope) {
		return Snapshot{}, a.refusal(s.Observation, ref)
	}
	s.Revision = Revise(s.Items)
	if a.Snapshots != nil {
		if err := a.Snapshots.PutSnapshot(s); err != nil {
			return s, fmt.Errorf("could not keep the snapshot of %s: %w", s.Source, err)
		}
	}
	return s, nil
}

// Kept returns the snapshot of a source at a revision, if one was kept and
// both the scope it was read in and latest, the scope the source was last
// observed in, if known, may be imported.
func (a *Access) Kept(id, revision, latest string) (Snapshot, bool, error) {
	if a.Snapshots == nil {
		return Snapshot{}, false, nil
	}
	s, ok, err := a.Snapshots.Snapshot(id, revision)
	if err != nil || !ok {
		return Snapshot{}, false, err
	}
	for _, scope := range []string{s.Scope, latest} {
		if scope != "" && !a.Allows(KindOf(id), scope) {
			return Snapshot{}, false, a.refusal(Observation{Source: id, Scope: scope}, id)
		}
	}
	return s, true, nil
}

func (a *Access) refusal(o Observation, what string) error {
	into := cmp.Or(a.Corpus, "a corpus whose origin could not be established")
	return &NotAuthorizedError{Observation: o, msg: fmt.Sprintf("%s: %s is in %s, which is not permitted to be imported into %s", ErrNotAuthorized, what, o.Scope, into)}
}

// NotAuthorizedError says what was observed of a source that may not be
// imported. It is ErrNotAuthorized.
type NotAuthorizedError struct {
	Observation Observation
	msg         string
}

func (e *NotAuthorizedError) Error() string { return e.msg }
func (e *NotAuthorizedError) Unwrap() error { return ErrNotAuthorized }

func outside(kind string, err error) error {
	return fmt.Errorf("the adapter for %s answered outside the contract: %w", kind, err)
}

// token reports whether s is one word with no white space.
func token(s string) bool { return s != "" && !strings.ContainsFunc(s, unicode.IsSpace) }

func (d Description) check() error {
	if d.Protocol != Protocol {
		return fmt.Errorf("it speaks protocol %d, not %d", d.Protocol, Protocol)
	}
	for _, p := range d.Patterns {
		if _, err := regexp.Compile(p.Regexp); err != nil {
			return fmt.Errorf("pattern %q: %v", p.Regexp, err)
		}
		if p.Locator == "" || p.Scope == "" {
			return fmt.Errorf("pattern %q writes no locator or no scope", p.Regexp)
		}
	}
	return nil
}

// check holds an observation of kind to the contract.
func (o Observation) check(kind string) error {
	switch {
	case !token(o.Source) || !strings.HasPrefix(o.Source, kind+":"):
		return fmt.Errorf("source %q is not one word starting with %s:", o.Source, kind)
	case !token(o.Scope) || !strings.HasPrefix(o.Scope, kind+":"):
		return fmt.Errorf("scope %q of %s is not one word starting with %s:", o.Scope, o.Source, kind)
	case o.Locator != "" && !token(o.Locator):
		return fmt.Errorf("locator %q of %s is not one word", o.Locator, o.Source)
	case o.UpdatedAt.IsZero() || o.CreatedAt.IsZero():
		return fmt.Errorf("%s gives no updatedAt or no createdAt", o.Source)
	}
	return nil
}

func (s Snapshot) check(kind string) error {
	if err := s.Observation.check(kind); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, it := range s.Items {
		if it.ID == "" || seen[it.ID] {
			return fmt.Errorf("an item of %s has an empty or repeated ID %q", s.Source, it.ID)
		}
		seen[it.ID] = true
	}
	for _, r := range s.References {
		if !token(r) {
			return fmt.Errorf("reference %q of %s is not one word", r, s.Source)
		}
	}
	return nil
}

// Find returns the references the patterns of each adapter's description
// find in text found in the corpus with identity origin, in the order they
// occur, each once. ${host} in a pattern's regexp stands for the host of
// origin. A match inside a longer one, such as #12 inside
// owner/repo#12, is part of it, not a reference of its own; a pattern that
// needs the origin finds nothing when it is not known.
func Find(text, origin string, descriptions map[string]Description) []Reference {
	host, _, _ := strings.Cut(origin, "/")
	type hit struct {
		from, to int
		ref      Reference
	}
	var hits []hit
	kinds := slices.Sorted(maps.Keys(descriptions))
	for _, kind := range kinds {
		for _, p := range descriptions[kind].Patterns {
			if origin == "" && strings.Contains(p.Regexp+p.Locator+p.Scope, "${") {
				continue
			}
			re, err := regexp.Compile(strings.ReplaceAll(p.Regexp, "${host}", regexp.QuoteMeta(host)))
			if err != nil {
				continue
			}
			expand := func(tpl string, m []int) string {
				tpl = strings.NewReplacer("${origin}", origin, "${host}", host).Replace(tpl)
				return string(re.ExpandString(nil, tpl, text, m))
			}
			for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
				hits = append(hits, hit{m[0], m[1], Reference{Kind: kind, Locator: expand(p.Locator, m), Scope: expand(p.Scope, m)}})
			}
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int {
		if a.from != b.from {
			return a.from - b.from
		}
		return b.to - a.to
	})
	var out []Reference
	seen := map[Reference]bool{}
	end := -1
	for _, h := range hits {
		if h.to <= end {
			continue
		}
		end = max(end, h.to)
		if !seen[h.ref] {
			seen[h.ref] = true
			out = append(out, h.ref)
		}
	}
	return out
}
