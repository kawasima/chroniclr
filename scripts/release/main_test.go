package main

import (
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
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
		"version.go", "cmd/chroniclr/main.go", "spec/decision.schema.json", "internal/worktree/meta_windows.go", "internal/new/pkg/x.go"} {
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
