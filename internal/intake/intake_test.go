package intake_test

import (
	"context"
	"errors"
	"fmt"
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
	lib     = "demo:github.com/corp/lib"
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
	g    git
}

// setup makes a corpus that uses the demo kind, may import its origin's
// and lib's demo sources, holds examinations xs, and has a fake adapter
// holding nothing yet. Its branch holds no commit the canonical one does
// not, with the commit message msg.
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
		{Regexp: `\b([\w.-]+/[\w.-]+)#([0-9]+)`, Locator: "demo:${host}/$1#$2", Scope: "demo:${host}/$1"},
		{Regexp: `demo:(?i:${host})/([\w.-]+/[\w.-]+)#([0-9]+)\b`, Locator: "demo:${host}/$1#$2", Scope: "demo:${host}/$1"}}
	g := git{
		"rev-parse --path-format=absolute --git-common-dir":            "/repo/.git",
		"rev-parse --verify --quiet " + intake.Canonical:               "c1",
		"log --format=%B c1":                                           "",
		"merge-base " + intake.Canonical + " HEAD":                     "c1",
		"log --format=%B c1..HEAD":                                     "",
		"-c core.quotePath=false diff -U0 --no-color --no-ext-diff c1": "",
	}
	w := &intake.Work{
		Corpus:   corpus.Load(root),
		Identity: origin,
		Config:   corpus.Config{SchemaVersion: 1, Sources: map[string]corpus.SourceConfig{"demo": {}}},
		Policy:   source.Policy{Imports: []source.Grant{{Into: origin, From: []string{home, lib}}}},
		Store:    sourcecache.At(t.TempDir()),
		Git:      g.run,
		Now:      now,
	}
	a := &source.Access{Corpus: origin, Policy: w.Policy, Adapters: map[string]source.Adapter{"demo": f}, Snapshots: w.Store}
	return &fixture{root, f, w, a, g}
}

// refresh refreshes and fails the test on any problem.
func (x *fixture) refresh(t *testing.T) []source.Reference {
	t.Helper()
	cur, p := x.w.Refresh(ctx, x.a)
	if len(p) != 0 {
		t.Fatal(p)
	}
	return cur
}

// restart stands for another process: an access that has described
// nothing yet.
func (x *fixture) restart() *source.Access {
	x.a = &source.Access{Corpus: origin, Policy: x.w.Policy, Adapters: map[string]source.Adapter{"demo": x.f}, Snapshots: x.w.Store}
	return x.a
}

// grant sets the grants of the corpus.
func (x *fixture) grant(from ...string) {
	x.w.Policy = source.Policy{Imports: []source.Grant{{Into: origin, From: from}}}
	x.a.Policy = x.w.Policy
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
	r := x.w.Survey(x.refresh(t))
	if got := statuses(r); !slices.Equal(got, []string{"#1 pending", "#2 deferred"}) {
		t.Fatalf("%v", got)
	}
	if !r.Entries[1].DueAt.Equal(day(15)) {
		t.Errorf("due at %s", r.Entries[1].DueAt)
	}
	// Current work referring to it makes it due at once.
	x.g["log --format=%B c1..HEAD"] = "Fix #2"
	cur := x.refresh(t)
	if got := statuses(x.w.Survey(cur)); !slices.Contains(got, "#2 pending") {
		t.Errorf("current work: %v", got)
	}
}

func TestOnlyAChangeOfContentPutsOffAnExaminedSource(t *testing.T) {
	t.Parallel()
	x := setup(t, day(2), examination("X-0000000000R1", "demo:S1", source.Revise(items("v1"))))
	x.f.Put("demo:S1", home, day(1), items("v1"), "#1")
	if got := statuses(x.w.Survey(x.refresh(t))); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	// A reaction moves the hint and nothing else: the source is read again
	// and stays examined.
	x.f.Put("demo:S1", home, day(11), items("v1"), "#1")
	x.w.Now = day(12)
	reads, asked := x.f.Calls["read"], x.f.Calls["revision"]
	if got := statuses(x.w.Survey(x.refresh(t))); len(got) != 0 || x.f.Calls["read"] == reads {
		t.Fatalf("%v, %d reads", got, x.f.Calls["read"]-reads)
	}
	// The listing has just observed it: it is not asked about again.
	if x.f.Calls["revision"] != asked {
		t.Errorf("asked %d times more before reading", x.f.Calls["revision"]-asked)
	}
	// A new comment changes the content: the quiet period runs from it.
	x.f.Put("demo:S1", home, day(13), append(items("v1"), source.Item{ID: "c1", Text: "but", ChangedAt: day(13)}), "#1")
	x.w.Now = day(14)
	r := x.w.Survey(x.refresh(t))
	if got := statuses(r); !slices.Equal(got, []string{"#1 deferred"}) || r.Entries[0].Need != source.Changed || !r.Entries[0].DueAt.Equal(day(20)) {
		t.Fatalf("%v %+v", got, r.Entries)
	}
}

func TestASourceThatCannotBeObservedIsUnknown(t *testing.T) {
	t.Parallel()
	x := setup(t, day(2), examination("X-0000000000R1", "demo:S1", source.Revise(items("v1"))))
	x.f.Put("demo:S1", home, day(1), items("v1"), "#1")
	x.refresh(t)
	// The account loses sight of it.
	x.f.Remove("demo:S1")
	x.w.Now = day(3)
	x.refresh(t)
	r := x.w.Survey(nil)
	if got := statuses(r); !slices.Equal(got, []string{"#1 unknown"}) || !strings.Contains(r.Entries[0].Reason, "can no longer see") {
		t.Fatalf("%v %+v", got, r.Entries)
	}
}

func TestAnExaminedSourceIsObservedFromTheCorpusAlone(t *testing.T) {
	t.Parallel()
	// A source no listing returns, examined: losing the cache loses no
	// knowledge, since the examination says to observe it.
	x := setup(t, day(2), examination("X-0000000000R7", "demo:S7", source.Revise(items("v1"))))
	x.f.Put("demo:S7", lib, day(1), items("v1"), "corp/lib#7")
	x.f.Unlisted["demo:S7"] = true
	for range 2 {
		// The cache is lost between commands.
		x.w.Store = sourcecache.At(t.TempDir())
		x.restart()
		if got := statuses(x.w.Survey(x.refresh(t))); len(got) != 0 {
			t.Fatalf("%v", got)
		}
	}
	x.f.Put("demo:S7", lib, day(3), items("v2"), "corp/lib#7")
	x.w.Now = day(4)
	if got := statuses(x.w.Survey(x.refresh(t))); !slices.Equal(got, []string{"corp/lib#7 deferred"}) {
		t.Fatalf("%v", got)
	}
}

func TestAnotherAccountSeesNothingTheFirstObserved(t *testing.T) {
	t.Parallel()
	x := setup(t, day(2), examination("X-0000000000R1", "demo:S1", source.Revise(items("v1"))))
	x.f.Put("demo:S1", home, day(1), items("v1"), "#1")
	x.refresh(t)
	// The user switches to an account that cannot see the source.
	x.f.Account = "work"
	x.f.Remove("demo:S1")
	x.restart()
	x.refresh(t)
	r := x.w.Survey(nil)
	if got := statuses(r); !slices.Equal(got, []string{"demo:S1 unknown"}) || r.Accounts["demo"] != "work" {
		t.Fatalf("%v %v", got, r.Accounts)
	}
}

func TestANeedCountsFromWhenItWasFirstFound(t *testing.T) {
	t.Parallel()
	x := setup(t, day(0), examination("X-0000000000R1", "demo:S1", source.Revise(items("v1"))))
	x.f.Put("demo:S1", home, day(0), items("v1"), "#1")
	if got := statuses(x.w.Survey(x.refresh(t))); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	comment := func(id string, d int) []source.Item {
		return append(items("v1"), source.Item{ID: id, Text: fmt.Sprint("edited on day ", d), ChangedAt: day(d)})
	}
	// Examined, then a comment edited every day: the quiet period never
	// ends, and what the source shows now changed only today.
	x.f.Put("demo:S1", home, day(1), comment("c1", 1), "#1")
	x.w.Now = day(1)
	x.w.Survey(x.refresh(t))
	// The comment that held the first change is deleted, another goes on.
	x.f.Put("demo:S1", home, day(10), comment("c2", 10), "#1")
	x.w.Now = day(10)
	x.w.Survey(x.refresh(t))
	// An attempt to observe it fails.
	x.f.Failing = map[string]error{"list": errors.New("timed out"), "revision": errors.New("timed out")}
	x.w.Now = day(15)
	x.w.Refresh(ctx, x.restart())
	if got := statuses(x.w.Survey(nil)); !slices.Equal(got, []string{"#1 unknown"}) {
		t.Fatalf("day 15: %v", got)
	}
	x.f.Failing = nil
	// Another working tree of the repository examines it, with the same
	// cache.
	other := t.TempDir()
	os.MkdirAll(filepath.Join(other, corpus.DirName), 0o755)
	corpustest.Write(t, other, "X-0000000000R2", examination("X-0000000000R2", "demo:S1", source.Revise(comment("c2", 20)), "X-0000000000R1"))
	x.f.Put("demo:S1", home, day(20), comment("c2", 20), "#1")
	w2 := *x.w
	w2.Corpus, w2.Now = corpus.Load(other), day(20)
	w2.Refresh(ctx, x.restart())
	if got := statuses(w2.Survey(nil)); len(got) != 0 {
		t.Fatalf("other tree: %v", got)
	}
	x.f.Put("demo:S1", home, day(30), comment("c2", 30), "#1")
	x.w.Now = day(30)
	r := x.w.Survey(x.refresh(t))
	if got := statuses(r); !slices.Equal(got, []string{"#1 deferred"}) || !r.Entries[0].DueAt.Equal(day(31)) {
		t.Fatalf("day 30: %v %+v", got, r.Entries)
	}
	x.f.Put("demo:S1", home, day(31), comment("c2", 31), "#1")
	x.w.Now = day(31)
	if got := statuses(x.w.Survey(x.refresh(t))); !slices.Equal(got, []string{"#1 pending"}) {
		t.Fatalf("day 31: %v", got)
	}
}

func TestAFailedAttemptLeavesWhatItAskedUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ op, why string }{
		{"revision", "connection reset"},
		{"describe", "could not be described"},
		{"read", "connection reset"},
	} {
		t.Run(tc.op, func(t *testing.T) {
			t.Parallel()
			x := setup(t, day(2), examination("X-0000000000R1", "demo:S1", source.Revise(items("v1"))))
			x.f.Put("demo:S1", home, day(1), items("v1"), "#1")
			x.f.Unlisted["demo:S1"] = true
			x.refresh(t)
			// The hint moves, so the read is asked for again.
			x.f.Put("demo:S1", home, day(2), items("v1"), "#1")
			x.f.Failing = map[string]error{tc.op: errors.New("connection reset")}
			x.w.Now = day(3)
			reads := x.f.Calls["read"]
			if _, p := x.w.Refresh(ctx, x.restart()); len(p) == 0 {
				t.Fatal("no problem told")
			}
			r := x.w.Survey(nil)
			if got := statuses(r); !slices.Equal(got, []string{"#1 unknown"}) || !strings.Contains(r.Entries[0].Reason, tc.why) {
				t.Fatalf("%v %+v", got, r.Entries)
			}
			if tc.op == "revision" && x.f.Calls["read"] != reads {
				t.Errorf("read what could not be observed")
			}
		})
	}
	t.Run("list", func(t *testing.T) {
		t.Parallel()
		x := setup(t, day(2))
		x.f.Put("demo:S1", home, day(1), items("v1"), "#1")
		x.refresh(t)
		x.f.Failing = map[string]error{"list": errors.New("rate limited")}
		x.f.Patterns = x.f.Patterns[:1]
		x.w.Now = day(3)
		x.w.Refresh(ctx, x.restart())
		if r := x.w.Survey(nil); !slices.ContainsFunc(r.Problems, func(p string) bool { return strings.Contains(p, "rate limited") }) {
			t.Fatalf("%v", r.Problems)
		}
		// What the kind was described as is kept whatever came after, so
		// the hooks search with the patterns the command did.
		if c, err := x.w.Store.Corpus(origin); err != nil || len(c.Descriptions["demo"].Patterns) != 1 {
			t.Errorf("%+v %v", c, err)
		}
	})
}

func TestAnObservationDoesNotUndoAFailedRead(t *testing.T) {
	t.Parallel()
	x := setup(t, day(2), examination("X-0000000000R1", "demo:S1", source.Revise(items("v1"))))
	x.f.Put("demo:S1", home, day(1), items("v1"), "#1")
	x.refresh(t)
	// A read fails, then a listing observes the source with the hint it
	// was read at.
	x.w.Store.UpdateObservations(sourcecache.Account{Kind: "demo", Name: "me"}, func(o *sourcecache.Observations) error {
		r := o.Sources["demo:S1"]
		o.FailRead("demo:S1", sourcecache.Failure{Reason: "timed out", Seq: o.Seq + 1})
		m := *r.Meta
		m.Seq = o.Seq + 2
		o.Observe(m)
		o.Seq += 2
		return nil
	})
	r := x.w.Survey(nil)
	if got := statuses(r); !slices.Equal(got, []string{"#1 unknown"}) || r.Entries[0].Reason != "timed out" {
		t.Fatalf("%v %+v", got, r.Entries)
	}
}

func TestAHintThatGoesBackIsAChange(t *testing.T) {
	t.Parallel()
	before := append(items("v1"), source.Item{ID: "c1", Text: "late", ChangedAt: day(5)})
	x := setup(t, day(6), examination("X-0000000000R1", "demo:S1", source.Revise(before)))
	x.f.Put("demo:S1", home, day(5), before, "#1")
	if got := statuses(x.w.Survey(x.refresh(t))); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	// The latest comment is deleted: the hint goes back to the body's.
	x.f.Put("demo:S1", home, day(0), items("v1"), "#1")
	x.w.Now = day(7)
	r := x.w.Survey(x.refresh(t))
	if len(r.Entries) != 1 || r.Entries[0].Need != source.Changed {
		t.Fatalf("%+v", r.Entries)
	}
}

func TestAReadAfterTheAccountChangedIsKeptAsTheNewAccounts(t *testing.T) {
	t.Parallel()
	v1 := source.Revise(items("v1"))
	x := setup(t, day(2), examination("X-0000000000R1", "demo:S1", v1))
	x.f.Put("demo:S1", home, day(1), items("v1"), "#1")
	x.refresh(t)
	me := sourcecache.Account{Kind: "demo", Name: "me"}
	before, _ := x.w.Store.Observations(me)
	// As work, the source is in a repository the corpus may not import.
	x.f.Account = "work"
	x.f.Put("demo:S1", foreign, day(1), items("v1"), "#1")
	if _, err := x.w.Read(ctx, x.restart(), "demo:S1", source.Known{}); !errors.Is(err, source.ErrNotAuthorized) {
		t.Fatal(err)
	}
	if after, _ := x.w.Store.Observations(me); after.Seq != before.Seq {
		t.Errorf("the read was kept as me's")
	}
	// What is read back is work's: the survey and the kept snapshot.
	r := x.w.Survey(nil)
	if r.Accounts["demo"] != "work" || !slices.Equal(statuses(r), []string{"#1 not authorized"}) {
		t.Errorf("%v %v", r.Accounts, statuses(r))
	}
	if _, _, err := x.w.Kept(x.a, "demo:S1", v1); !errors.Is(err, source.ErrNotAuthorized) {
		t.Errorf("served what me read: %v", err)
	}
}

func TestADescriptionACommandHadBeforeIsNotKeptOverOneAskedSince(t *testing.T) {
	t.Parallel()
	x := setup(t, day(2), examination("X-0000000000R1", "demo:S1", source.Revise(items("v1"))))
	x.f.Put("demo:S1", home, day(1), items("v1"), "#1")
	x.refresh(t)
	earlier := x.a
	// Another command, as work, finds the source moved out of the grants.
	x.f.Account = "work"
	x.f.Put("demo:S1", foreign, day(1), items("v1"), "#1")
	if _, err := x.w.Read(ctx, x.restart(), "demo:S1", source.Known{}); !errors.Is(err, source.ErrNotAuthorized) {
		t.Fatal(err)
	}
	// The first command goes on as me.
	x.w.Read(ctx, earlier, "demo:S1", source.Known{})
	if r := x.w.Survey(nil); r.Accounts["demo"] != "work" {
		t.Errorf("the description me had before was kept again: %v", r.Accounts)
	}
}

func TestAnEarlierObservationDoesNotUndoALaterOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		earlier, then string
		failing       map[string]error
		want          []string
	}{
		{"failed read", home, foreign, map[string]error{"read": errors.New("connection reset")}, []string{"#1 not authorized"}},
		{"refusal", foreign, home, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			x := setup(t, day(2), examination("X-0000000000R1", "demo:S1", source.Revise(items("v1"))))
			x.f.Put("demo:S1", tc.earlier, day(1), items("v1"), "#1")
			x.w.Refresh(ctx, x.a)
			o, _ := x.w.Store.Observations(sourcecache.Account{Kind: "demo", Name: "me"})
			earlier := o.Sources["demo:S1"].Meta.Observation
			// Another command observes it in another scope since.
			x.f.Put("demo:S1", tc.then, day(1), items("v1"), "#1")
			x.w.Now = day(3)
			x.w.Refresh(ctx, x.restart())
			// A read goes on from what was observed before that.
			x.f.Failing = tc.failing
			if _, err := x.w.Read(ctx, x.a, "demo:S1", source.Known{Observed: &earlier}); err == nil {
				t.Fatal("read")
			}
			if got := statuses(x.w.Survey(nil)); !slices.Equal(got, tc.want) {
				t.Errorf("%v", got)
			}
		})
	}
}

func TestASourceReferredToByItsIDIsFollowed(t *testing.T) {
	t.Parallel()
	x := setup(t, day(20), examination("X-0000000000R1", "demo:S1", source.Revise(items("v1"))))
	x.w.Corpus.Examinations["X-0000000000R1"].References = []string{"demo:S5"}
	x.f.Put("demo:S1", home, day(1), items("v1"), "#1")
	x.f.Put("demo:S5", lib, day(1), items("theirs"), "corp/lib#5")
	x.f.Unlisted["demo:S5"] = true
	x.refresh(t)
	if got := statuses(x.w.Survey(nil)); !slices.Equal(got, []string{"corp/lib#5 pending"}) {
		t.Fatalf("%v", got)
	}
}

func TestAResolutionThatFailedSinceIsNotFollowed(t *testing.T) {
	t.Parallel()
	x := setup(t, day(20))
	x.g["log --format=%B c1"] = "see corp/lib#5"
	x.f.Put("demo:S5", lib, day(1), items("theirs"), "demo:github.com/corp/lib#5")
	x.f.Unlisted["demo:S5"] = true
	x.refresh(t)
	if got := statuses(x.w.Survey(nil)); !slices.Equal(got, []string{"demo:github.com/corp/lib#5 pending"}) {
		t.Fatalf("%v", got)
	}
	x.f.Failing = map[string]error{"revision": errors.New("connection reset")}
	if _, err := x.w.Read(ctx, x.restart(), "demo:github.com/corp/lib#5", source.Known{}); err == nil {
		t.Fatal("read")
	}
	r := x.w.Survey(nil)
	if got := statuses(r); !slices.Equal(got, []string{"demo:github.com/corp/lib#5 unresolved"}) || !strings.Contains(r.Entries[0].Reason, "connection reset") {
		t.Fatalf("%v %+v", got, r.Entries)
	}
}

func TestALocatorOutsideTheGrantsIsNotAskedAboutWhereverItIsNamed(t *testing.T) {
	t.Parallel()
	x := setup(t, day(2), examination("X-0000000000R1", "demo:S1", source.Revise(items("v1"))))
	x.w.Corpus.Examinations["X-0000000000R1"].References = []string{"demo:github.com/corp/secret#7"}
	x.f.Put("demo:S1", home, day(1), items("v1"), "#1")
	x.refresh(t)
	if got := statuses(x.w.Survey(nil)); !slices.Equal(got, []string{"demo:github.com/corp/secret#7 not authorized"}) {
		t.Fatalf("%v", got)
	}
	for _, l := range []string{"demo:github.com/corp/secret#9", "demo:GITHUB.COM/corp/secret#9"} {
		if _, err := x.w.Read(ctx, x.restart(), l, source.Known{}); !errors.Is(err, source.ErrNotAuthorized) {
			t.Fatalf("%s: %v", l, err)
		}
	}
	if slices.ContainsFunc(x.f.Asked, func(ref string) bool { return strings.Contains(ref, "secret") }) {
		t.Errorf("asked about %v", x.f.Asked)
	}
}

func TestAnEarlierSurveyDoesNotEndANeedFoundSince(t *testing.T) {
	t.Parallel()
	x := setup(t, day(2), examination("X-0000000000R1", "demo:S1", source.Revise(items("v1"))))
	x.f.Put("demo:S1", home, day(1), items("v1"), "#1")
	x.refresh(t)
	// While a survey goes on from what it loaded, another command reads
	// the source changed and another survey finds the need.
	w := &intake.Work{Corpus: x.w.Corpus, Identity: origin, Config: x.w.Config, Policy: x.w.Policy, Store: x.w.Store, Now: day(3)}
	once := true
	w.Git = func(args ...string) (string, error) {
		if once {
			once = false
			x.f.Put("demo:S1", home, day(3), items("v2"), "#1")
			x.w.Now = day(3)
			x.w.Survey(x.refresh(t))
		}
		return x.g.run(args...)
	}
	w.Survey(nil)
	p, err := x.w.Store.Periods(origin)
	if _, ok := p.Since["demo:S1"][sourcecache.HeadsKey([]string{"X-0000000000R1"})]; err != nil || !ok {
		t.Errorf("the need was ended: %+v %v", p, err)
	}
}

func TestAReferenceOutsideTheGrantsIsNotAskedAboutNorFollowed(t *testing.T) {
	t.Parallel()
	x := setup(t, day(1))
	x.g["log --format=%B c1"] = "after corp/secret#4"
	x.grant(home, lib, foreign)
	// What corp/secret#4 names was moved to the origin, outside any listing.
	x.f.Put("demo:S4", home, day(0), items("moved"), "demo:github.com/corp/secret#4")
	x.f.Unlisted["demo:S4"] = true
	x.refresh(t)
	x.grant(home, lib)
	if got := statuses(x.w.Survey(nil)); !slices.Equal(got, []string{"demo:github.com/corp/secret#4 not authorized"}) {
		t.Errorf("a resolution was followed out of the grants: %v", got)
	}
	asked, reads := x.f.Calls["revision"], x.f.Calls["read"]
	if _, err := x.w.Read(ctx, x.restart(), "demo:github.com/corp/secret#4", source.Known{}); !errors.Is(err, source.ErrNotAuthorized) {
		t.Fatalf("%v", err)
	}
	if x.f.Calls["revision"] != asked || x.f.Calls["read"] != reads {
		t.Errorf("asked the adapter about a reference outside the grants")
	}
}

func TestASourceOfAKindGrantedNothingIsNotAuthorized(t *testing.T) {
	t.Parallel()
	x := setup(t, day(2), examination("X-0000000000R1", "demo:S1", source.Revise(items("v1"))))
	x.grant()
	r := x.w.Survey(nil)
	if got := statuses(r); !slices.Equal(got, []string{"demo:S1 not authorized"}) || !strings.Contains(r.Entries[0].Reason, "grants this corpus nothing of demo") {
		t.Fatalf("%v %+v", got, r.Entries)
	}
}

func TestARewrittenBranchDropsWhatOnlyItsOldCommitsNamed(t *testing.T) {
	t.Parallel()
	x := setup(t, day(1))
	x.g["log --format=%B c1"] = "Fixes #3"
	if got := statuses(x.w.Survey(x.refresh(t))); !slices.Equal(got, []string{"demo:github.com/me/app#3 unresolved"}) {
		t.Fatalf("%v", got)
	}
	x.g["rev-parse --verify --quiet "+intake.Canonical] = "c2"
	x.g["log --format=%B c2"] = "Rewritten"
	if got := statuses(x.w.Survey(x.refresh(t))); len(got) != 0 {
		t.Fatalf("%v", got)
	}
}

func TestAGrantFindsWhatWasNotPermittedBefore(t *testing.T) {
	t.Parallel()
	x := setup(t, day(10))
	x.grant(home)
	x.f.Put("demo:S9", "demo:github.com/corp/tools", day(1), items("x"), "corp/tools#9")
	if got := statuses(x.w.Survey(x.refresh(t))); len(got) != 0 {
		t.Fatalf("%v", got)
	}
	x.grant(home, "demo:github.com/corp/*")
	if got := statuses(x.w.Survey(x.refresh(t))); !slices.Equal(got, []string{"corp/tools#9 pending"}) {
		t.Fatalf("%v", got)
	}
	if !slices.Contains(x.f.Scopes, "demo:github.com/corp/*") {
		t.Errorf("listed for %v", x.f.Scopes)
	}
}

func TestAMovedSourceIsNotTakenAsExamined(t *testing.T) {
	t.Parallel()
	x := setup(t, day(2), examination("X-0000000000R1", "demo:S1", source.Revise(items("v1"))))
	x.f.Put("demo:S1", home, day(1), items("v1"), "#1")
	x.refresh(t)
	reads := x.f.Calls["read"]
	x.f.Put("demo:S1", foreign, day(1), items("v1"), "#1")
	x.refresh(t)
	if got := statuses(x.w.Survey(nil)); !slices.Equal(got, []string{"#1 not authorized"}) {
		t.Fatalf("%v", got)
	}
	if x.f.Calls["read"] != reads {
		t.Error("a source moved out of the permitted scopes was read")
	}
}

func TestAKindNothingIsGrantedOfIsNotRun(t *testing.T) {
	t.Parallel()
	x := setup(t, day(10))
	x.grant()
	_, p := x.w.Refresh(ctx, x.a)
	if len(x.f.Calls) != 0 {
		t.Fatalf("the adapter was run: %v", x.f.Calls)
	}
	if r := x.w.Survey(nil); len(r.Problems) != 1 || !strings.Contains(r.Problems[0], "grants this corpus nothing of demo") {
		t.Fatalf("%v %v", r.Problems, p)
	}
}

func TestAReferenceToWhatMayNotBeImportedIsNotAskedForAgain(t *testing.T) {
	t.Parallel()
	x := setup(t, day(20), examination("X-0000000000R1", "demo:S1", source.Revise(items("v1"))))
	x.w.Corpus.Examinations["X-0000000000R1"].References = []string{"demo:github.com/corp/secret#7"}
	x.f.Put("demo:S1", home, day(1), items("v1"), "#1")
	x.f.Put("demo:S7", foreign, day(1), items("theirs"), "demo:github.com/corp/secret#7")
	x.f.Unlisted["demo:S7"] = true
	x.refresh(t)
	if got := statuses(x.w.Survey(nil)); !slices.Equal(got, []string{"demo:github.com/corp/secret#7 not authorized"}) {
		t.Fatalf("%v", got)
	}
	asked, reads := len(x.f.Asked), x.f.Calls["read"]
	x.refresh(t)
	for _, ref := range x.f.Asked[asked:] {
		if ref != "demo:S1" {
			t.Errorf("%s was asked for again under the same policy", ref)
		}
	}
	if x.f.Calls["read"] != reads {
		t.Errorf("read again: %v", x.f.Calls)
	}
	x.grant(home, lib, foreign)
	x.refresh(t)
	if got := statuses(x.w.Survey(nil)); !slices.Equal(got, []string{"demo:github.com/corp/secret#7 pending"}) {
		t.Fatalf("after a grant: %v", got)
	}
}

func TestADeletionIsFoundWhenTheSourceIsReadAgain(t *testing.T) {
	t.Parallel()
	two := append(items("decided"), source.Item{ID: "c1", Text: "a later thought", ChangedAt: day(1)})
	x := setup(t, day(2), examination("X-0000000000R1", "demo:S1", source.Revise(two)))
	x.f.Put("demo:S1", home, day(1), two, "#1")
	x.refresh(t)
	// The comment is deleted; nothing the listing says changes.
	x.f.Put("demo:S1", home, day(1), items("decided"), "#1")
	x.w.Now = day(3)
	if got := statuses(x.w.Survey(x.refresh(t))); len(got) != 0 {
		t.Fatalf("read again before its time: %v", got)
	}
	x.w.Now = day(2).Add(intake.Recheck)
	r := x.w.Survey(x.refresh(t))
	if got := statuses(r); !slices.Equal(got, []string{"#1 deferred"}) || r.Entries[0].Need != source.Changed {
		t.Fatalf("%v %+v", got, r.Entries)
	}
	// The time it was found changed stands in for when it changed.
	if want := x.w.Now.Add(7 * 24 * time.Hour); !r.Entries[0].DueAt.Equal(want) {
		t.Errorf("due %s, want %s", r.Entries[0].DueAt, want)
	}
}

func TestASurveySaysWhatItCouldNotSee(t *testing.T) {
	t.Parallel()
	x := setup(t, day(10))
	if r := x.w.Survey(nil); !slices.Equal(r.Problems, []string{"demo has never been listed"}) {
		t.Fatalf("%v", r.Problems)
	}
	x.refresh(t)
	x.w.Now = day(12)
	if r := x.w.Survey(nil); len(r.Problems) != 1 || !strings.Contains(r.Problems[0], "last listed completely on 2026-12-11") {
		t.Fatalf("%v", r.Problems)
	}
	x.f.Unavailable = true
	if _, p := x.w.Refresh(ctx, x.a); len(p) == 0 {
		t.Fatal("an adapter that cannot observe made the answer complete")
	}
	if r := x.w.Survey(nil); len(r.Problems) != 1 {
		t.Fatalf("a failed attempt silenced the reminder: %v", r.Problems)
	}
	x.f.Unavailable = false
	x.grant(home)
	if r := x.w.Survey(nil); !slices.ContainsFunc(r.Problems, func(p string) bool { return strings.Contains(p, "imports.yaml changed") }) {
		t.Fatalf("a changed policy went unsaid: %v", r.Problems)
	}
}

func TestCurrentWorkIsSearchedForWholeReferences(t *testing.T) {
	t.Parallel()
	x := setup(t, day(10))
	dir := t.TempDir()
	// Files git diff knows hold text already on the canonical branch: only
	// the lines it adds count. Every other dirty file is untracked and
	// counts whole.
	tracked := []string{"a.css", "moved.md", "my doc.md", "odd\tname.md"}
	for i, f := range tracked {
		os.WriteFile(filepath.Join(dir, f), []byte(fmt.Sprintf("old text names corp/lib#9%d\n", i)), 0o644)
	}
	os.WriteFile(filepath.Join(dir, "new.md"), []byte("Follows corp/lib#9, colour #444\n"), 0o644)
	x.g["log --format=%B c1..HEAD"] = "Fix the colours, see #7"
	x.g["-c core.quotePath=false diff -U0 --no-color --no-ext-diff c1"] = "diff --git a/a.css b/a.css\n--- a/a.css\n+++ b/a.css\n@@ -1 +1,2 @@\n+  color: #333;\n+/* see corp/lib#8 */\n" +
		"diff --git a/old.md b/moved.md\nsimilarity index 100%\nrename from old.md\nrename to moved.md\n" +
		"diff --git a/my doc.md b/my doc.md\nold mode 100644\nnew mode 100755\n" +
		"diff --git \"a/odd\\tname.md\" \"b/odd\\tname.md\"\nBinary files differ\n"
	x.w.Dirty = func() (string, []string, []string, error) { return dir, append(tracked, "new.md"), nil, nil }
	refs, err := x.w.CurrentWork(map[string]source.Description{"demo": {Patterns: x.f.Patterns}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range refs {
		got = append(got, r.Locator)
	}
	if want := []string{"demo:github.com/me/app#7", "demo:github.com/corp/lib#8", "demo:github.com/corp/lib#9"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	x.w.Dirty = func() (string, []string, []string, error) { return dir, nil, []string{"vendor/"}, nil }
	if _, err := x.w.CurrentWork(map[string]source.Description{"demo": {Patterns: x.f.Patterns}}); err == nil {
		t.Error("a working tree read in part made the answer complete")
	}
}

func TestScanSearchesOnlyWhatItHasNotWithThesePatterns(t *testing.T) {
	t.Parallel()
	x := setup(t, day(10))
	d := map[string]source.Description{"demo": {Patterns: x.f.Patterns[:1]}}
	x.g["log --format=%B c1"] = "#1 and corp/lib#5"
	if err := x.w.Scan(0, d); err != nil {
		t.Fatal(err)
	}
	x.g["rev-parse --verify --quiet "+intake.Canonical] = "c3"
	x.g["merge-base --is-ancestor c1 c3"] = ""
	x.g["rev-list --count c1..c3"] = "5"
	if err := x.w.Scan(2, d); !errors.Is(err, intake.ErrTooMuchHistory) {
		t.Fatalf("err %v", err)
	}
	x.g["log --format=%B c1..c3"] = "#2"
	if err := x.w.Scan(10, d); err != nil {
		t.Fatal(err)
	}
	sc, _ := x.w.Store.Scan(origin, "/repo/.git")
	if len(sc.Found) != 2 || sc.Tip != "c3" {
		t.Fatalf("%+v", sc)
	}
	// Another pattern, as an adapter added or updated: the whole branch is
	// searched again, so corp/lib#5, in a commit already searched, is found.
	d["demo"] = source.Description{Patterns: x.f.Patterns}
	x.g["log --format=%B c3"] = "#1 and corp/lib#5\n#2"
	x.g["rev-list --count c3"] = "3"
	if err := x.w.Scan(10, d); err != nil {
		t.Fatal(err)
	}
	sc, _ = x.w.Store.Scan(origin, "/repo/.git")
	if _, ok := sc.Found["demo:github.com/corp/lib#5"]; !ok {
		t.Fatalf("%+v", sc.Found)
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
