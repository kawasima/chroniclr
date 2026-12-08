package sourcecache_test

import (
	"context"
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
	ctx  = context.Background()
	t0   = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	now  = time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	me   = sourcecache.Account{Kind: "demo", Name: "me"}
	desc = source.Description{Protocol: source.Protocol, Account: "me"}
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

func key() sourcecache.Key {
	return sourcecache.Key{Kind: "demo", Account: "me", Corpus: origin, Scopes: sourcecache.ScopesDigest([]string{home})}
}

func TestAListingThatFailsPartWayKeepsTheCursor(t *testing.T) {
	t.Parallel()
	f, a, s := setup(t, 3)
	f.Page, f.FailAt = 1, 1
	if _, _, err := sourcecache.Refresh(ctx, a, s, "demo", desc, now); err == nil {
		t.Fatal("the failure was not reported")
	}
	c, err := s.Catalog(key())
	if err != nil || c.Cursor != "" || len(c.Listed) != 0 || !c.LastAttempt.Equal(now) || !c.LastSuccess.IsZero() {
		t.Fatalf("%+v %v", c, err)
	}
	f.FailAt = -1
	c, listed, err := sourcecache.Refresh(ctx, a, s, "demo", desc, now)
	if err != nil || c.Cursor != "3" || len(c.Listed) != 3 || len(listed) != 3 {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestAFullListingForgetsWhatIsNoLongerListed(t *testing.T) {
	t.Parallel()
	f, a, s := setup(t, 2)
	sourcecache.Refresh(ctx, a, s, "demo", desc, now)
	f.Remove("demo:S0")
	// An incremental listing cannot see the removal.
	c, _, _ := sourcecache.Refresh(ctx, a, s, "demo", desc, now.Add(time.Hour))
	if !c.Listed["demo:S0"] {
		t.Fatalf("%v", c.Listed)
	}
	c, _, _ = sourcecache.Refresh(ctx, a, s, "demo", desc, now.Add(sourcecache.FullEvery))
	if c.Listed["demo:S0"] || !c.Listed["demo:S1"] {
		t.Fatalf("a full listing kept what it no longer lists: %v", c.Listed)
	}
}

func TestCatalogsAreKeptByAccountAndScopes(t *testing.T) {
	t.Parallel()
	f, a, s := setup(t, 1)
	sourcecache.Refresh(ctx, a, s, "demo", desc, now)
	other := desc
	other.Account = "work"
	c, _, _ := sourcecache.Refresh(ctx, a, s, "demo", other, now)
	if c.Key.Account != "work" || c.Cursor != "1" || f.Calls["list"] != 2 {
		t.Fatalf("%+v", c)
	}
	// Another grant lists from the start into a catalog of its own.
	a.Policy = source.Policy{Imports: []source.Grant{{Into: origin, From: []string{home, "demo:github.com/corp/*"}}}}
	c, _, _ = sourcecache.Refresh(ctx, a, s, "demo", desc, now.Add(time.Hour))
	if c.Key == key() || !c.LastFull.Equal(now.Add(time.Hour)) {
		t.Fatalf("%+v", c)
	}
}

// pages lists pages whose cursors go round.
type pages struct {
	*sourcetest.Fake
	next []string
}

func (p *pages) List(_ context.Context, _ []string, cursor string) (source.Listing, error) {
	n := p.next[0]
	p.next = append(p.next[1:], n)
	return source.Listing{Next: n}, nil
}

func TestAListingThatGoesRoundStops(t *testing.T) {
	t.Parallel()
	for _, next := range [][]string{{"same"}, {"A", "B"}, {""}} {
		f, a, s := setup(t, 0)
		a.Adapters["demo"] = &pages{f, next}
		done := make(chan error)
		go func() { _, _, err := sourcecache.Refresh(ctx, a, s, "demo", desc, now); done <- err }()
		select {
		case err := <-done:
			if err == nil {
				t.Fatalf("%v: no error", next)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%v: the listing never ended", next)
		}
	}
}

func TestALateAnswerDoesNotReplaceANewerOne(t *testing.T) {
	t.Parallel()
	var o sourcecache.Observations
	newer := sourcecache.Meta{Observation: source.Observation{Source: "demo:S1", Scope: "demo:a"}, Seq: 2}
	older := sourcecache.Meta{Observation: source.Observation{Source: "demo:S1", Scope: "demo:b"}, Seq: 1}
	o.Observe(newer)
	o.Observe(older)
	if got := o.Sources["demo:S1"].Meta; got.Scope != "demo:a" || got.Seq != 2 {
		t.Fatalf("%+v", got)
	}
	o.PutRead(sourcecache.Read{Observation: newer.Observation, Revision: "r2", Seq: 2}, t0)
	o.PutRead(sourcecache.Read{Observation: older.Observation, Revision: "r1", Seq: 1}, t0)
	if got := o.Sources["demo:S1"].Read; got.Revision != "r2" || got.Scope != "demo:a" {
		t.Fatalf("a read was merged with another: %+v", got)
	}
}

func TestWhenContentChangedIsWhatTheReadFound(t *testing.T) {
	t.Parallel()
	var o sourcecache.Observations
	read := func(rev string, seq int64, at, changed time.Time) time.Time {
		o.PutRead(sourcecache.Read{Observation: source.Observation{Source: "demo:S1"}, Revision: rev, Seq: seq, At: at}, changed)
		return o.Sources["demo:S1"].Read.ContentChangedAt
	}
	if got := read("r1", 1, now, t0); !got.Equal(t0) {
		t.Fatalf("first read: %s", got)
	}
	// Something was removed: no item says when, so the read does.
	if got := read("r2", 2, now.Add(time.Hour), t0); !got.Equal(now.Add(time.Hour)) {
		t.Fatalf("removal: %s", got)
	}
	// Read again, unchanged: the time stands.
	if got := read("r2", 3, now.Add(2*time.Hour), t0); !got.Equal(now.Add(time.Hour)) {
		t.Fatalf("unchanged: %s", got)
	}
}

func TestBeginOrdersRequests(t *testing.T) {
	t.Parallel()
	s := sourcecache.At(t.TempDir())
	var wg sync.WaitGroup
	seqs := make(chan int64, 20)
	for range 20 {
		wg.Go(func() {
			n, err := s.Begin(me)
			if err != nil {
				t.Error(err)
			}
			seqs <- n
		})
	}
	wg.Wait()
	close(seqs)
	seen := map[int64]bool{}
	for n := range seqs {
		if seen[n] {
			t.Fatalf("seq %d taken twice", n)
		}
		seen[n] = true
	}
}

func TestACorruptCacheIsStartedOver(t *testing.T) {
	t.Parallel()
	_, a, s := setup(t, 1)
	sourcecache.Refresh(ctx, a, s, "demo", desc, now)
	var path string
	filepath.WalkDir(s.Dir(), func(p string, d os.DirEntry, err error) error {
		if filepath.Base(filepath.Dir(p)) == "observations" && filepath.Ext(p) == ".json" {
			path = p
		}
		return nil
	})
	os.WriteFile(path, []byte("{"), 0o644)
	if _, err := s.Observations(me); err == nil {
		t.Fatal("a corrupt file was read")
	}
	if _, _, err := sourcecache.Refresh(ctx, a, s, "demo", desc, now); err != nil {
		t.Fatal(err)
	}
	if o, err := s.Observations(me); err != nil || len(o.Sources) != 1 {
		t.Fatalf("%+v %v", o, err)
	}
}

func TestAKeptSnapshotIsServedOnlyWherePermitted(t *testing.T) {
	t.Parallel()
	f, a, s := setup(t, 0)
	f.Put("demo:S1", home, t0, items("text"))
	snap, err := a.Read(ctx, "demo:S1", source.Known{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := a.Kept("demo:S1", snap.Revision, ""); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	// Moved out since it was read.
	if _, _, err := a.Kept("demo:S1", snap.Revision, "demo:github.com/corp/secret"); err == nil {
		t.Fatal("served after it moved out")
	}
	other := &source.Access{Corpus: "github.com/other/repo", Adapters: a.Adapters, Snapshots: s}
	if _, _, err := other.Kept("demo:S1", snap.Revision, ""); err == nil {
		t.Fatal("served to a corpus that may not import it")
	}
}

func TestASnapshotKeepsTheScopeItWasReadIn(t *testing.T) {
	t.Parallel()
	_, a, s := setup(t, 0)
	lib := "demo:github.com/me/lib"
	a.Policy = source.Policy{Imports: []source.Grant{{Into: origin, From: []string{home, lib}}}}
	// The same content read before and after it moved: what each read
	// made of it in its scope stays apart.
	for _, scope := range []string{home, lib} {
		snap := source.Snapshot{Observation: source.Observation{Source: "demo:S1", Scope: scope, UpdatedAt: t0, CreatedAt: t0}, Items: items("text"), References: []string{scope + "#2"}}
		snap.Revision = source.Revise(snap.Items)
		if err := s.PutSnapshot(snap); err != nil {
			t.Fatal(err)
		}
	}
	rev := source.Revise(items("text"))
	for _, scope := range []string{home, lib} {
		got, ok, err := a.Kept("demo:S1", rev, scope)
		if err != nil || !ok || got.Scope != scope || got.References[0] != scope+"#2" {
			t.Errorf("%s: %+v %v %v", scope, got, ok, err)
		}
	}
	if ss, err := s.Snapshots("demo:S1", rev); err != nil || len(ss) != 2 {
		t.Fatalf("%d %v", len(ss), err)
	}
}

// blocking lists after release is closed, telling when it is asked.
type blocking struct {
	*sourcetest.Fake
	asked   chan string
	release chan struct{}
	name    string
}

func (b *blocking) List(ctx context.Context, scopes []string, cursor string) (source.Listing, error) {
	b.asked <- b.name
	<-b.release
	return b.Fake.List(ctx, scopes, cursor)
}

func TestListingsOfACatalogAreMadeOneAtATime(t *testing.T) {
	t.Parallel()
	f, _, s := setup(t, 1)
	asked := make(chan string, 2)
	first, second := &blocking{f, asked, make(chan struct{}), "first"}, &blocking{f, asked, make(chan struct{}), "second"}
	close(second.release)
	done := make(chan error, 2)
	a1 := &source.Access{Corpus: origin, Policy: own, Adapters: map[string]source.Adapter{"demo": first}, Snapshots: s}
	a2 := &source.Access{Corpus: origin, Policy: own, Adapters: map[string]source.Adapter{"demo": second}, Snapshots: s}
	go func() { _, _, err := sourcecache.Refresh(ctx, a1, s, "demo", desc, now); done <- err }()
	if got := <-asked; got != "first" {
		t.Fatal(got)
	}
	go func() { _, _, err := sourcecache.Refresh(ctx, a2, s, "demo", desc, now.Add(time.Hour)); done <- err }()
	select {
	case got := <-asked:
		t.Fatalf("%s listed while the first listing went on", got)
	case <-time.After(20 * time.Millisecond):
	}
	close(first.release)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	// The second listing went on from where the first ended.
	if c, err := s.Catalog(key()); err != nil || !c.LastSuccess.Equal(now.Add(time.Hour)) || c.Cursor == "" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestAnEarlierDescriptionArrivingLateIsNotKept(t *testing.T) {
	t.Parallel()
	s := sourcecache.At(t.TempDir())
	first, _ := s.BeginDescription(origin)
	second, _ := s.BeginDescription(origin)
	s.UpdateCorpus(origin, func(c *sourcecache.Corpus) error {
		c.Describe("demo", source.Description{Account: "work"}, second)
		c.Describe("demo", source.Description{Account: "me"}, first)
		c.FailDescribe("demo", sourcecache.Failure{Reason: "late", Seq: first})
		return nil
	})
	c, err := s.Corpus(origin)
	if err != nil || c.Descriptions["demo"].Account != "work" || len(c.Undescribed) != 0 {
		t.Fatalf("%+v %v", c, err)
	}
}
