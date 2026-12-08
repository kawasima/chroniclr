package sourcecache_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/kawasima/chroniclr/internal/source"
	"github.com/kawasima/chroniclr/internal/source/sourcetest"
	"github.com/kawasima/chroniclr/internal/sourcecache"
)

const (
	origin = "github.com/me/app"
	home   = "demo:github.com/me/app"
)

var (
	ctx = context.Background()
	t0  = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	now = time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
)

func items(text string) []source.Item {
	return []source.Item{{ID: "body", Text: text, ChangedAt: t0}}
}

func setup(t *testing.T, n int) (*sourcetest.Fake, *source.Access, *sourcecache.Store) {
	t.Helper()
	f := sourcetest.New()
	f.Account = "me"
	for i := range n {
		f.Put(fmt.Sprintf("demo:S%d", i), home, t0, items("text"))
	}
	s := sourcecache.At(t.TempDir())
	a := &source.Access{Corpus: origin, Policy: own, Adapters: map[string]source.Adapter{"demo": f}, Snapshots: s}
	return f, a, s
}

// own grants the demo kind's sources of the origin.
var own = source.Policy{Imports: []source.Grant{{Into: origin, From: []string{home}}}}

func key() sourcecache.Key { return sourcecache.Key{Kind: "demo", Account: "me", Corpus: origin} }

func TestAListingThatFailsPartWayKeepsTheCursor(t *testing.T) {
	t.Parallel()
	f, a, s := setup(t, 3)
	f.Page, f.FailAt = 1, 1
	if _, err := sourcecache.Refresh(ctx, a, s, "demo", now); err == nil {
		t.Fatal("the failure was not reported")
	}
	c, err := s.Catalog(key())
	if err != nil || c.Cursor != "" || len(c.Sources) != 0 || !c.LastAttempt.Equal(now) || !c.LastSuccess.IsZero() {
		t.Fatalf("%+v %v", c, err)
	}
	f.FailAt = -1
	if c, err = sourcecache.Refresh(ctx, a, s, "demo", now); err != nil || len(c.Sources) != 3 || c.Cursor != "3" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestASourceListedOnceStaysInTheCatalog(t *testing.T) {
	t.Parallel()
	f, a, s := setup(t, 1)
	sourcecache.Refresh(ctx, a, s, "demo", now)
	f.Put("demo:S9", home, t0, items("new"))
	c, err := sourcecache.Refresh(ctx, a, s, "demo", now)
	if err != nil || len(c.Sources) != 2 {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestALostCacheIsRebuilt(t *testing.T) {
	t.Parallel()
	_, a, _ := setup(t, 2)
	dir := t.TempDir()
	sourcecache.Refresh(ctx, a, sourcecache.At(dir), "demo", now)
	os.RemoveAll(dir)
	c, err := sourcecache.Refresh(ctx, a, sourcecache.At(dir), "demo", now)
	if err != nil || len(c.Sources) != 2 {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestACorruptCacheIsStartedOver(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := sourcecache.At(dir)
	s.UpdateCatalog(key(), func(c *sourcecache.Catalog) error { c.Cursor = "x"; return nil })
	files, _ := filepath.Glob(filepath.Join(dir, "catalogs", "*.json"))
	os.WriteFile(files[0], []byte("{"), 0o644)
	if _, err := s.Catalog(key()); !errors.Is(err, sourcecache.ErrCorrupt) {
		t.Fatalf("reading: %v", err)
	}
	if err := s.UpdateCatalog(key(), func(c *sourcecache.Catalog) error { c.Cursor = "y"; return nil }); err != nil {
		t.Fatal(err)
	}
	if c, err := s.Catalog(key()); err != nil || c.Cursor != "y" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestCatalogsOfOtherAccountsAreApart(t *testing.T) {
	t.Parallel()
	s := sourcecache.At(t.TempDir())
	other := key()
	other.Account = "someone-else"
	s.UpdateCatalog(key(), func(c *sourcecache.Catalog) error { c.Cursor = "mine"; return nil })
	if c, err := s.Catalog(other); err != nil || c.Cursor != "" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestConcurrentUpdatesKeepEachOther(t *testing.T) {
	t.Parallel()
	s := sourcecache.At(t.TempDir())
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			s.UpdateCatalog(key(), func(c *sourcecache.Catalog) error {
				c.Observe(source.Observation{Source: fmt.Sprintf("demo:S%d", i), Scope: home, ChangedAt: t0})
				return nil
			})
		})
	}
	wg.Wait()
	if c, err := s.Catalog(key()); err != nil || len(c.Sources) != 8 {
		t.Fatalf("%d sources, %v", len(c.Sources), err)
	}
}

func TestAKeptSnapshotIsServedOnlyWherePermitted(t *testing.T) {
	t.Parallel()
	_, a, s := setup(t, 1)
	snap, err := a.Read(ctx, "demo:S0", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := a.Kept("demo:S0", snap.Revision); !ok || err != nil {
		t.Fatalf("not served where it was read: %v", err)
	}
	elsewhere := &source.Access{Corpus: "github.com/other/public", Snapshots: s}
	if _, ok, err := elsewhere.Kept("demo:S0", snap.Revision); ok || !errors.Is(err, source.ErrNotAuthorized) {
		t.Fatalf("served to another corpus: %v %v", ok, err)
	}
}

func TestObserve(t *testing.T) {
	t.Parallel()
	var c sourcecache.Catalog
	read := source.Observation{Source: "demo:S", Scope: home, Revision: "r1", ChangedAt: t0}
	c.Observe(read)
	c.Observe(source.Observation{Source: "demo:S", Scope: home, ChangedAt: t0})
	if c.Sources["demo:S"].Revision != "r1" {
		t.Error("a hint no newer dropped the revision read")
	}
	c.Observe(source.Observation{Source: "demo:S", Scope: home, ChangedAt: t0.Add(time.Hour)})
	if c.Sources["demo:S"].Revision != "" {
		t.Error("a newer change kept the revision read before it")
	}
}

// stuck lists one page again and again without completing.
type stuck struct{ *sourcetest.Fake }

func (stuck) List(context.Context, string) (source.Listing, error) {
	return source.Listing{Next: "same", Complete: false}, nil
}

func TestAListingThatDoesNotMoveOnStops(t *testing.T) {
	t.Parallel()
	f, a, s := setup(t, 0)
	a.Adapters["demo"] = stuck{f}
	done := make(chan error)
	go func() { _, err := sourcecache.Refresh(ctx, a, s, "demo", now); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("no error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the listing never ended")
	}
}
