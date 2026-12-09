package sourcecache

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/kawasima/chroniclr/internal/filelock"
	"github.com/kawasima/chroniclr/internal/source"
)

// FullEvery is how old the last full listing of a catalog may be before
// the next listing starts from the empty cursor: an incremental listing
// sees what changed, never what was deleted or moved out.
const FullEvery = 7 * 24 * time.Hour

// Refresh lists what the adapter of kind, described by d, has changed
// since the catalog's cursor, or everything when a full listing is due,
// page by page, and writes the observations, the sources listed and the
// new cursor once the listing is complete. A listing that fails part way
// changes nothing but the attempt and why it failed, so no source listed
// in it is lost behind an advanced cursor. Listings of one catalog are
// made one at a time, from reading its cursor to writing it, so a listing
// that ends late never replaces what a later one found, and each goes on
// from where the one before ended. It returns the catalog as written and
// what this listing observed, by source.
func Refresh(ctx context.Context, a *source.Access, s *Store, kind string, d source.Description, now time.Time) (*Catalog, map[string]source.Observation, error) {
	k := Key{Kind: kind, Account: d.Account, Corpus: a.Corpus, Scopes: ScopesDigest(a.Scopes(kind))}
	acct := Account{Kind: kind, Name: d.Account}
	if err := os.MkdirAll(filepath.Dir(s.catalogPath(k)), 0o755); err != nil {
		return nil, nil, err
	}
	release, err := filelock.Lock(ctx, s.catalogPath(k)+".listing")
	if err != nil {
		return nil, nil, err
	}
	defer release()
	if err := s.UpdateCorpus(a.Corpus, func(c *Corpus) error {
		c.Catalogs[kind] = k
		return nil
	}); err != nil {
		return nil, nil, err
	}
	start, err := s.Catalog(k)
	if err != nil {
		start = &Catalog{Key: k}
	}
	// The cursor holds only while what the listings before it observed is
	// kept: a listed source whose observation is lost is listed again.
	full := start.Cursor == "" || now.Sub(start.LastFull) >= FullEvery
	if o, err := s.Observations(acct); err != nil {
		full = true
	} else {
		for id := range start.Listed {
			if r := o.Sources[id]; r == nil || r.Meta == nil {
				full = true
				break
			}
		}
	}
	cursor := start.Cursor
	if full {
		cursor = ""
	}
	seq, err := s.Begin(acct)
	if err != nil {
		return nil, nil, err
	}
	failed := func(err error) (*Catalog, map[string]source.Observation, error) {
		s.UpdateCatalog(k, func(c *Catalog) error { c.LastAttempt, c.Failure = now, err.Error(); return nil })
		return nil, nil, err
	}
	var seen []source.Observation
	var pager source.Pager
	for {
		l, err := a.List(ctx, kind, cursor)
		if err != nil {
			return failed(err)
		}
		seen = append(seen, l.Observations...)
		if l.Complete {
			cursor = l.Next
			break
		}
		if _, err := pager.More(true, l.Next); err != nil || l.Next == cursor {
			if err == nil {
				err = errors.New("the adapter did not move its cursor on")
			}
			return failed(fmt.Errorf("the listing of %s cannot go on: %w", kind, err))
		}
		cursor = l.Next
	}
	listed := map[string]source.Observation{}
	if err := s.UpdateObservations(acct, func(o *Observations) error {
		for _, ob := range seen {
			o.Observe(Meta{Observation: ob, Seq: seq, At: now})
			listed[ob.Source] = ob
		}
		return nil
	}); err != nil {
		return nil, nil, err
	}
	var out *Catalog
	err = s.UpdateCatalog(k, func(c *Catalog) error {
		if full {
			c.Listed, c.LastFull = map[string]bool{}, now
		}
		for id := range listed {
			c.Listed[id] = true
		}
		c.Cursor, c.LastAttempt, c.LastSuccess, c.Failure = cursor, now, now, ""
		out = c
		return nil
	})
	return out, listed, err
}
