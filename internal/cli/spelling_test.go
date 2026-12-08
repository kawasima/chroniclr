package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpustest"
	"github.com/kawasima/chroniclr/internal/decision"
)

// A spelling that cannot be found leaves resolve incomplete, as a record
// that cannot be read does: what covers the spellings found is listed with
// that said, and nothing is refused.
func TestResolveListsWhatItFoundWhenASpellingCannotBeFound(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a directory from being listed")
	}
	dir := t.TempDir()
	run(t, dir, "", nil, "init")
	id := "D-000000000001"
	corpustest.Write(t, dir, id, &decision.Decision{ID: id, Statement: "Typed nodes", Rationale: "r", RecordedForce: decision.ForcePrecedent,
		Scope: decision.Scope{Include: []string{"src/**"}}, ReconsiderWhen: []decision.Reconsideration{{Text: "x"}},
		Recorded: decision.Recorded{At: "2026-12-05T00:00:00Z", By: "human"}})
	ast := filepath.Join(dir, "src", "ast")
	os.MkdirAll(ast, 0o755)
	os.WriteFile(filepath.Join(ast, "Node.java"), nil, 0o644)
	os.Chmod(ast, 0o311)
	t.Cleanup(func() { os.Chmod(ast, 0o755) })
	r := run(t, dir, "", nil, "resolve", "--path", "src/ast/Node.java")
	if r.code != 0 || !strings.Contains(r.stdout, "Incomplete: not every spelling") || !strings.Contains(r.stdout, "in an exclusion of one listed") || !strings.Contains(r.stdout, id) {
		t.Errorf("code %d: %s%s", r.code, r.stdout, r.stderr)
	}
	r = run(t, dir, "", nil, "resolve", "--path", "src/ast/Node.java", "--json")
	var got struct {
		Complete  bool
		Unspelled string
	}
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || got.Complete || got.Unspelled == "" {
		t.Errorf("JSON: %v %s", err, r.stdout)
	}
}

// --root takes a directory for a repository by the rule that finds one
// above the working directory: a .chroniclr that cannot be read, such as a
// file, is a corpus whose records cannot be read either way.
func TestRootIsFoundByOneRule(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, ".chroniclr"), nil, 0o644)
	found := run(t, dir, "", nil, "validate")
	given := run(t, t.TempDir(), "", nil, "--root", dir, "validate")
	if found.code != given.code || strings.Contains(given.stderr, "no .chroniclr") {
		t.Errorf("found: code %d %s\ngiven: code %d %s", found.code, found.stderr, given.code, given.stderr)
	}
}
