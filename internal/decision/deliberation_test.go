package decision

import (
	"strings"
	"testing"
)

func base() Decision {
	return Decision{
		ID: "D-7K3F9Q2M8X4C", Statement: "s", Force: ForcePrecedent,
		Scope:    Scope{Include: []string{"src/**"}},
		Recorded: Recorded{At: "2026-12-05T00:00:00Z", By: "agent:claude-code"},
	}
}

func claim(id string) Claim {
	return Claim{ID: id, Text: "t", Kind: "fact", Status: "unverified",
		Provenance: Provenance{AssertedBy: "human", RecordedBy: "agent:claude-code", Extraction: "quote", Source: "test:fixture"}}
}

func TestDeliberationRules(t *testing.T) {
	cases := map[string]struct {
		mutate func(*Decision)
		want   string
	}{
		"no option chosen": {func(d *Decision) {
			d.Options = []Option{{ID: "O1", Text: "a"}, {ID: "O2", Text: "b"}}
		}, "exactly one option"},
		"two chosen": {func(d *Decision) {
			d.Options = []Option{{ID: "O1", Text: "a", Chosen: true}, {ID: "O2", Text: "b", Chosen: true}}
		}, "exactly one option"},
		"chosen with rejection": {func(d *Decision) {
			d.Options = []Option{{ID: "O1", Text: "a", Chosen: true, RejectedBecause: "x"}}
		}, "chosen but has rejectedBecause"},
		"argument to unknown option": {func(d *Decision) {
			d.Options = []Option{{ID: "O1", Text: "a", Chosen: true}}
			d.Arguments = []Argument{{Option: "O9", Stance: "pro", Text: "x"}}
		}, "unknown option"},
		"argument to unknown claim": {func(d *Decision) {
			d.Options = []Option{{ID: "O1", Text: "a", Chosen: true}}
			d.Arguments = []Argument{{Option: "O1", Stance: "pro", Text: "x", Claims: []string{"C1"}}}
		}, "unknown claim"},
		"duplicate claim": {func(d *Decision) {
			d.Claims = []Claim{claim("C1"), claim("C1")}
		}, "duplicate claim"},
		"self relation": {func(d *Decision) {
			d.Relations = []Relation{{Type: "based_on", Target: d.ID}}
		}, "relates to itself"},
	}
	for name, tc := range cases {
		d := base()
		tc.mutate(&d)
		err := d.Validate()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want error containing %q", name, err, tc.want)
		}
	}
}

// Scope patterns are matched against clean repository-relative paths; one
// that can never match such a path is refused, not silently ineffective.
func TestScopePatternsMustBeAbleToMatch(t *testing.T) {
	for p, ok := range map[string]bool{
		"src/**": true, "**": true, "src/ast/Node.java": true, "src/*.{java,kt}": true,
		"./src/**": false, "../src/**": false, "src/ast/": false, "/src/**": false, "src//a": false, "src/./a": false,
	} {
		d := &Decision{ID: "D-000000000001", Scope: Scope{Include: []string{p}}}
		if err := d.Validate(); (err == nil) != ok {
			t.Errorf("%q: %v", p, err)
		}
	}
}
