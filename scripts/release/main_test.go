package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"

	"github.com/kawasima/chroniclr/internal/testenv"
)

// The rules, given the changed paths, the scopes of the rule and the
// versions.
func TestCheck(t *testing.T) {
	scope := []decision.Scope{{Include: []string{"**"}, Exclude: []string{"**/*_test.go", "*.md"}}}
	m := func(v string) []byte { return []byte(`{"version":"` + v + `"}`) }
	for _, tc := range []struct {
		name    string
		changed []string
		was, is string
		ok      bool
	}{
		{"a released file changed, version kept", []string{"spec/a.json"}, "0.2.0", "0.2.0", false},
		{"a released file changed, version raised", []string{"spec/a.json"}, "0.2.0", "0.2.1", true},
		{"only what is not released changed", []string{"a_test.go", "README.md", ".chroniclr/decisions/D-0000000000A1.yaml"}, "0.2.0", "0.2.0", true},
		{"version lowered", nil, "0.2.0", "0.1.9", false},
		{"not MAJOR.MINOR.PATCH", nil, "0.2.0", "banana", false},
		{"compared as numbers", []string{"spec/a.json"}, "0.9.0", "0.10.0", true},
		{"the earlier state had none", []string{"spec/a.json"}, "", "0.2.0", true},
		{"the earlier version cannot be read", []string{"spec/a.json"}, "2.0", "0.2.0", false},
	} {
		if err := check(tc.changed, scope, m(tc.was), m(tc.is)); (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok = %v", tc.name, err, tc.ok)
		}
	}
	// A path is released if either state's rule says so.
	narrowed := []decision.Scope{{Include: []string{"cmd/**"}}, {Include: []string{"**"}}}
	if check([]string{"spec/a.json"}, narrowed, m("0.2.0"), m("0.2.0")) == nil {
		t.Error("a path the earlier rule released was let through")
	}
}

// This repository's rule releases the plugin and everything the command
// is built from on any platform, and not its tests, records or prose.
func TestTheRuleCoversWhatIsReleased(t *testing.T) {
	t.Chdir("../..")
	d, err := rule(".")
	if err != nil || d == nil {
		t.Fatalf("rule: %v, %v", d, err)
	}
	s := []decision.Scope{d.Scope}
	for _, p := range []string{manifest, "plugin/hooks/hooks.json", "plugin/skills/chroniclr/SKILL.md", "go.mod", "go.sum",
		"version.go", "cmd/chroniclr/main.go", "spec/decision.schema.json", "internal/worktree/meta_windows.go", "internal/new/pkg/x.go",
		// The plugin is copied whole: what Go leaves out of a build is still in it.
		"plugin/skills/chroniclr/testdata/example.yaml", "plugin/skills/chroniclr/examples/example_test.go"} {
		if !released(p, s) {
			t.Errorf("%s is not released", p)
		}
	}
	for _, p := range []string{"internal/claudecode/hooks_test.go", "README.md", ".chroniclr/decisions/D-0000000000A1.yaml",
		".github/workflows/ci.yml", "scripts/release/main.go", "tests/acceptance/run.sh"} {
		if released(p, s) {
			t.Errorf("%s is released", p)
		}
	}
}

// The earlier rule is read from the commit as stored, whatever the
// attributes say about exporting it.
func TestTheEarlierRuleIsReadAsCommitted(t *testing.T) {
	records, err := filepath.Abs(filepath.Join("..", "..", corpus.DirName))
	if err != nil {
		t.Fatal(err)
	}
	// The rule and its question are enough to be read.
	dir := t.TempDir()
	for _, f := range []string{"questions/Q-G9H7DRNCCGTX.yaml", "decisions/D-6QGZ1V538ZYT.yaml"} {
		data, err := os.ReadFile(filepath.Join(records, f))
		if err != nil {
			t.Fatal(err)
		}
		put := filepath.Join(dir, corpus.DirName, f)
		os.MkdirAll(filepath.Dir(put), 0o755)
		os.WriteFile(put, data, 0o644)
	}
	os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte(corpus.DirName+"/** export-ignore\n"), 0o644)
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "c"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	t.Chdir(dir)
	if d, err := ruleAt("HEAD"); err != nil || d == nil {
		t.Fatalf("ruleAt: %v, %v", d, err)
	}
}

// TestMain runs Git with settings of the tests' own, not the person's.
func TestMain(m *testing.M) {
	done := testenv.Git()
	code := m.Run()
	done()
	os.Exit(code)
}
