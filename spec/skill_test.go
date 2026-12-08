package spec_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/render"
	"github.com/kawasima/chroniclr/spec"
)

// The skill's JSON examples are what agents copy, and a value an agent does
// not replace becomes its input. So no example value may decide anything:
// each field of each example is classified below, and the test fails for a
// field that is not, so a field added to an example has to be classified.
type rule int

const (
	text        rule = iota // prose the agent writes: "..." or a description
	label                   // a local ID such as K1; it names, it does not decide
	omit                    // filled in or derived by Chroniclr: must not appear
	choice                  // one of several values: the example lists them all
	placeholder             // a value to fill in, written with <...>
)

type field struct {
	rule rule
	// For a choice: the list the example must show, and where the schema
	// defines the values (an enum, or a boolean).
	list   string
	schema string
}

var exampleFields = map[string]map[string]field{
	"question record": {
		"/text":       {rule: text},
		"/background": {rule: text},
	},
	"record": {
		"/question":                         {rule: placeholder},
		"/statement":                        {rule: text},
		"/rationale":                        {rule: text},
		"/force":                            {rule: omit},
		"/scope/include/*":                  {rule: placeholder},
		"/context":                          {rule: text},
		"/criteria/*/id":                    {rule: label},
		"/criteria/*/text":                  {rule: text},
		"/criteria/*/priority":              {choice, "must|high|medium|low", "decision.schema.json#/properties/criteria/items/properties/priority"},
		"/options/*/id":                     {rule: label},
		"/options/*/text":                   {rule: text},
		"/options/*/chosen":                 {choice, "true|false", "decision.schema.json#/properties/options/items/properties/chosen"},
		"/options/*/rejectedBecause":        {rule: text},
		"/arguments/*/option":               {rule: placeholder},
		"/arguments/*/criterion":            {rule: placeholder},
		"/arguments/*/stance":               {choice, "pro|con", "decision.schema.json#/properties/arguments/items/properties/stance"},
		"/arguments/*/text":                 {rule: text},
		"/arguments/*/claims/*":             {rule: placeholder},
		"/claims/*/id":                      {rule: label},
		"/claims/*/text":                    {rule: text},
		"/claims/*/kind":                    {choice, "fact|assumption|requirement|preference|decision", "decision.schema.json#/$defs/claim/properties/kind"},
		"/claims/*/status":                  {rule: omit},
		"/claims/*/provenance/source":       {rule: placeholder},
		"/claims/*/provenance/revision":     {rule: placeholder},
		"/claims/*/provenance/assertedBy":   {rule: placeholder},
		"/claims/*/provenance/extraction":   {choice, "quote|summary|inference|observation", "decision.schema.json#/$defs/provenance/properties/extraction"},
		"/consequences/expected/*":          {rule: text},
		"/consequences/acceptedTradeoffs/*": {rule: text},
		"/consequences/reversal":            {rule: text},
		"/reconsiderWhen/*/text":            {rule: text},
		"/reconsiderWhen/*/claims/*":        {rule: placeholder},
	},
	"annotate": {
		"/target/decision":       {rule: placeholder},
		"/target/claim":          {rule: placeholder},
		"/status":                {choice, "confirmed|refuted", "annotation.schema.json#/properties/status"},
		"/text":                  {rule: text},
		"/provenance/source":     {rule: placeholder},
		"/provenance/assertedBy": {rule: placeholder},
		"/provenance/extraction": {choice, "quote|summary|inference|observation", "decision.schema.json#/$defs/provenance/properties/extraction"},
	},
	"examine": {
		"/source":     {rule: placeholder},
		"/revision":   {rule: placeholder},
		"/previous/*": {rule: placeholder},
		"/records/*":  {rule: placeholder},
	},
	"reframe": {
		"/from":     {rule: placeholder},
		"/to":       {rule: placeholder},
		"/relation": {choice, "broader|narrower|related", "reframing.schema.json#/properties/relation"},
		"/reason":   {rule: text},
	},
}

var (
	heredoc  = regexp.MustCompile(`(?s)chroniclr ([a-z ]+?) <<'JSON'\n(.*?)\n\s*JSON\n`)
	labelRE  = regexp.MustCompile(`^[KOC][0-9]+$`)
	filledRE = regexp.MustCompile(`<[^<>]+>`)
)

func TestSkillExamplesLeaveChoicesToTheAgent(t *testing.T) {
	data, err := os.ReadFile("../plugin/skills/chroniclr/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	// Git may check the file out with CRLF line endings (on Windows).
	data = bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	seen := map[string]bool{}
	for _, b := range heredoc.FindAllSubmatch(data, -1) {
		cmd := string(b[1])
		fields, ok := exampleFields[cmd]
		if !ok {
			t.Errorf("example for %q: no rules for this command", cmd)
			continue
		}
		seen[cmd] = true
		var v any
		if err := json.Unmarshal(b[2], &v); err != nil {
			t.Errorf("example for %q is not JSON: %v", cmd, err)
			continue
		}
		leaves(v, "", func(path string, x any) {
			f, ok := fields[path]
			if !ok {
				t.Errorf("example for %q has %s, which has no rule here", cmd, path)
				return
			}
			if msg := f.check(x); msg != "" {
				t.Errorf("example for %q: %s %s", cmd, path, msg)
			}
		})
	}
	for cmd := range exampleFields {
		if !seen[cmd] {
			t.Errorf("SKILL.md has no example for %q", cmd)
		}
	}
}

func (f field) check(x any) string {
	s, isString := x.(string)
	switch f.rule {
	case omit:
		return "is filled in by Chroniclr; leave it out of the example"
	case label:
		if !isString || !labelRE.MatchString(s) {
			return fmt.Sprintf("is %v, not a local ID", x)
		}
	case text:
		if !isString || strings.TrimSpace(s) == "" {
			return fmt.Sprintf("is %v, not text", x)
		}
	case placeholder:
		if !isString || !filledRE.MatchString(s) {
			return fmt.Sprintf("is %v; write the value to fill in as <...>", x)
		}
	case choice:
		if !isString || s != f.list {
			return fmt.Sprintf("is %v; list the choices as %q", x, f.list)
		}
	}
	return ""
}

// The choices each example lists are values the schema allows.
func TestSkillChoicesAreSchemaValues(t *testing.T) {
	for cmd, fields := range exampleFields {
		for path, f := range fields {
			if f.rule != choice {
				continue
			}
			allowed := schemaValues(t, f.schema)
			for _, c := range strings.Split(f.list, "|") {
				if !slices.Contains(allowed, c) {
					t.Errorf("%s %s lists %q, which %s does not allow (%v)", cmd, path, c, f.schema, allowed)
				}
			}
		}
	}
}

// schemaValues returns the values a schema location allows: its enum, or
// true and false for a boolean.
func schemaValues(t *testing.T, ref string) []string {
	t.Helper()
	file, pointer, _ := strings.Cut(ref, "#")
	data, err := fs.ReadFile(spec.Schemas, file)
	if err != nil {
		t.Fatal(err)
	}
	var node any
	if err := json.Unmarshal(data, &node); err != nil {
		t.Fatal(err)
	}
	for _, key := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		m, _ := node.(map[string]any)
		node = m[key]
	}
	m, _ := node.(map[string]any)
	if m["type"] == "boolean" {
		return []string{"true", "false"}
	}
	var out []string
	for _, e := range asSlice(m["enum"]) {
		out = append(out, fmt.Sprint(e))
	}
	if len(out) == 0 {
		t.Fatalf("%s is neither an enum nor a boolean", ref)
	}
	return out
}

func asSlice(v any) []any { s, _ := v.([]any); return s }

// leaves calls f with the path of every scalar in v; array elements are *.
func leaves(v any, path string, f func(string, any)) {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			leaves(e, path+"/"+k, f)
		}
	case []any:
		for _, e := range x {
			leaves(e, path+"/*", f)
		}
	default:
		f(path, v)
	}
}

// The skill and the spec tell which section holds what; every section the
// command prints is among them.
func TestTheSkillAndSpecNameEverySection(t *testing.T) {
	skill, err := os.ReadFile("../plugin/skills/chroniclr/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	semantics, err := os.ReadFile("semantics.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range render.Sections {
		if !strings.Contains(string(skill), "`"+name+"`") {
			t.Errorf("the skill does not name section %s", name)
		}
		if !strings.Contains(string(semantics), "| `"+name+"` |") {
			t.Errorf("semantics.md does not list section %s", name)
		}
	}
}

// Every code the corpus reports is in the table of problems, and the
// table names no code the corpus does not report.
func TestTheSpecListsEveryProblemTheCorpusReports(t *testing.T) {
	t.Parallel()
	var src strings.Builder
	files, _ := fs.Glob(os.DirFS("../internal/corpus"), "*.go")
	for _, f := range files {
		if !strings.HasSuffix(f, "_test.go") {
			b, err := os.ReadFile("../internal/corpus/" + f)
			if err != nil {
				t.Fatal(err)
			}
			src.Write(b)
		}
	}
	codes := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?:report\(Severity\w+, |Code: )"([a-z-]+)"`).FindAllStringSubmatch(src.String(), -1) {
		codes[m[1]] = true
	}
	semantics, err := os.ReadFile("semantics.md")
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, m := range regexp.MustCompile("(?m)^\\| `([a-z-]+)` \\| (?:error|warning) \\|").FindAllStringSubmatch(string(semantics), -1) {
		listed[m[1]] = true
	}
	if want := fmt.Sprintf("at most %d bytes", decision.MaxStatement); !strings.Contains(string(semantics), want) {
		t.Errorf("the spec does not say a statement is %s", want)
	}
	if len(codes) == 0 || !maps.Equal(codes, listed) {
		t.Errorf("reported %v, listed %v", slices.Sorted(maps.Keys(codes)), slices.Sorted(maps.Keys(listed)))
	}
}
