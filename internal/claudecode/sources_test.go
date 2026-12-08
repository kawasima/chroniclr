package claudecode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/render"
	"github.com/kawasima/chroniclr/internal/session"
	"github.com/kawasima/chroniclr/internal/source"
	"github.com/kawasima/chroniclr/internal/sourcecache"
)

// TestHooksTellOfSourcesWithoutRunningAnAdapter sets up a corpus using the
// demo kind, whose adapter on PATH would leave a mark if run, and a commit
// on the branch that refers to #3.
func TestHooksTellOfSourcesWithoutRunningAnAdapter(t *testing.T) {
	root := gitFixture(t)
	git(t, root, "remote", "add", "origin", "https://example.com/me/hooked.git")
	git(t, root, "update-ref", "refs/remotes/origin/HEAD", "HEAD")
	write(t, root, filepath.Join(corpus.DirName, corpus.ConfigFile), "schemaVersion: 1\nsources:\n  demo: {}\n")
	write(t, root, "src/ast/Node.java", "class Y {}\n")
	git(t, root, "commit", "-qam", "Fixes #3, after corp/secret#4")

	bin := t.TempDir()
	mark := filepath.Join(bin, "ran")
	write(t, bin, "chroniclr-source-demo", "#!/bin/sh\ntouch "+mark+"\n")
	os.Chmod(filepath.Join(bin, "chroniclr-source-demo"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	config := t.TempDir()
	write(t, config, "imports.yaml", "imports:\n  - into: example.com/me/hooked\n    from: [demo:example.com/me/hooked]\n")
	t.Setenv("CHRONICLR_CONFIG_DIR", config)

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

	c := corpus.Load(root)
	inv := render.NewInvocation(root, root, false)
	n := newNotice()
	appendSources(n, c, inv)
	for _, want := range []string{"1 unresolved", "1 not authorized", "demo has never been listed", "sources pending"} {
		if !strings.Contains(n.String(), want) {
			t.Errorf("no %q at the start of a session:\n%s", want, n)
		}
	}
	var ctx session.Context
	n = newNotice()
	appendCurrentSources(n, &ctx, c, inv)
	for _, want := range []string{"need examining", "demo:example.com/me/hooked#3: unresolved",
		"may not import", "demo:example.com/corp/secret#4: not authorized", "Do not read them"} {
		if !strings.Contains(n.String(), want) {
			t.Errorf("no %q at the end of a turn:\n%s", want, n)
		}
	}
	n = newNotice()
	if appendCurrentSources(n, &ctx, c, inv); n.String() != "" {
		t.Errorf("told again:\n%s", n)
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
	if r := survey(corpus.Load(root)); r != nil {
		t.Fatalf("%+v", r)
	}
}
