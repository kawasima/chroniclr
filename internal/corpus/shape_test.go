package corpus

import (
	"encoding/json"
	"io/fs"
	"reflect"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/spec"
)

// The fields a record's type tags render:"text", which are shown as lines
// of text, are those its schema lets hold any text; every other string the
// schema holds to a pattern, a list of values or a format, so it is one
// line. A field added to a record therefore takes its shape in the output
// from its schema, and a test fails until the two agree.
func TestTextFieldsAreTheSchemasText(t *testing.T) {
	t.Parallel()
	docs := map[string]map[string]any{}
	for _, name := range []string{"decision", "question", "annotation", "withdrawal", "reframing"} {
		data, err := fs.ReadFile(spec.Schemas, name+".schema.json")
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		docs[name+".schema.json"] = doc
	}
	var walk func(file string, node map[string]any, typ reflect.Type, text bool, path string)
	walk = func(file string, node map[string]any, typ reflect.Type, text bool, path string) {
		if ref, ok := node["$ref"].(string); ok {
			f, frag, _ := strings.Cut(ref, "#")
			if f == "" {
				f = file
			}
			target := any(docs[f])
			for _, part := range strings.Split(strings.Trim(frag, "/"), "/") {
				target = target.(map[string]any)[part]
			}
			walk(f, target.(map[string]any), typ, text, path)
			return
		}
		for typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		switch typ.Kind() {
		case reflect.Struct:
			props, _ := node["properties"].(map[string]any)
			for i := range typ.NumField() {
				f := typ.Field(i)
				name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
				if !f.IsExported() || name == "" || name == "-" {
					continue
				}
				p, ok := props[name].(map[string]any)
				if !ok {
					t.Errorf("%s.%s is not in %s", path, name, file)
					continue
				}
				walk(file, p, f.Type, f.Tag.Get("render") == "text", path+"."+name)
			}
		case reflect.Slice:
			walk(file, node["items"].(map[string]any), typ.Elem(), text, path+"[]")
		case reflect.String:
			_, pattern := node["pattern"]
			_, enum := node["enum"]
			_, format := node["format"]
			_, not := node["not"]
			oneLine := enum || format || not || pattern && node["pattern"] != `\S`
			if text == oneLine {
				t.Errorf("%s is tagged text=%v, but its schema %v", path, text, node)
			}
		}
	}
	for file, typ := range map[string]reflect.Type{
		"decision.schema.json":   reflect.TypeFor[decision.Decision](),
		"question.schema.json":   reflect.TypeFor[decision.Question](),
		"annotation.schema.json": reflect.TypeFor[decision.Annotation](),
		"withdrawal.schema.json": reflect.TypeFor[decision.Withdrawal](),
		"reframing.schema.json":  reflect.TypeFor[decision.Reframing](),
	} {
		walk(file, docs[file], typ, false, strings.TrimSuffix(file, ".schema.json"))
	}
}
