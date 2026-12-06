package spec_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"regexp"
	"testing"

	"github.com/kawasima/chroniclr/spec"
)

// The skill's JSON examples are what agents copy. A value written in an
// example becomes the agent's input unless the agent replaces it, so the
// examples must not decide anything for the agent:
//
//   - they leave out what Chroniclr fills in or derives (a decision's force,
//     a claim's status), so that the default or the inherited value applies;
//   - where the agent has to choose among values, they list the choices
//     ("pro|con"), which the schema refuses, instead of naming one.
func TestSkillExamplesLeaveChoicesToTheAgent(t *testing.T) {
	data, err := os.ReadFile("../plugin/skills/chroniclr/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := regexp.MustCompile(`(?s)chroniclr ([a-z ]+?) <<'JSON'\n(.*?)\n\s*JSON\n`).FindAllSubmatch(data, -1)
	if len(blocks) == 0 {
		t.Fatal("no JSON examples found in SKILL.md")
	}
	members := enumMembers(t)
	for _, b := range blocks {
		cmd := string(b[1])
		var v any
		if err := json.Unmarshal(b[2], &v); err != nil {
			t.Fatalf("example for %q is not JSON: %v", cmd, err)
		}
		walk(v, "", func(path string, x any) {
			if s, ok := x.(string); ok && members[s] {
				t.Errorf("example for %q sets %s to %q; list the choices instead", cmd, path, s)
			}
		})
		if cmd == "record" || cmd == "supersede" {
			m := v.(map[string]any)
			if _, ok := m["force"]; ok {
				t.Errorf("example for %q sets force; a successor would not inherit its predecessor's", cmd)
			}
			for _, c := range m["claims"].([]any) {
				if _, ok := c.(map[string]any)["status"]; ok {
					t.Errorf("example for %q sets a claim's status; it should default to unverified", cmd)
				}
			}
		}
	}
}

// enumMembers collects every value any schema restricts a field to.
func enumMembers(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	paths, _ := fs.Glob(spec.Schemas, "*.schema.json")
	for _, p := range paths {
		data, _ := fs.ReadFile(spec.Schemas, p)
		var s any
		if err := json.Unmarshal(data, &s); err != nil {
			t.Fatal(err)
		}
		walk(s, "", func(path string, x any) {
			if m, ok := x.(map[string]any); ok {
				for _, e := range asSlice(m["enum"]) {
					if s, ok := e.(string); ok {
						out[s] = true
					}
				}
			}
		})
	}
	if len(out) == 0 {
		t.Fatal("no enums found in the schemas")
	}
	return out
}

func asSlice(v any) []any { s, _ := v.([]any); return s }

func walk(v any, path string, f func(string, any)) {
	f(path, v)
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			walk(e, path+"/"+k, f)
		}
	case []any:
		for _, e := range x {
			walk(e, path+"/*", f)
		}
	}
}
