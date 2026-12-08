package sourcecache

import (
	"context"
	"time"

	"github.com/kawasima/chroniclr/internal/source"
)

// Refresh lists what the adapter of kind has changed since the catalog's
// cursor, page by page, and writes the observations and the new cursor
// together once the listing is complete. A listing that fails part way
// changes nothing but the time of the attempt, so no source listed in it
// is lost behind an advanced cursor. It returns the catalog as written.
func Refresh(ctx context.Context, a *source.Access, s *Store, kind string, now time.Time) (*Catalog, error) {
	d, err := a.Describe(ctx, kind)
	if err != nil {
		return nil, err
	}
	k := Key{Kind: kind, Account: d.Account, Corpus: a.Corpus}
	if err := s.UpdateCorpus(a.Corpus, func(c *Corpus) error {
		c.Catalogs[kind], c.Descriptions[kind] = k, d
		return nil
	}); err != nil {
		return nil, err
	}
	start, err := s.Catalog(k)
	if err != nil {
		start = &Catalog{Key: k}
	}
	cursor := start.Cursor
	var seen []source.Observation
	for {
		l, err := a.List(ctx, kind, cursor)
		if err != nil {
			s.UpdateCatalog(k, func(c *Catalog) error { c.LastAttempt = now; return nil })
			return nil, err
		}
		seen = append(seen, l.Observations...)
		cursor = l.Next
		if l.Complete {
			break
		}
	}
	var out *Catalog
	err = s.UpdateCatalog(k, func(c *Catalog) error {
		for _, o := range seen {
			c.Observe(o)
		}
		c.Cursor, c.LastAttempt, c.LastSuccess = cursor, now, now
		out = c
		return nil
	})
	return out, err
}

// Observe merges what was observed of a source. A newer change replaces
// what was known, including a revision read before it; an observation no
// newer keeps a known revision.
func (c *Catalog) Observe(o source.Observation) {
	if c.Sources == nil {
		c.Sources = map[string]source.Observation{}
	}
	old, ok := c.Sources[o.Source]
	switch {
	case !ok, o.ChangedAt.After(old.ChangedAt):
		c.Sources[o.Source] = o
	case o.Revision != "":
		old.Revision, old.Scope = o.Revision, o.Scope
		if o.Locator != "" {
			old.Locator = o.Locator
		}
		c.Sources[o.Source] = old
	}
}
