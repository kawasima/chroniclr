package intake_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/corpustest"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/intake"
	"github.com/kawasima/chroniclr/internal/source"
	"github.com/kawasima/chroniclr/internal/source/sourcetest"
	"github.com/kawasima/chroniclr/internal/sourcecache"
)

const (
	origin  = "github.com/me/app"
	home    = "demo:github.com/me/app"
	foreign = "demo:github.com/corp/secret"
)

var (
	ctx = context.Background()
	day = func(n int) time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, n) }
)

func items(text string) []source.Item {
	return []source.Item{{ID: "body", Text: text, ChangedAt: day(0)}}
}

// git answers the commands intake runs with fixed output.
type git map[string]string

func (g git) run(args ...string) (string, error) {
	out, ok := g[strings.Join(args, " ")]
	if !ok {
		return "", errors.New("unexpected git " + strings.Join(args, " "))
	}
	return out, nil
}

type fixture struct {
	root string
	f    *sourcetest.Fake
	w    *intake.Work
	a    *source.Access
}

// setup makes a corpus that uses the demo kind, with examinations xs, and
// a fake adapter holding nothing yet.
func setup(t *testing.T, now time.Time, xs ...*decision.Examination) *fixture {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, corpus.DirName), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, x := range xs {
		corpustest.Write(t, root, x.ID, x)
	}
	f := sourcetest.New()
	f.Account = "me"
	f.Patterns = []source.Pattern{{Regexp: `(?:^|[^\w/])#([0-9]+)`, Locator: "demo:${origin}#$1", Scope: "demo:${origin}"},
		{Regexp: `\b([\w.-]+/[\w.-]+)#([0-9]+)`, Locator: "demo:${host}/$1#$2", Scope: "demo:${host}/$1"}}
	w := &intake.Work{
		Corpus:   corpus.Load(root),
		Identity: origin,
		Config:   corpus.Config{SchemaVersion: 1, Sources: map[string]corpus.SourceConfig{"demo": {}}},
		Store:    sourcecache.At(t.TempDir()),
		Git:      git{"rev-parse --verify --quiet " + intake.Canonical: "c1", "log --format=%B c1": ""}.run,
		Now:      now,
	}
	a := &source.Access{Corpus: origin, Adapters: map[string]source.Adapter{"demo": f}, Snapshots: w.Store}
	return &fixture{root, f, w, a}
}

func examination(id, src, rev string, previous ...string) *decision.Examination {
	return &decision.Examination{ID: id, Source: src, Revision: rev, Previous: previous, Reason: "nothing to record",
		Recorded: decision.Recorded{At: "2026-12-01T00:00:00Z", By: "human"}}
}

func statuses(r intake.Report) []string {
	var out []string
	for _, e := range r.Entries {
		out = append(out, e.Name()+" "+string(e.Status))
	}
	return out
}

func TestASourceIsDeferredWhileUnderDiscussion(t *testing.T) {
	t.Parallel()
	x := setup(t, day(10))
	x.f.Put("demo:S1", home, day(1), items("settled"), "#1")
	x.f.Put("demo:S2", home, day(8), items("still going"), "#2", "demo:github.com/me/app#2")
	if p := x.w.Refresh(ctx, x.a, nil); len(p) != 0 {
		t.Fatal(p)
	}
	r := x.w.Survey(nil)
	if got := statuses(r); !slices.Equal(got, []string{"#1 pending", "#2 deferred"}) {
		t.Fatalf("%v", got)
	}
	if !r.Entries[1].DueAt.Equal(day(15)) {
		t.Errorf("due at %s", r.Entries[1].DueAt)
	}
	// Current work referring to it makes it due at once.
	cur := []source.Reference{{Kind: "demo", Locator: "demo:github.com/me/app#2", Scope: home}}
	x.w.Refresh(ctx, x.a, cur)
	r = x.w.Survey(cur)
	if got := statuses(r); !slices.Contains(got, "#2 pending") {
		t.Errorf("current work: %v", got)
	}
}

func TestAnExaminedSourceIsReadAgainWhenItMayHaveChanged(t *testing.T) {
	t.Parallel()
	rev := source.Revise(items("v1"))
	x := setup(t, day(20), examination("X-0000000000R1", "demo:S1", rev))
	x.f.Put("demo:S1", home, day(1), items("v1"), "#1")
	x.w.Corpus = corpus.Load(x.root)
	if p := x.w.Refresh(ctx, x.a, nil); len(p) != 0 {
		t.Fatal(p)
	}
	if r := x.w.Survey(nil); len(r.Entries) != 0 {
		t.Fatalf("an examined source was reported: %v", statuses(r))
	}
	// Touched without a change of content: listed as changed, read, found
	// the same.
	// The fake lists from an index, so a source it holds is not listed
	// again; what a listing would say of it is observed here.
	touch := func(at time.Time) {
		x.w.Store.UpdateCatalog(sourcecache.Key{Kind: "demo", Account: "me", Corpus: origin}, func(c *sourcecache.Catalog) error {
			c.Observe(source.Observation{Source: "demo:S1", Scope: home, Locator: "#1", ChangedAt: at})
			return nil
		})
	}
	x.f.Put("demo:S1", home, day(2), items("v1"), "#1")
	x.f.Put("demo:S9", home, day(2), items("x"), "#9")
	sourcecache.Refresh(ctx, x.a, x.w.Store, "demo", day(20))
	touch(day(2))
	if got := statuses(x.w.Survey(nil)); !slices.Equal(got, []string{"#9 pending", "#1 unknown"}) {
		t.Fatalf("%v", got)
	}
	reads := x.f.Calls["read"]
	x.w.Refresh(ctx, x.a, nil)
	if got := statuses(x.w.Survey(nil)); !slices.Equal(got, []string{"#9 pending"}) {
		t.Fatalf("read and found the same: %v", got)
	}
	// Its content changed.
	x.f.Put("demo:S1", home, day(3), items("v2"), "#1")
	touch(day(3))
	if got := statuses(x.w.Survey(nil)); !slices.Contains(got, "#1 unknown") {
		t.Fatalf("touched since read: %v", got)
	}
	x.w.Refresh(ctx, x.a, nil)
	if got := statuses(x.w.Survey(nil)); !slices.Contains(got, "#1 pending") {
		t.Fatalf("changed: %v", got)
	}
	if x.f.Calls["read"] <= reads {
		t.Error("the changed source was not read")
	}
}

func TestReferencesAreResolvedOnlyWherePermitted(t *testing.T) {
	t.Parallel()
	x := setup(t, day(20))
	x.f.Put("demo:S1", home, day(1), items("ours"), "demo:github.com/me/app#1")
	x.f.Put("demo:S7", foreign, day(1), items("theirs"), "demo:github.com/corp/secret#7")
	x.w.Git = git{
		"rev-parse --verify --quiet " + intake.Canonical: "c1",
		"log --format=%B c1":                             "Fixes #1, see corp/secret#7 and #4\n",
	}.run
	// #1 is listed too, so resolving it only names the listed source.
	x.w.Refresh(ctx, x.a, nil)
	got := statuses(x.w.Survey(nil))
	want := []string{"demo:github.com/me/app#1 pending", "demo:github.com/me/app#4 unresolved", "demo:github.com/corp/secret#7 not authorized"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	if x.f.Calls["read"] != 0 {
		t.Error("a source was read")
	}
}

func TestWhenASourceWasFirstSeenOutlastsItsChanges(t *testing.T) {
	t.Parallel()
	x := setup(t, day(10))
	x.f.Put("demo:S1", home, day(9), items("a"), "#1")
	x.w.Refresh(ctx, x.a, nil)
	x.w.Survey(nil)
	// Changed every few days: due when the deferral runs out, 30 days
	// after it was first seen.
	x.w.Store.UpdateCatalog(sourcecache.Key{Kind: "demo", Account: "me", Corpus: origin}, func(c *sourcecache.Catalog) error {
		c.Observe(source.Observation{Source: "demo:S1", Scope: home, Locator: "#1", ChangedAt: day(38)})
		return nil
	})
	x.w.Now = day(39)
	r := x.w.Survey(nil)
	if got := statuses(r); !slices.Equal(got, []string{"#1 deferred"}) || !r.Entries[0].DueAt.Equal(day(40)) {
		t.Fatalf("%v %v", got, r.Entries)
	}
}

func TestASurveySaysWhatItCouldNotSee(t *testing.T) {
	t.Parallel()
	x := setup(t, day(10))
	if r := x.w.Survey(nil); !slices.Equal(r.Problems, []string{"demo has never been listed"}) {
		t.Fatalf("%v", r.Problems)
	}
	x.w.Refresh(ctx, x.a, nil)
	x.w.Now = day(12)
	if r := x.w.Survey(nil); len(r.Problems) != 1 || !strings.Contains(r.Problems[0], "last listed completely on 2026-12-11") {
		t.Fatalf("%v", r.Problems)
	}
	x.f.Unavailable = true
	if p := x.w.Refresh(ctx, x.a, nil); len(p) == 0 {
		t.Fatal("an adapter that cannot observe made the answer complete")
	}
	if r := x.w.Survey(nil); len(r.Problems) != 1 {
		t.Fatalf("a failed attempt silenced the reminder: %v", r.Problems)
	}
}

func TestScanSearchesOnlyNewCommits(t *testing.T) {
	t.Parallel()
	x := setup(t, day(10))
	x.w.Store.UpdateCorpus(origin, func(c *sourcecache.Corpus) error {
		c.Descriptions["demo"] = source.Description{Patterns: x.f.Patterns}
		return nil
	})
	g := git{"rev-parse --verify --quiet " + intake.Canonical: "c1", "log --format=%B c1": "#1"}
	x.w.Git = g.run
	if err := x.w.Scan(0); err != nil {
		t.Fatal(err)
	}
	g["rev-parse --verify --quiet "+intake.Canonical] = "c3"
	g["merge-base --is-ancestor c1 c3"] = ""
	g["rev-list --count c1..c3"] = "5"
	if err := x.w.Scan(2); !errors.Is(err, intake.ErrTooMuchHistory) {
		t.Fatalf("err %v", err)
	}
	g["log --format=%B c1..c3"] = "#2"
	if err := x.w.Scan(10); err != nil {
		t.Fatal(err)
	}
	cc, _ := x.w.Store.Corpus(origin)
	if len(cc.Found) != 2 || cc.Scanned != "c3" {
		t.Fatalf("%+v", cc)
	}
}

func TestACorpusWithoutSourcesIsNotTold(t *testing.T) {
	t.Parallel()
	x := setup(t, day(10))
	x.w.Config.Sources = nil
	if x.w.InUse() {
		t.Fatal("in use")
	}
	if r := x.w.Survey([]source.Reference{{Kind: "demo", Locator: "demo:github.com/me/app#1"}}); len(r.Entries)+len(r.Problems) != 0 {
		t.Fatalf("%+v", r)
	}
}
