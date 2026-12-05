// Package spec_test checks that the JSON Schemas in this directory and the
// Go loader agree on the examples, so the two definitions cannot drift apart
// unnoticed.
package spec_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
)

func compile(t *testing.T) map[decision.Kind]*jsonschema.Schema {
	t.Helper()
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	for _, name := range []string{"decision.schema.json", "question.schema.json"} {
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
	return map[decision.Kind]*jsonschema.Schema{
		decision.KindDecision: c.MustCompile("https://github.com/kawasima/chroniclr/spec/decision.schema.json"),
		decision.KindQuestion: c.MustCompile("https://github.com/kawasima/chroniclr/spec/question.schema.json"),
	}
}

// both reports whether the schema and the Go loader accept data.
func both(t *testing.T, schemas map[decision.Kind]*jsonschema.Schema, k decision.Kind, data []byte) (schemaOK, goOK bool) {
	t.Helper()
	var generic any
	if err := corpus.DecodeYAML(data, &generic); err != nil {
		t.Fatal(err)
	}
	schemaOK = schemas[k].Validate(generic) == nil
	switch k {
	case decision.KindDecision:
		var d decision.Decision
		goOK = corpus.DecodeYAML(data, &d) == nil && d.Validate() == nil
	case decision.KindQuestion:
		var q decision.Question
		goOK = corpus.DecodeYAML(data, &q) == nil && q.Validate() == nil
	}
	return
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
