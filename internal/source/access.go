package source

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Reference is a locator found in local text, with the scope the pattern
// that found it gives.
type Reference struct {
	Kind    string `json:"kind"`
	Locator string `json:"locator"`
	Scope   string `json:"scope"`
}

// Access is the one way Chroniclr reaches sources for a corpus: every
// listing, resolution and read goes through it, built-in adapters and
// external ones alike, and each checks the user's policy for the corpus.
// A scope known before resolving is checked before the adapter is asked,
// and the scope the adapter reports is checked again before anything of
// the source's content is returned, so that a reference, a redirect or a
// moved source never widens what is imported.
type Access struct {
	// Corpus is the identity of the corpus, as Origin gives it; empty when
	// it could not be established.
	Corpus   string
	Policy   Policy
	Adapters map[string]Adapter
	// Snapshots, when set, keeps every snapshot read and serves kept ones.
	Snapshots Snapshots
}

// Snapshots keeps snapshots that were read. What it serves is checked
// like what an adapter returns: a snapshot kept while working on one
// corpus is not shown for another that may not import it.
type Snapshots interface {
	Snapshot(source, revision string) (Snapshot, bool, error)
	PutSnapshot(Snapshot) error
}

// Describe asks the adapter of kind to describe itself.
func (a *Access) Describe(ctx context.Context, kind string) (Description, error) {
	ad, err := a.adapter(kind)
	if err != nil {
		return Description{}, err
	}
	return ad.Describe(ctx)
}

// Kept returns the snapshot of a source at a revision, if one was kept and
// its scope may be imported.
func (a *Access) Kept(id, revision string) (Snapshot, bool, error) {
	if a.Snapshots == nil {
		return Snapshot{}, false, nil
	}
	s, ok, err := a.Snapshots.Snapshot(id, revision)
	if err != nil || !ok {
		return Snapshot{}, false, err
	}
	if err := a.authorize(KindOf(id), s.Scope, id); err != nil {
		return Snapshot{}, false, err
	}
	return s, true, nil
}

// KindOf returns the kind of a source ID, the name before its first colon.
func KindOf(id string) string {
	k, _, _ := strings.Cut(id, ":")
	return k
}

func (a *Access) adapter(kind string) (Adapter, error) {
	ad := a.Adapters[kind]
	if ad == nil {
		return nil, fmt.Errorf("%w: no adapter for %s is in use", ErrUnavailable, kind)
	}
	return ad, nil
}

// Allows reports whether sources of kind in scope may be imported.
func (a *Access) Allows(kind, scope string) bool { return a.Policy.Allows(a.Corpus, kind, scope) }

func (a *Access) authorize(kind, scope, what string) error {
	if a.Allows(kind, scope) {
		return nil
	}
	into := a.Corpus
	if into == "" {
		into = "a corpus whose origin could not be established"
	}
	return &NotAuthorizedError{Scope: scope, msg: fmt.Sprintf("%s: %s is in %s, which is not permitted to be imported into %s", ErrNotAuthorized, what, scope, into)}
}

// NotAuthorizedError says in which scope a source was found that may not
// be imported. It is ErrNotAuthorized.
type NotAuthorizedError struct {
	Scope string
	msg   string
}

func (e *NotAuthorizedError) Error() string { return e.msg }
func (e *NotAuthorizedError) Unwrap() error { return ErrNotAuthorized }

// List lists the sources of kind changed since cursor that may be
// imported; the others are left out, and named with their scopes only in
// Refused.
func (a *Access) List(ctx context.Context, kind, cursor string) (Listing, error) {
	ad, err := a.adapter(kind)
	if err != nil {
		return Listing{}, err
	}
	l, err := ad.List(ctx, cursor)
	if err != nil {
		return l, err
	}
	kept := l.Observations[:0:0]
	for _, o := range l.Observations {
		switch {
		case KindOf(o.Source) != kind:
		case a.Allows(kind, o.Scope):
			kept = append(kept, o)
		default:
			l.Refused = append(l.Refused, Observation{Source: o.Source, Scope: o.Scope})
		}
	}
	l.Observations = kept
	return l, nil
}

// Resolve observes the source a reference or a source ID names. A
// reference's scope is checked before the adapter is asked; the scope the
// adapter reports is checked after.
func (a *Access) Resolve(ctx context.Context, kind, ref, knownScope string) (Observation, error) {
	if knownScope != "" {
		if err := a.authorize(kind, knownScope, ref); err != nil {
			return Observation{}, err
		}
	}
	ad, err := a.adapter(kind)
	if err != nil {
		return Observation{}, err
	}
	o, err := ad.Revision(ctx, ref)
	if err != nil {
		return o, err
	}
	if KindOf(o.Source) != kind {
		return Observation{}, fmt.Errorf("the adapter for %s resolved %s to %s, which is not of its kind", kind, ref, o.Source)
	}
	return o, a.authorize(kind, o.Scope, ref)
}

// Read reads a source whole, after checking its current scope, and
// computes its revision from its items.
func (a *Access) Read(ctx context.Context, ref, knownScope string) (Snapshot, error) {
	kind := KindOf(ref)
	o, err := a.Resolve(ctx, kind, ref, knownScope)
	if err != nil {
		return Snapshot{}, err
	}
	ad, err := a.adapter(kind)
	if err != nil {
		return Snapshot{}, err
	}
	s, err := ad.Read(ctx, o.Source)
	if err != nil {
		return s, err
	}
	if s.Source != o.Source {
		return Snapshot{}, fmt.Errorf("the adapter for %s read %s when asked for %s", kind, s.Source, o.Source)
	}
	if err := a.authorize(kind, s.Scope, ref); err != nil {
		return Snapshot{}, err
	}
	s.Revision = Revise(s.Items)
	if t := LastChange(s.Items); t.After(s.ChangedAt) {
		s.ChangedAt = t
	}
	if a.Snapshots != nil {
		if err := a.Snapshots.PutSnapshot(s); err != nil {
			return s, fmt.Errorf("could not keep the snapshot of %s: %w", s.Source, err)
		}
	}
	return s, nil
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
