package corpus

import (
	"bytes"
	"fmt"
	"math"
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

func TestDecodeYAMLScalarsFollowYAML12(t *testing.T) {
	var v map[string]any
	if err := DecodeYAML([]byte("a: yes\nb: 0o17\nc: 0x1F\nd: 017\ne: 1.5\nf: true\n"), &v); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"a": "yes", "b": "15", "c": "31", "d": "17", "e": "1.5", "f": "true"}
	for k, w := range want {
		if got := fmt.Sprint(v[k]); got != w {
			t.Errorf("%s = %v, want %s", k, got, w)
		}
	}
	if err := DecodeYAML([]byte("a: .inf\n"), &v); err == nil {
		t.Error("infinity accepted")
	}
}

func TestDecodeRejectsWhatTheSchemaRejects(t *testing.T) {
	cases := map[string]string{
		"capitalized key": strings.Replace(validYAML, "statement:", "Statement:", 1),
		"shadowing key":   validYAML + "FORCE: required\n",
		"null value":      validYAML + "question: null\n",
		"anchor on key":   strings.Replace(validYAML, "force:", "&k force:", 1),
		"tag on key":      strings.Replace(validYAML, "force:", "!!str force:", 1),
	}
	for name, src := range cases {
		var d decision.Decision
		if err := DecodeYAML([]byte(src), &d); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	var j decision.Decision
	if err := DecodeJSON([]byte(`{"Statement":"x"}`), &j); err == nil {
		t.Error("JSON with a capitalized key accepted")
	}
}

func TestYAML11NumberFormsAreText(t *testing.T) {
	var v map[string]any
	if err := DecodeYAML([]byte("a: 1_000\nb: 0b11\nc: -9223372036854775808\n"), &v); err != nil {
		t.Fatal(err)
	}
	if v["a"] != "1_000" || v["b"] != "0b11" || v["c"] != float64(math.MinInt64) {
		t.Fatalf("got %#v", v)
	}
}
