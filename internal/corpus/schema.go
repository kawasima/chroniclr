package corpus

import (
	"encoding/json"
	"fmt"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"

	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/spec"
)

var schemaFiles = map[decision.Kind]string{
	decision.KindQuestion:   "question.schema.json",
	decision.KindDecision:   "decision.schema.json",
	decision.KindWithdrawal: "withdrawal.schema.json",
	decision.KindAnnotation: "annotation.schema.json",
	decision.KindReframing:  "reframing.schema.json",
}

// compiled holds the compiled schemas and the compiler, which can find the
// schema at any location; it is not safe for concurrent use.
type compiled struct {
	byKind   map[decision.Kind]*jsonschema.Schema
	mu       sync.Mutex
	compiler *jsonschema.Compiler
}

var schemas = sync.OnceValues(func() (*compiled, error) {
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	for _, name := range schemaFiles {
		f, err := spec.Schemas.Open(name)
		if err != nil {
			return nil, err
		}
		doc, err := jsonschema.UnmarshalJSON(f)
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if err := c.AddResource(spec.BaseURL+name, doc); err != nil {
			return nil, err
		}
	}
	out := &compiled{byKind: map[decision.Kind]*jsonschema.Schema{}, compiler: c}
	for k, name := range schemaFiles {
		s, err := c.Compile(spec.BaseURL + name)
		if err != nil {
			return nil, err
		}
		out.byKind[k] = s
	}
	return out, nil
})

// description returns the description of the schema at url or of the
// nearest schema containing it.
func (s *compiled) description(url string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if sch, err := s.compiler.Compile(url); err == nil && sch.Description != "" {
			return sch.Description
		}
		i := strings.LastIndexByte(url, '/')
		if i < 0 || !strings.Contains(url[:i], "#") {
			return ""
		}
		url = url[:i]
	}
}

// Record is a record type: Question, Decision, Withdrawal, Annotation or Reframing.
type Record interface {
	// Validate checks the rules that involve several fields of the record
	// and that a JSON Schema cannot state.
	Validate() error
}

// DecodeRecord checks a generic value from ParseYAML or ParseJSON against
// the schema of kind k, decodes it into v and checks v's own rules. Every
// record read or written by Chroniclr passes through here, so the schemas in
// spec/ are the one definition of a record's shape.
func DecodeRecord(k decision.Kind, generic any, v Record) error {
	all, err := schemas()
	if err != nil {
		return fmt.Errorf("load schemas: %w", err)
	}
	if err := all.byKind[k].Validate(generic); err != nil {
		return all.schemaError(err)
	}
	raw, err := json.Marshal(generic)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return err
	}
	return v.Validate()
}

var printer = message.NewPrinter(language.English)

// schemaError flattens a validation error to one line per failed keyword.
// A failed "not" or "pattern" says nothing a reader can act on, so the
// schema's own description of the value is added to it.
func (all *compiled) schemaError(err error) error {
	ve, ok := err.(*jsonschema.ValidationError)
	if !ok {
		return err
	}
	var lines []string
	var walk func(e *jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		if len(e.Causes) == 0 {
			loc := "/" + strings.Join(e.InstanceLocation, "/")
			line := fmt.Sprintf("at %s: %s", loc, e.ErrorKind.LocalizedString(printer))
			switch k := e.ErrorKind.(type) {
			case *kind.Pattern:
				if k.Want == `\S` {
					line = fmt.Sprintf("at %s: is blank", loc)
				} else if d := all.description(e.SchemaURL); d != "" {
					line += " (" + d + ")"
				}
			case *kind.Not:
				if d := all.description(e.SchemaURL); d != "" {
					line += " (" + d + ")"
				}
			}
			lines = append(lines, line)
			return
		}
		for _, c := range e.Causes {
			walk(c)
		}
	}
	walk(ve)
	return fmt.Errorf("%s", strings.Join(lines, "; "))
}

// ToGeneric converts a record struct to a generic JSON value.
func ToGeneric(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return ParseJSON(raw)
}
