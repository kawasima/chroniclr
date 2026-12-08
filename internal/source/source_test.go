package source

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The test binary stands in for an external adapter when
// CHRONICLR_TEST_ADAPTER says how it should answer.
func TestMain(m *testing.M) {
	if mode := os.Getenv("CHRONICLR_TEST_ADAPTER"); mode != "" {
		os.Exit(adapterMain(mode, os.Args[len(os.Args)-1]))
	}
	os.Exit(m.Run())
}

func adapterMain(mode, op string) int {
	io.ReadAll(os.Stdin)
	switch mode {
	case "good":
		switch op {
		case "describe":
			fmt.Print(`{"protocol":1,"account":"me","patterns":[{"regexp":"#([0-9]+)","locator":"demo:$1","scope":"demo:${origin}"}]}`)
		case "read":
			fmt.Print(`{"source":"demo:1","scope":"demo:repo","changedAt":"2026-12-01T00:00:00Z","items":[{"id":"body","text":"We chose A.","changedAt":"2026-12-01T00:00:00Z"}]}`)
		case "revision":
			fmt.Print(`{"source":"demo:1","scope":"demo:repo","changedAt":"2026-12-01T00:00:00Z"}`)
		case "list":
			fmt.Print(`{"observations":[{"source":"demo:1","scope":"demo:repo","changedAt":"2026-12-01T00:00:00Z"}],"next":"1","complete":true}`)
		}
	case "unknown-field":
		fmt.Print(`{"protocol":1,"extra":true}`)
	case "two-values":
		fmt.Print(`{"protocol":1}{"protocol":1}`)
	case "spaced-source":
		fmt.Print(`{"source":"demo 1","scope":"demo:repo","changedAt":"2026-12-01T00:00:00Z"}`)
	case "old-protocol":
		fmt.Print(`{"protocol":0}`)
	case "repeated-item":
		fmt.Print(`{"source":"demo:1","scope":"demo:repo","changedAt":"2026-12-01T00:00:00Z","items":[{"id":"a","text":"x","changedAt":"2026-12-01T00:00:00Z"},{"id":"a","text":"y","changedAt":"2026-12-01T00:00:00Z"}]}`)
	case "flood":
		chunk := strings.Repeat("x", 1<<20)
		for range 9 {
			fmt.Print(chunk)
		}
	case "fail":
		fmt.Fprint(os.Stderr, "not logged in")
		return 3
	}
	return 0
}

func external(t *testing.T, mode string) *External {
	t.Setenv("CHRONICLR_TEST_ADAPTER", mode)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return &External{Kind: "demo", Path: exe}
}

func TestAnExternalAdapterAnswersWithinTheContract(t *testing.T) {
	ctx := context.Background()
	e := external(t, "good")
	if d, err := e.Describe(ctx); err != nil || d.Account != "me" || len(d.Patterns) != 1 {
		t.Fatalf("describe: %+v %v", d, err)
	}
	if s, err := e.Read(ctx, "demo:1"); err != nil || len(s.Items) != 1 {
		t.Fatalf("read: %+v %v", s, err)
	}
	if o, err := e.Revision(ctx, "#1"); err != nil || o.Source != "demo:1" {
		t.Fatalf("revision: %+v %v", o, err)
	}
	if l, err := e.List(ctx, ""); err != nil || !l.Complete || len(l.Observations) != 1 {
		t.Fatalf("list: %+v %v", l, err)
	}
}

func TestAnExternalAdapterOutsideTheContractIsRefused(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		mode, op, want string
	}{
		{"unknown-field", "describe", "invalid JSON"},
		{"two-values", "describe", "more than one JSON value"},
		{"old-protocol", "describe", "protocol 0"},
		{"spaced-source", "revision", "not one word"},
		{"repeated-item", "read", "repeated ID"},
		{"flood", "describe", "more than"},
		{"fail", "describe", "not logged in"},
	} {
		t.Run(c.mode, func(t *testing.T) {
			e := external(t, c.mode)
			var err error
			switch c.op {
			case "describe":
				_, err = e.Describe(ctx)
			case "revision":
				_, err = e.Revision(ctx, "demo:1")
			case "read":
				_, err = e.Read(ctx, "demo:1")
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
		})
	}
}

func TestFindExternal(t *testing.T) {
	dir := t.TempDir()
	name := "chroniclr-source-demo"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if e, err := FindExternal("demo"); err != nil || e.Path != filepath.Join(dir, name) {
		t.Fatalf("found %+v, %v", e, err)
	}
	if _, err := FindExternal("other"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a missing adapter: %v", err)
	}
	for _, k := range []string{"../demo", "Demo", "demo/x", "", "de mo"} {
		if _, err := FindExternal(k); err == nil || errors.Is(err, ErrUnavailable) {
			t.Errorf("kind %q: %v", k, err)
		}
	}
	// An adapter found only through a relative entry of PATH is not run.
	t.Chdir(dir)
	t.Setenv("PATH", ".")
	if _, err := FindExternal("demo"); err == nil {
		t.Fatal("ran an adapter from the working directory")
	}
}

func TestRevise(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := Item{ID: "body", Author: "alice", Text: "We chose A.", URL: "https://x/1", ChangedAt: at}
	b := Item{ID: "c1", Author: "bob", Text: "Agreed.", ChangedAt: at}
	base := Revise([]Item{a, b})
	if Revise([]Item{b, a}) != base {
		t.Error("the order of items changed the revision")
	}
	moved, later := a, a
	moved.URL, later.ChangedAt = "https://y/1", at.Add(time.Hour)
	if Revise([]Item{moved, b}) != base || Revise([]Item{later, b}) != base {
		t.Error("a URL or a time changed the revision")
	}
	edited, other := a, a
	edited.Text, other.Author = "We chose B.", "carol"
	for _, items := range [][]Item{{edited, b}, {other, b}, {a}, {a, b, {ID: "c2", Text: "Late."}}} {
		if Revise(items) == base {
			t.Errorf("%+v kept the revision", items)
		}
	}
	if !strings.HasPrefix(base, "sha256:") {
		t.Errorf("revision %q", base)
	}
}

func TestAnAdapterLeavingAProcessBehindDoesNotHoldTheCall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the adapter here is a shell script")
	}
	defer func(d time.Duration) { waitDelay = d }(waitDelay)
	waitDelay = 50 * time.Millisecond
	script := filepath.Join(t.TempDir(), "chroniclr-source-demo")
	// The child keeps stdout open long after the adapter is killed.
	os.WriteFile(script, []byte("#!/bin/sh\nsleep 30 &\nsleep 30\n"), 0o755)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := (&External{Kind: "demo", Path: script}).Describe(ctx); err == nil {
		t.Fatal("no error")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("the call took %s", d)
	}
}
