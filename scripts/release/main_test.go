package main

import (
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/query"
)

// The rules, given the changed paths, what is released and the versions.
func TestCheck(t *testing.T) {
	inputs := map[string]bool{"spec/decision.schema.json": true, "spec/spec.go": true,
		"internal/worktree/meta_windows.go": true, "version.go": true}
	for _, tc := range []struct {
		name    string
		changed []change
		was, is string
		ok      bool
	}{
		{"a schema changed, version kept", []change{{path: "spec/decision.schema.json"}}, "0.2.0", "0.2.0", false},
		{"a schema changed, version raised", []change{{path: "spec/decision.schema.json"}}, "0.2.0", "0.2.1", true},
		{"a file built only on Windows changed", []change{{path: "internal/worktree/meta_windows.go"}}, "0.2.0", "0.2.0", false},
		{"the skill changed", []change{{path: "plugin/skills/chroniclr/SKILL.md"}}, "0.2.0", "0.2.0", false},
		{"go.sum changed", []change{{path: "go.sum"}}, "0.2.0", "0.2.0", false},
		{"a source file was removed", []change{{path: "spec/old.go", deleted: true}}, "0.2.0", "0.2.0", false},
		{"only a test changed", []change{{path: "spec/spec_test.go"}}, "0.2.0", "0.2.0", true},
		{"only a removed test", []change{{path: "spec/old_test.go", deleted: true}}, "0.2.0", "0.2.0", true},
		{"only the spec's prose changed", []change{{path: "spec/semantics.md"}}, "0.2.0", "0.2.0", true},
		{"only records changed", []change{{path: ".chroniclr/decisions/D-0000000000A1.yaml"}}, "0.2.0", "0.2.0", true},
		{"version lowered", []change{{path: "spec/spec.go"}}, "0.2.0", "0.1.9", false},
		{"version lowered alone", nil, "0.2.0", "0.1.0", false},
		{"not a semantic version", []change{{path: "spec/spec.go"}}, "0.2.0", "banana", false},
		{"no version", []change{{path: "spec/spec.go"}}, "0.2.0", "", false},
		{"compared as numbers", []change{{path: "spec/spec.go"}}, "0.9.0", "0.10.0", true},
		{"the earlier state had none", []change{{path: "spec/spec.go"}}, "", "0.2.0", true},
	} {
		if err := check(tc.changed, inputs, tc.was, tc.is); (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok = %v", tc.name, err, tc.ok)
		}
	}
}

// What is released is what the command is built from, as the Go tool says,
// whatever directory holds it: the embedded schemas and manifest, and files
// built only on other platforms, but no tests.
func TestInputsAreWhatTheCommandIsBuiltFrom(t *testing.T) {
	t.Chdir("../..")
	in, err := inputs()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"spec/decision.schema.json", "spec/spec.go", manifest, "version.go",
		"internal/worktree/meta_windows.go", "internal/worktree/meta_linux.go", "cmd/chroniclr/main.go"} {
		if !in[p] {
			t.Errorf("%s is not counted as released", p)
		}
	}
	for p := range in {
		if len(p) > 8 && p[len(p)-8:] == "_test.go" {
			t.Errorf("test %s is counted as released", p)
		}
	}
}

// The required rule that covers the plugin manifest covers every file the
// command is built from, so that an agent changing any of them is told the
// rule first; its scope is written by hand and can fall behind the build.
func TestEveryReleaseInputIsInTheRuleScope(t *testing.T) {
	t.Chdir("../..")
	in, err := inputs()
	if err != nil {
		t.Fatal(err)
	}
	c, err := corpus.Load(".")
	if err != nil {
		t.Fatal(err)
	}
	var rule *decision.Decision
	for _, m := range query.Resolve(c, manifest).Matches {
		if m.Decision.Force == decision.ForceRequired {
			rule = m.Decision
		}
	}
	if rule == nil {
		t.Fatalf("no required decision covers %s", manifest)
	}
	for p := range in {
		if _, ok := corpus.MatchScope(rule.Scope, p); !ok {
			t.Errorf("%s is built into the command but outside the scope of %s", p, rule.ID)
		}
	}
}
