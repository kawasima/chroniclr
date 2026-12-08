package corpus

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
)

const validYAML = `id: D-7K3F9Q2M8X4C
question: Q-2H8M1C0Q4V7A
statement: |-
  Keep separate types.
  Second line.
rationale: The phases hold different invariants.
force: preferred
scope:
  include:
  - src/**
options:
- id: O1
  text: Separate types
  chosen: true
reconsiderWhen:
- text: A single type can keep both invariants.
recorded:
  at: '2026-12-05T00:00:00Z'
  by: human
`

func decodeDecision(src string) (*decision.Decision, error) {
	g, err := ParseYAML([]byte(src))
	if err != nil {
		return nil, err
	}
	var d decision.Decision
	return &d, DecodeRecord(decision.KindDecision, g, &d)
}

func TestDecodeAcceptsTheSubset(t *testing.T) {
	t.Parallel()
	d, err := decodeDecision(validYAML)
	if err != nil {
		t.Fatal(err)
	}
	if d.Statement != "Keep separate types.\nSecond line." || d.RecordedForce != decision.ForcePreferred {
		t.Fatalf("unexpected %+v", d)
	}
}

func TestParseYAMLRejectsWhatJSONCannotHold(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"anchor":         "id: &a D-7K3F9Q2M8X4C\nstatement: x\n",
		"alias":          "id: &a D-7K3F9Q2M8X4C\nstatement: *a\n",
		"tag":            "id: !custom D-7K3F9Q2M8X4C\n",
		"core tag":       "id: !!str D-7K3F9Q2M8X4C\n",
		"tag on key":     "!!str id: D-7K3F9Q2M8X4C\n",
		"anchor on key":  "&k id: D-7K3F9Q2M8X4C\n",
		"merge key":      "base: {force: required}\nscope:\n  <<: {include: [a]}\n",
		"duplicate key":  "statement: a\nstatement: b\n",
		"non-string key": "1: a\n",
		"null":           "question: null\n",
		"empty value":    "question:\n",
		"tilde":          "question: ~\n",
		"infinity":       "n: .inf\n",
		"multi document": "id: D-7K3F9Q2M8X4C\n---\nid: D-7K3F9Q2M8X4D\n",
		"empty":          "",
	}
	for name, src := range cases {
		if _, err := ParseYAML([]byte(src)); err == nil {
			t.Errorf("%s: accepted %q", name, src)
		}
	}
}

func TestParseYAMLFollowsYAML12CoreSchema(t *testing.T) {
	t.Parallel()
	g, err := ParseYAML([]byte("a: 1_000\nb: 0b11\nc: yes\nd: -9223372036854775808\ne: 0o17\nf: True\ng: '12'\nh: 1.5e3\n"))
	if err != nil {
		t.Fatal(err)
	}
	m := g.(map[string]any)
	want := map[string]any{"a": "1_000", "b": "0b11", "c": "yes", "d": json.Number("-9223372036854775808"),
		"e": json.Number("15"), "f": true, "g": "12", "h": json.Number("1500")}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s = %#v, want %#v", k, m[k], v)
		}
	}
}

// Review P2-5: JSON input follows the same rules as YAML files.
func TestParseJSONRejectsDuplicatesAndNull(t *testing.T) {
	t.Parallel()
	for name, src := range map[string]string{
		"duplicate":        `{"statement": "Use Redis", "statement": "Use Caffeine"}`,
		"nested duplicate": `{"scope": {"include": ["a"], "include": ["b"]}}`,
		"null":             `{"question": null}`,
		"null in array":    `{"supersedes": [null]}`,
		"trailing":         `{} {}`,
	} {
		if _, err := ParseJSON([]byte(src)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// Review P1-2 and P2-5: the schema is the definition, for every input.
func TestDecodeRecordEnforcesTheSchema(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"no rationale":         strings.Replace(validYAML, "rationale: The phases hold different invariants.\n", "", 1),
		"no reconsiderWhen":    strings.Replace(validYAML, "reconsiderWhen:\n- text: A single type can keep both invariants.\n", "", 1),
		"empty reconsiderWhen": strings.Replace(validYAML, "reconsiderWhen:\n- text: A single type can keep both invariants.\n", "reconsiderWhen: []\n", 1),
		"binding, no question": strings.Replace(validYAML, "question: Q-2H8M1C0Q4V7A\n", "", 1),
		"chosen left out":      strings.Replace(validYAML, "  chosen: true\n", "", 1),
		"capitalized key":      strings.Replace(validYAML, "force:", "Force:", 1),
		"shadowing key":        validYAML + "FORCE: required\n",
		"unknown field":        validYAML + "severity: high\n",
		"blank text":           strings.Replace(validYAML, "The phases hold different invariants.", "'   '", 1),
		"bad time":             strings.Replace(validYAML, "2026-12-05T00:00:00Z", "yesterday", 1),
	}
	for name, src := range cases {
		if _, err := decodeDecision(src); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	precedent := strings.Replace(strings.Replace(validYAML, "question: Q-2H8M1C0Q4V7A\n", "", 1), "force: preferred", "force: precedent", 1)
	if _, err := decodeDecision(precedent); err != nil {
		t.Errorf("a precedent needs no question: %v", err)
	}
}

func TestEncodeYAMLIsDeterministicAndRoundTrips(t *testing.T) {
	t.Parallel()
	d, err := decodeDecision(validYAML)
	if err != nil {
		t.Fatal(err)
	}
	d.Statement = "Line one.\nLine two with a very long sentence that must not be folded by the encoder no matter how long it gets."
	a, err := EncodeYAML(d)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := EncodeYAML(d)
	if !bytes.Equal(a, b) {
		t.Fatal("encoding is not deterministic")
	}
	if !strings.Contains(string(a), "statement: |-\n  Line one.\n") {
		t.Fatalf("multi-line text is not a block scalar:\n%s", a)
	}
	back, err := decodeDecision(string(a))
	if err != nil {
		t.Fatalf("encoded record does not decode: %v\n%s", err, a)
	}
	if back.Statement != d.Statement {
		t.Fatal("round trip changed the statement")
	}
	// A string the encoder would leave plain reads back as that string,
	// even where the encoder's rules and the reader's differ.
	for _, text := range []string{"1e400", "-1e999", "0x1F", "~", ".NaN"} {
		d.Rationale = text
		out, err := EncodeYAML(d)
		if err != nil {
			t.Fatal(err)
		}
		if back, err := decodeDecision(string(out)); err != nil || back.Rationale != text {
			t.Errorf("%q did not read back: %v\n%s", text, err, out)
		}
	}
}

func TestSchemaErrorsSayWhatIsWrong(t *testing.T) {
	t.Parallel()
	_, err := decodeDecision(strings.Replace(validYAML, "rationale: The phases hold different invariants.\n", "", 1))
	if err == nil || !strings.Contains(err.Error(), "rationale") || strings.Contains(err.Error(), "&{") {
		t.Fatalf("unhelpful error: %v", err)
	}
	_, err = decodeDecision(strings.Replace(validYAML, "force: preferred", "force: mandatory", 1))
	if err == nil || !strings.Contains(err.Error(), "at /force:") {
		t.Fatalf("unhelpful error: %v", err)
	}
}

// Review P2-3 (second round): a claim says what its verdict rests on.
func TestClaimProvenanceRules(t *testing.T) {
	t.Parallel()
	claim := func(body string) string {
		return strings.Replace(validYAML, "reconsiderWhen:", "claims:\n- id: C1\n  text: All consumers need Java 8.\n  kind: fact\n"+body+"reconsiderWhen:", 1)
	}
	ok := map[string]string{
		"observation with source":  "  status: confirmed\n  provenance:\n    source: config:pom.xml\n    assertedBy: agent\n    recordedBy: agent\n    extraction: observation\n",
		"inference without source": "  status: unverified\n  provenance:\n    assertedBy: agent\n    recordedBy: agent\n    extraction: inference\n",
		"assumed, with verifyBy":   "  status: unverified\n  assumed: true\n  verifyBy: Ask the consumers.\n  provenance:\n    assertedBy: agent\n    recordedBy: agent\n    extraction: inference\n",
	}
	bad := map[string]string{
		"observation of nothing": "  status: confirmed\n  provenance:\n    assertedBy: agent\n    recordedBy: agent\n    extraction: observation\n",
		"quote of nothing":       "  status: confirmed\n  provenance:\n    assertedBy: human\n    recordedBy: agent\n    extraction: quote\n",
		"summary of nothing":     "  status: confirmed\n  provenance:\n    assertedBy: human\n    recordedBy: agent\n    extraction: summary\n",
		"assumed, no verifyBy":   "  status: unverified\n  assumed: true\n  provenance:\n    assertedBy: agent\n    recordedBy: agent\n    extraction: inference\n",
		"assumed but refuted":    "  status: refuted\n  assumed: true\n  verifyBy: x\n  provenance:\n    assertedBy: agent\n    recordedBy: agent\n    extraction: inference\n",
		"assumed but confirmed":  "  status: confirmed\n  assumed: true\n  verifyBy: x\n  provenance:\n    assertedBy: agent\n    recordedBy: agent\n    extraction: inference\n",
	}
	for name, body := range ok {
		if _, err := decodeDecision(claim(body)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, body := range bad {
		if _, err := decodeDecision(claim(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// A schema error says what to change, not only which keyword failed.
func TestSchemaErrorsSayWhatToChange(t *testing.T) {
	t.Parallel()
	_, err := decodeDecision(strings.Replace(validYAML, "- src/**", "- ./src/**", 1))
	if err == nil || !strings.Contains(err.Error(), `a directory is written "dir/**"`) {
		t.Errorf("unclean scope pattern: %v", err)
	}
	g, err := ParseYAML([]byte(validYAML))
	if err != nil {
		t.Fatal(err)
	}
	g.(map[string]any)["statement"] = "  "
	if err := DecodeRecord(decision.KindDecision, g, &decision.Decision{}); err == nil || !strings.Contains(err.Error(), "(Text that is not blank.)") {
		t.Errorf("blank statement: %v", err)
	}
	g, _ = ParseYAML([]byte(validYAML))
	g.(map[string]any)["question"] = "Q-bad"
	if err := DecodeRecord(decision.KindDecision, g, &decision.Decision{}); err == nil || strings.Contains(err.Error(), "immutable snapshot") {
		t.Errorf("a malformed ID is described by the whole schema's description: %v", err)
	}
}

// Scope patterns are matched against clean repository-relative paths; one
// that can never match such a path is refused, not silently ineffective.
func TestScopePatternsMustBeAbleToMatch(t *testing.T) {
	t.Parallel()
	for p, ok := range map[string]bool{
		"src/**": true, "**": true, "src/ast/Node.java": true, "src/*.{java,kt}": true, `app/\[id\]/page.tsx`: true, `a\*b\\c`: true,
		`src\ast\Node.java`: false, "./src/**": false, "../src/**": false, "src/ast/": false, "/src/**": false, "src//a": false, "src/./a": false, "src/[a": false,
	} {
		_, err := decodeDecision(strings.Replace(validYAML, "- src/**", "- '"+p+"'", 1))
		if (err == nil) != ok {
			t.Errorf("%q: %v", p, err)
		}
	}
}
