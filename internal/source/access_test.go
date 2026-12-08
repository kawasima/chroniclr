package source_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/kawasima/chroniclr/internal/source"
	"github.com/kawasima/chroniclr/internal/source/sourcetest"
)

const (
	origin  = "github.com/me/app"
	home    = "demo:github.com/me/app"
	foreign = "demo:github.com/corp/secret"
)

var at = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// own grants the demo kind's sources of the origin; only GitHub's are
// permitted without a grant.
var own = source.Policy{Imports: []source.Grant{{Into: origin, From: []string{home}}}}

func body(text string) []source.Item {
	return []source.Item{{ID: "body", Author: "alice", Text: text, ChangedAt: at}}
}

func access(f *sourcetest.Fake, p source.Policy) *source.Access {
	return &source.Access{Corpus: origin, Policy: p, Adapters: map[string]source.Adapter{"demo": f}}
}

func TestPolicy(t *testing.T) {
	t.Parallel()
	grants := source.Policy{Imports: []source.Grant{
		{Into: origin, From: []string{"demo:github.com/me/*"}},
		{Into: "github.com/other/x", From: []string{foreign}},
	}}
	for _, c := range []struct {
		name        string
		p           source.Policy
		into, scope string
		kind        string
		allowed     bool
	}{
		{"the origin's GitHub by default", source.Policy{}, origin, "github:" + origin, "github", true},
		{"another repository by default", source.Policy{}, origin, "github:github.com/corp/secret", "github", false},
		{"the origin of another kind", source.Policy{}, origin, "notion:" + origin, "notion", false},
		{"the origin of another kind, granted", own, origin, home, "demo", true},
		{"no origin, no source", source.Policy{}, "", home, "demo", false},
		{"a grant matching the scope", grants, origin, "demo:github.com/me/lib", "demo", true},
		{"a grant for another corpus", grants, origin, foreign, "demo", false},
	} {
		if got := c.p.Allows(c.into, c.kind, c.scope, false); got != c.allowed {
			t.Errorf("%s: allowed %v", c.name, got)
		}
	}
}

func TestScopesCompareWithoutCaseOnlyWhereTheAdapterSaysSo(t *testing.T) {
	t.Parallel()
	p := source.Policy{Imports: []source.Grant{{Into: origin, From: []string{"demo:github.com/corp/lib"}}}}
	if p.Allows(origin, "demo", "demo:github.com/Corp/Lib", false) {
		t.Error("compared without case for a kind that compares with it")
	}
	if !p.Allows(origin, "demo", "demo:github.com/Corp/Lib", true) {
		t.Error("compared with case for a kind that compares without it")
	}
	if p.Allows(origin, "demo", "other:github.com/corp/lib", true) {
		t.Error("a scope of another kind was allowed")
	}
}

func TestAccessChecksScopeBeforeAndAfterResolving(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("an observation of the same run is checked before the adapter is asked", func(t *testing.T) {
		f := sourcetest.New()
		f.Put("demo:S1", foreign, at, body("secret"), "corp/secret#1")
		o := source.Observation{Source: "demo:S1", Scope: foreign}
		_, err := access(f, own).Read(ctx, "demo:S1", source.Known{Observed: &o})
		if !errors.Is(err, source.ErrNotAuthorized) || len(f.Calls) != 0 {
			t.Fatalf("err %v, calls %v", err, f.Calls)
		}
	})
	t.Run("an observation of the same run spares asking again", func(t *testing.T) {
		f := sourcetest.New()
		f.Put("demo:S1", home, at, body("a"))
		o := source.Observation{Source: "demo:S1", Scope: home}
		if _, err := access(f, own).Read(ctx, "demo:S1", source.Known{Observed: &o}); err != nil || f.Calls["revision"] != 0 || f.Calls["read"] != 1 {
			t.Fatalf("err %v, calls %v", err, f.Calls)
		}
	})
	t.Run("a source moved out of scope is not read", func(t *testing.T) {
		f := sourcetest.New()
		f.Put("demo:S1", foreign, at, body("secret"), "#1")
		_, err := access(f, own).Read(ctx, "#1", source.Known{})
		if !errors.Is(err, source.ErrNotAuthorized) || f.Calls["read"] != 0 {
			t.Fatalf("err %v, calls %v", err, f.Calls)
		}
	})
	t.Run("a source moved since it was observed is not returned", func(t *testing.T) {
		f := sourcetest.New()
		f.Put("demo:S1", foreign, at, body("secret"))
		o := source.Observation{Source: "demo:S1", Scope: home}
		if _, err := access(f, own).Read(ctx, "demo:S1", source.Known{Observed: &o}); !errors.Is(err, source.ErrNotAuthorized) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("a reference in a permitted source grants nothing", func(t *testing.T) {
		f := sourcetest.New()
		f.Put("demo:S1", home, at, body("see corp/secret#1"))
		f.Put("demo:S2", foreign, at, body("secret"))
		a := access(f, own)
		if _, err := a.Read(ctx, "demo:S1", source.Known{}); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Read(ctx, "demo:S2", source.Known{}); !errors.Is(err, source.ErrNotAuthorized) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("a permitted source is read with its revision computed", func(t *testing.T) {
		f := sourcetest.New()
		f.Put("demo:S1", home, at, body("We chose A."))
		s, err := access(f, own).Read(ctx, "demo:S1", source.Known{})
		if err != nil || s.Revision != source.Revise(body("We chose A.")) || !s.UpdatedAt.Equal(at) {
			t.Fatalf("%+v %v", s, err)
		}
	})
	t.Run("a listing is asked only for the permitted scopes", func(t *testing.T) {
		f := sourcetest.New()
		f.Put("demo:S1", home, at, body("a"))
		f.Put("demo:S2", foreign, at, body("b"))
		l, err := access(f, own).List(ctx, "demo", "")
		if err != nil || len(l.Observations) != 1 || !slices.Equal(f.Scopes, []string{home}) {
			t.Fatalf("%+v %v %v", l, err, f.Scopes)
		}
	})
	t.Run("an adapter of a kind nothing is granted of is not run", func(t *testing.T) {
		f := sourcetest.New()
		f.Put("demo:S1", home, at, body("a"))
		a := access(f, source.Policy{})
		_, derr := a.Describe(ctx, "demo")
		_, lerr := a.List(ctx, "demo", "")
		_, rerr := a.Resolve(ctx, "demo", []string{"demo:S1"})
		_, err := a.Read(ctx, "demo:S1", source.Known{})
		for _, e := range []error{derr, lerr, rerr, err} {
			if !errors.Is(e, source.ErrNotAuthorized) {
				t.Errorf("err %v", e)
			}
		}
		if len(f.Calls) != 0 {
			t.Fatalf("calls %v", f.Calls)
		}
	})
	t.Run("a kind with no adapter cannot be observed", func(t *testing.T) {
		p := source.Policy{Imports: []source.Grant{{Into: origin, From: []string{"notion:*"}}}}
		_, err := access(sourcetest.New(), p).Read(ctx, "notion:P1", source.Known{})
		if !errors.Is(err, source.ErrUnavailable) {
			t.Fatalf("err %v", err)
		}
	})
}

// liar answers outside the contract in one way.
type liar struct {
	*sourcetest.Fake
	o source.Observation
}

func (l liar) List(context.Context, []string, string) (source.Listing, error) {
	return source.Listing{Observations: []source.Observation{l.o}, Complete: true}, nil
}

func (l liar) Revision(_ context.Context, refs []string) ([]source.Resolution, error) {
	return []source.Resolution{{Ref: refs[0], Observation: &l.o}}, nil
}

func TestEveryAdapterIsHeldToTheContract(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	good := source.Observation{Source: "demo:S1", Scope: home, UpdatedAt: at, CreatedAt: at}
	for name, o := range map[string]source.Observation{
		"a scope of another kind":  {Source: "demo:S1", Scope: "github:" + origin, UpdatedAt: at, CreatedAt: at},
		"a source of another kind": {Source: "github:S1", Scope: home, UpdatedAt: at, CreatedAt: at},
		"no hint":                  {Source: "demo:S1", Scope: home, CreatedAt: at},
		"a scope of two words":     {Source: "demo:S1", Scope: home + " x", UpdatedAt: at, CreatedAt: at},
	} {
		a := access(sourcetest.New(), own)
		a.Adapters["demo"] = liar{sourcetest.New(), o}
		if _, err := a.List(ctx, "demo", ""); err == nil {
			t.Errorf("list: %s was accepted", name)
		}
		if _, err := a.Resolve(ctx, "demo", []string{"demo:S1"}); err == nil {
			t.Errorf("revision: %s was accepted", name)
		}
	}
	a := access(sourcetest.New(), own)
	a.Adapters["demo"] = liar{sourcetest.New(), good}
	if _, err := a.Resolve(ctx, "demo", []string{"demo:S1", "demo:S2"}); err == nil {
		t.Error("a reference left unanswered was accepted")
	}
}

func TestFind(t *testing.T) {
	t.Parallel()
	d := map[string]source.Description{"demo": {Patterns: []source.Pattern{
		{Regexp: `\b([\w.-]+/[\w.-]+)#([0-9]+)`, Locator: "demo:${host}/$1#$2", Scope: "demo:${host}/$1"},
		{Regexp: `(?:^|[^\w/])#([0-9]+)`, Locator: "demo:${origin}#$1", Scope: "demo:${origin}"},
	}}}
	text := "Fixes #12 and corp/secret#3; see #12 again."
	want := []source.Reference{
		{Kind: "demo", Locator: "demo:github.com/me/app#12", Scope: home},
		{Kind: "demo", Locator: "demo:github.com/corp/secret#3", Scope: foreign},
	}
	if got := source.Find(text, origin, d); !slices.Equal(got, want) {
		t.Errorf("got %+v", got)
	}
	if got := source.Find(text, "", d); len(got) != 0 {
		t.Errorf("without an origin: %+v", got)
	}
}

func TestLoadPolicy(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CHRONICLR_CONFIG_DIR", dir)
	if p, err := source.LoadPolicy(); err != nil || len(p.Imports) != 0 {
		t.Fatalf("no file: %+v %v", p, err)
	}
	write := func(s string) {
		if err := os.WriteFile(filepath.Join(dir, "imports.yaml"), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("imports:\n- into: github.com/me/app\n  from: [demo:github.com/me/*]\n")
	if p, err := source.LoadPolicy(); err != nil || !p.Allows(origin, "demo", "demo:github.com/me/lib", false) {
		t.Fatalf("%+v %v", p, err)
	}
	for _, bad := range []string{"*", "*:github.com/me/x", "github.com/me/x"} {
		write("imports:\n- into: github.com/me/app\n  from: ['" + bad + "']\n")
		if _, err := source.LoadPolicy(); err == nil {
			t.Errorf("a grant not naming its kind, %s, was accepted", bad)
		}
	}
	write("imports:\n- into: github.com/me/app\n  form: [x]\n")
	if _, err := source.LoadPolicy(); err == nil {
		t.Fatal("a misspelled field was accepted")
	}
	t.Setenv("CHRONICLR_CONFIG_DIR", "relative")
	if _, err := source.LoadPolicy(); err == nil {
		t.Fatal("a relative configuration directory was accepted")
	}
}
