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
		Provenance: Provenance{AssertedBy: "human", RecordedBy: "agent:claude-code", Extraction: "quote"}}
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

func TestAssignLocalIDsKeepsExistingNumbers(t *testing.T) {
	d := base()
	d.Options = []Option{{Text: "a", Chosen: true}, {ID: "O1", Text: "b"}}
	d.Claims = []Claim{claim(""), claim("C2")}
	d.AssignLocalIDs()
	if d.Options[0].ID != "O2" || d.Claims[0].ID != "C1" {
		t.Fatalf("got options %v claims %s,%s", d.Options, d.Claims[0].ID, d.Claims[1].ID)
	}
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
}
