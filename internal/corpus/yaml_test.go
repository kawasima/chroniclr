package corpus

import (
	"bytes"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
)

const validYAML = `id: D-7K3F9Q2M8X4C
statement: |-
  Keep separate types.
  Second line.
force: preferred
scope:
  include:
  - src/**
recorded:
  at: '2026-12-05T00:00:00Z'
  by: human
`

func TestDecodeYAMLAcceptsSubset(t *testing.T) {
	var d decision.Decision
	if err := DecodeYAML([]byte(validYAML), &d); err != nil {
		t.Fatal(err)
	}
	if d.Statement != "Keep separate types.\nSecond line." || d.Force != decision.ForcePreferred {
		t.Fatalf("unexpected %+v", d)
	}
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeYAMLRejects(t *testing.T) {
	cases := map[string]string{
		"anchor":         "id: &a D-7K3F9Q2M8X4C\nstatement: x\n",
		"alias":          "id: &a D-7K3F9Q2M8X4C\nstatement: *a\n",
		"tag":            "id: !custom D-7K3F9Q2M8X4C\n",
		"core tag":       "id: !!str D-7K3F9Q2M8X4C\n",
		"merge key":      "base: {force: required}\nscope:\n  <<: {include: [a]}\n",
		"duplicate key":  "statement: a\nstatement: b\n",
		"non-string key": "1: a\n",
		"unknown field":  "id: D-7K3F9Q2M8X4C\nbogus: 1\n",
		"multi document": "id: D-7K3F9Q2M8X4C\n---\nid: D-7K3F9Q2M8X4D\n",
		"empty":          "",
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			var d decision.Decision
			if err := DecodeYAML([]byte(src), &d); err == nil {
				t.Fatalf("accepted %q", src)
			}
		})
	}
}

func TestEncodeYAMLIsDeterministicAndRoundTrips(t *testing.T) {
	d := decision.Decision{
		ID: "D-7K3F9Q2M8X4C", Statement: "Line one.\nLine two with a very long sentence that must not be folded by the encoder no matter how long it gets.",
		Force: decision.ForceRequired, Scope: decision.Scope{Include: []string{"src/**"}, Exclude: []string{"src/gen/**"}},
		Recorded: decision.Recorded{At: "2026-12-05T00:00:00Z", By: "human"},
	}
	a, err := EncodeYAML(&d)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := EncodeYAML(&d)
	if !bytes.Equal(a, b) {
		t.Fatal("encoding is not deterministic")
	}
	if !strings.Contains(string(a), "statement: |-\n  Line one.\n") {
		t.Fatalf("multi-line text is not a block scalar:\n%s", a)
	}
	var back decision.Decision
	if err := DecodeYAML(a, &back); err != nil {
		t.Fatal(err)
	}
	c, _ := EncodeYAML(&back)
	if !bytes.Equal(a, c) {
		t.Fatalf("round trip changed output:\n%s\n---\n%s", a, c)
	}
}
