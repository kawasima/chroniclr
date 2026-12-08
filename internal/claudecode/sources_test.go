package claudecode

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/intake"
	"github.com/kawasima/chroniclr/internal/render"
	"github.com/kawasima/chroniclr/internal/session"
	"github.com/kawasima/chroniclr/internal/source"
	"github.com/kawasima/chroniclr/internal/sourcecache"
	"github.com/kawasima/chroniclr/internal/worktree"
)

func TestTheNoticesTellWhatTheSurveyFound(t *testing.T) {
	t.Parallel()
	root := "/repo"
	inv := render.NewInvocation(root, root, false)
	r := &intake.Report{
		Accounts: map[string]string{"demo": "me"},
		Problems: []string{"demo has never been listed"},
		Entries: []intake.Entry{
			{Kind: "demo", Locator: "demo:x#3", Status: intake.Unresolved, Current: true, Reason: "not observed yet"},
			{Kind: "demo", Locator: "demo:corp/secret#4", Status: intake.NotAuthorized, Current: true, Reason: "imports.yaml grants nothing"},
			{Kind: "demo", Locator: "demo:x#5", Status: intake.Deferred, Current: true},
			{Kind: "demo", Locator: "demo:x#6", Status: intake.Due},
		},
	}
	n := newNotice()
	appendSources(n, root, r, inv)
	for _, want := range []string{"observed demo as me", "1 pending", "1 unresolved", "1 deferred", "1 not authorized", "demo has never been listed", "sources pending"} {
		if !strings.Contains(n.String(), want) {
			t.Errorf("no %q at the start of a session:\n%s", want, n)
		}
	}
	var ctx session.Context
	n = newNotice()
	appendCurrentSources(n, &ctx, root, r, inv)
	got := n.String()
	for _, want := range []string{"need examining", "demo:x#3: unresolved", "may not import", "demo:corp/secret#4: not authorized", "Do not read them"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q at the end of a turn:\n%s", want, got)
		}
	}
	// A deferred source and one the work does not name are left to the
	// session's start.
	if strings.Contains(got, "#5") || strings.Contains(got, "#6") {
		t.Errorf("told more than current work needs:\n%s", got)
	}
	n = newNotice()
	if appendCurrentSources(n, &ctx, root, r, inv); n.String() != "" {
		t.Errorf("told again:\n%s", n)
	}
}

// TestAHookSurveysWithoutRunningAnAdapter sets up a corpus using the demo
// kind, whose adapter on PATH would leave a mark if run, and a commit on
// the branch that refers to #3 and to corp/secret#4.
func TestAHookSurveysWithoutRunningAnAdapter(t *testing.T) {
	root := gitFixture(t)
	git(t, root, "update-ref", "refs/remotes/origin/HEAD", "HEAD")
	git(t, root, "commit", "-q", "--allow-empty", "-m", "Fixes #3, after corp/secret#4")
	write(t, root, filepath.Join(corpus.DirName, corpus.ConfigFile), "schemaVersion: 1\nsources:\n  demo: {}\n")
	bin := t.TempDir()
	mark := filepath.Join(bin, "ran")
	write(t, bin, "chroniclr-source-demo", "#!/bin/sh\ntouch "+mark+"\n")
	os.Chmod(filepath.Join(bin, "chroniclr-source-demo"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	config := t.TempDir()
	write(t, config, "imports.yaml", "imports:\n  - into: example.com/me/hooked\n    from: [demo:example.com/me/hooked]\n")
	t.Setenv("CHRONICLR_CONFIG_DIR", config)
	// What git remote add would write, without running git.
	f, err := os.OpenFile(filepath.Join(root, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("[remote \"origin\"]\n\turl = https://example.com/me/hooked.git\n")
	f.Close()
	store, err := sourcecache.Open()
	if err != nil {
		t.Fatal(err)
	}
	store.UpdateCorpus("example.com/me/hooked", func(c *sourcecache.Corpus) error {
		c.Descriptions["demo"] = source.Description{Patterns: []source.Pattern{
			{Regexp: `(?:^|[^\w/])#([0-9]+)`, Locator: "demo:${origin}#$1", Scope: "demo:${origin}"},
			{Regexp: `\b([\w.-]+/[\w.-]+)#([0-9]+)`, Locator: "demo:${host}/$1#$2", Scope: "demo:${host}/$1"}}}
		return nil
	})

	// The hook has observed the tree: a file not yet added names me/hooked#7.
	write(t, root, "notes.md", "see me/hooked#7\n")
	r := survey(corpus.Load(root), &worktree.Snapshot{Top: root, Dirty: map[string]worktree.File{"notes.md": {}}})
	var got []string
	for _, e := range r.Entries {
		got = append(got, e.Name()+" "+string(e.Status))
	}
	if want := []string{"demo:example.com/me/hooked#3 unresolved", "demo:example.com/me/hooked#7 unresolved", "demo:example.com/corp/secret#4 not authorized"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if !slices.Contains(r.Problems, "demo has never been listed") {
		t.Errorf("%v", r.Problems)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("a hook ran the adapter")
	}
}

func TestACorpusWithoutSourcesIsNotSurveyed(t *testing.T) {
	root := canonicalTemp(t)
	writeFixture(t, root)
	// Even an unreadable imports.yaml does not reach a corpus that uses no
	// source.
	t.Setenv("CHRONICLR_CONFIG_DIR", "relative")
	if r := survey(corpus.Load(root), nil); r != nil {
		t.Fatalf("%+v", r)
	}
}
