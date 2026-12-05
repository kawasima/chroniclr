// Package spec_test checks that the JSON Schemas in this directory and the
// Go loader agree on the examples, so the two definitions cannot drift apart
// unnoticed.
package spec_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v4"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
)

func compile(t *testing.T) map[decision.Kind]*jsonschema.Schema {
	t.Helper()
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	names := map[decision.Kind]string{
		decision.KindDecision:   "decision.schema.json",
		decision.KindQuestion:   "question.schema.json",
		decision.KindWithdrawal: "withdrawal.schema.json",
		decision.KindAnnotation: "annotation.schema.json",
		decision.KindReframing:  "reframing.schema.json",
	}
	for _, name := range names {
		f, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := jsonschema.UnmarshalJSON(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		if err := c.AddResource("https://github.com/kawasima/chroniclr/spec/"+name, doc); err != nil {
			t.Fatal(err)
		}
	}
	out := map[decision.Kind]*jsonschema.Schema{}
	for k, name := range names {
		out[k] = c.MustCompile("https://github.com/kawasima/chroniclr/spec/" + name)
	}
	return out
}

// both reports whether the schema and the Go loader accept data.
func both(t *testing.T, schemas map[decision.Kind]*jsonschema.Schema, k decision.Kind, data []byte) (schemaOK, goOK bool) {
	t.Helper()
	// The schema sees plain YAML, not the loader's subset, so each side is
	// judged on its own.
	var raw any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	js, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	generic, err := jsonschema.UnmarshalJSON(bytes.NewReader(js))
	if err != nil {
		t.Fatal(err)
	}
	schemaOK = schemas[k].Validate(generic) == nil
	var rec interface{ Validate() error }
	switch k {
	case decision.KindDecision:
		rec = &decision.Decision{}
	case decision.KindQuestion:
		rec = &decision.Question{}
	case decision.KindWithdrawal:
		rec = &decision.Withdrawal{}
	case decision.KindAnnotation:
		rec = &decision.Annotation{}
	case decision.KindReframing:
		rec = &decision.Reframing{}
	}
	goOK = corpus.DecodeYAML(data, rec) == nil && rec.Validate() == nil
	return
}

func TestWithdrawalAndAnnotationRules(t *testing.T) {
	schemas := compile(t)
	withdrawal := "id: W-0000000000W1\ndecision: D-7K3F9Q2M8X4C\nreason: Reverted.\nrecorded:\n  at: '2026-12-05T00:00:00Z'\n  by: human\n"
	if s, g := both(t, schemas, decision.KindWithdrawal, []byte(withdrawal)); !s || !g {
		t.Errorf("valid withdrawal: schema=%v loader=%v", s, g)
	}
	ann := string(examples(t)["A-3M6V0X9H2J5K.yaml"])
	statusWithoutClaim := strings.Replace(ann, "  claim: C2\n", "", 1)
	if s, g := both(t, schemas, decision.KindAnnotation, []byte(statusWithoutClaim)); s || g {
		t.Errorf("status without claim: schema=%v loader=%v; both must reject", s, g)
	}
}

func examples(t *testing.T) map[string][]byte {
	t.Helper()
	paths, _ := filepath.Glob("examples/*.yaml")
	if len(paths) == 0 {
		t.Fatal("no examples")
	}
	out := map[string][]byte{}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(p)] = data
	}
	return out
}

func TestExamplesPassSchemaAndLoader(t *testing.T) {
	schemas := compile(t)
	for name, data := range examples(t) {
		k, _ := decision.ParseID(strings.TrimSuffix(name, ".yaml"))
		if s, g := both(t, schemas, k, data); !s || !g {
			t.Errorf("%s: schema ok=%v, loader ok=%v", name, s, g)
		}
	}
}

func TestSchemaAndLoaderRejectTheSameMutations(t *testing.T) {
	schemas := compile(t)
	base := string(examples(t)["D-7K3F9Q2M8X4C.yaml"])
	mutations := map[string][2]string{
		"unknown field":     {"force: preferred\n", "force: preferred\nseverity: high\n"},
		"bad force":         {"force: preferred\n", "force: mandatory\n"},
		"bad claim kind":    {"kind: requirement\n", "kind: opinion\n"},
		"bad extraction":    {"extraction: observation\n", "extraction: guess\n"},
		"bad actor":         {"by: agent:claude-code\n", "by: claude\n"},
		"absolute glob":     {"- src/ast/**\n", "- /src/ast/**\n"},
		"missing statement": {"statement: Keep separate types for pre-analysis and post-analysis nodes.\n", ""},
		"capitalized key":   {"force: preferred\n", "Force: preferred\n"},
		"null value":        {"force: preferred\n", "force: preferred\nrelations: null\n"},
		"blank text":        {"text: Invalid states must be unrepresentable\n", "text: '   '\n"},
	}
	for name, m := range mutations {
		if !strings.Contains(base, m[0]) {
			t.Fatalf("%s: example does not contain %q", name, m[0])
		}
		data := []byte(strings.Replace(base, m[0], m[1], 1))
		s, g := both(t, schemas, decision.KindDecision, data)
		if s || g {
			t.Errorf("%s: schema accepted=%v, loader accepted=%v; both must reject", name, s, g)
		}
	}
}

func TestExamplesFormAValidCorpus(t *testing.T) {
	root := t.TempDir()
	for name, data := range examples(t) {
		k, _ := decision.ParseID(strings.TrimSuffix(name, ".yaml"))
		dir := filepath.Join(root, corpus.DirName, corpus.KindDir(k))
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, name), data, 0o644)
	}
	c, err := corpus.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if ps := c.Validate(); len(ps) != 0 {
		t.Fatalf("problems: %v", ps)
	}
}
