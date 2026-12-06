// Package spec_test checks the published schemas against the Go types and
// the examples. The loader validates every record against these schemas at
// run time, so what remains to check is that the Go types hold every field
// the schemas allow, and that the examples are valid.
package spec_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/spec"
)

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

func newRecord(k decision.Kind) corpus.Record {
	switch k {
	case decision.KindDecision:
		return &decision.Decision{}
	case decision.KindQuestion:
		return &decision.Question{}
	case decision.KindWithdrawal:
		return &decision.Withdrawal{}
	case decision.KindAnnotation:
		return &decision.Annotation{}
	}
	return &decision.Reframing{}
}

// Every example is a valid record, and decoding it into Go and back loses
// nothing.
func TestExamplesRoundTrip(t *testing.T) {
	for name, data := range examples(t) {
		k, _ := decision.ParseID(strings.TrimSuffix(name, ".yaml"))
		g, err := corpus.ParseYAML(data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		rec := newRecord(k)
		if err := corpus.DecodeRecord(k, g, rec); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		back, err := corpus.ToGeneric(rec)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(g, back) {
			a, _ := json.Marshal(g)
			b, _ := json.Marshal(back)
			t.Errorf("%s changed in a round trip through Go:\n%s\n%s", name, a, b)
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
	if len(c.Diagnostics) != 0 {
		t.Fatalf("problems: %v", c.Diagnostics)
	}
}

// schemaDoc is a JSON Schema document, read loosely.
type schemaDoc map[string]any

func loadSchemas(t *testing.T) map[string]schemaDoc {
	t.Helper()
	out := map[string]schemaDoc{}
	fs.WalkDir(spec.Schemas, ".", func(p string, d fs.DirEntry, err error) error {
		if d.IsDir() {
			return nil
		}
		raw, _ := spec.Schemas.ReadFile(p)
		var doc schemaDoc
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		out[p] = doc
		return nil
	})
	return out
}

// resolve follows a $ref, within a file or to another file of the set.
func resolve(docs map[string]schemaDoc, file string, s schemaDoc) (string, schemaDoc) {
	for {
		ref, ok := s["$ref"].(string)
		if !ok {
			return file, s
		}
		target, frag, _ := strings.Cut(ref, "#")
		if target != "" {
			file = target
		}
		node := any(map[string]any(docs[file]))
		for _, part := range strings.Split(strings.TrimPrefix(frag, "/"), "/") {
			if part != "" {
				node = node.(map[string]any)[part]
			}
		}
		s = schemaDoc(node.(map[string]any))
	}
}

// compare checks that the object properties a schema allows and the JSON
// fields of a Go type are the same, recursively.
func compare(t *testing.T, docs map[string]schemaDoc, file string, s schemaDoc, typ reflect.Type, path string) {
	file, s = resolve(docs, file, s)
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch typ.Kind() {
	case reflect.Slice:
		items, _ := s["items"].(map[string]any)
		if items == nil {
			t.Errorf("%s: Go has a list, the schema does not", path)
			return
		}
		compare(t, docs, file, schemaDoc(items), typ.Elem(), path+"[]")
	case reflect.Struct:
		props, _ := s["properties"].(map[string]any)
		fields := map[string]reflect.Type{}
		for i := range typ.NumField() {
			f := typ.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if f.IsExported() && name != "-" {
				fields[name] = f.Type
			}
		}
		var schemaNames, goNames []string
		for n := range props {
			schemaNames = append(schemaNames, n)
		}
		for n := range fields {
			goNames = append(goNames, n)
		}
		sort.Strings(schemaNames)
		sort.Strings(goNames)
		if !slices.Equal(schemaNames, goNames) {
			t.Errorf("%s: schema has %v, Go has %v", path, schemaNames, goNames)
			return
		}
		for _, n := range schemaNames {
			compare(t, docs, file, schemaDoc(props[n].(map[string]any)), fields[n], path+"."+n)
		}
	}
}

func TestSchemasAndGoTypesHaveTheSameFields(t *testing.T) {
	docs := loadSchemas(t)
	for file, v := range map[string]any{
		"decision.schema.json":   decision.Decision{},
		"question.schema.json":   decision.Question{},
		"withdrawal.schema.json": decision.Withdrawal{},
		"annotation.schema.json": decision.Annotation{},
		"reframing.schema.json":  decision.Reframing{},
	} {
		compare(t, docs, file, docs[file], reflect.TypeOf(v), strings.TrimSuffix(file, ".schema.json"))
	}
}
