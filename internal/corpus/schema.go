package corpus

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/spec"
)

var schemaFiles = map[decision.Kind]string{
	decision.KindQuestion:    "question.schema.json",
	decision.KindDecision:    "decision.schema.json",
	decision.KindWithdrawal:  "withdrawal.schema.json",
	decision.KindAnnotation:  "annotation.schema.json",
	decision.KindReframing:   "reframing.schema.json",
	decision.KindExamination: "examination.schema.json",
}

// SchemaFile returns the name of the schema under spec/ that defines
// records of kind k.
func SchemaFile(k decision.Kind) string { return schemaFiles[k] }

// schemas are the schemas under spec/, compiled when a record is first
// checked, so a process that reads no record pays nothing for them.
var schemas = sync.OnceValues(func() (map[decision.Kind]*schema, error) {
	c := &compiler{docs: map[string]any{}, done: map[string]*schema{}}
	out := map[decision.Kind]*schema{}
	for k, name := range schemaFiles {
		s, err := c.compile(name, "")
		if err != nil {
			return nil, err
		}
		out[k] = s
	}
	return out, nil
})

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
	_, err := decodeRecord(k, generic, v)
	return err
}

// decodeRecord is DecodeRecord, returning the JSON v was decoded from once
// v passed every check: decoded again, it gives a record equal to v.
func decodeRecord(k decision.Kind, generic any, v Record) ([]byte, error) {
	all, err := schemas()
	if err != nil {
		return nil, fmt.Errorf("load schemas: %w", err)
	}
	if err := all[k].validate(generic); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(generic)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return nil, err
	}
	if err := v.Validate(); err != nil {
		return nil, err
	}
	return raw, nil
}

// ToGeneric converts a record struct to a generic JSON value.
func ToGeneric(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return ParseJSON(raw)
}

// A schema is a compiled JSON Schema (draft 2020-12) of the keywords the
// schemas under spec/ use. Compiling refuses any other keyword, so no
// schema states a rule that nothing checks.
type schema struct {
	never       bool // the schema false
	description string
	ref         *schema
	types       []string
	enum        []any
	constant    []any // the const value, if there is one
	pattern     *regexp.Regexp
	minLength   int
	dateTime    bool // format date-time
	properties  map[string]*schema
	additional  *schema // nil: any property
	required    []string
	dependent   map[string]*schema
	items       *schema
	minItems    int
	unique      bool
	allOf       []*schema
	ifs, then   *schema
	not         *schema
}

// annotations are the keywords that check nothing.
var annotations = map[string]bool{"$schema": true, "$id": true, "$defs": true, "title": true, "description": true}

type compiler struct {
	docs map[string]any     // by file name
	done map[string]*schema // by file name and JSON pointer
}

var (
	unescape = strings.NewReplacer("~1", "/", "~0", "~")
	escape   = strings.NewReplacer("~", "~0", "/", "~1")
)

// compile compiles the schema at the JSON pointer ptr of the file under
// spec/.
func (c *compiler) compile(file, ptr string) (*schema, error) {
	key := file + "#" + ptr
	if s := c.done[key]; s != nil {
		return s, nil
	}
	doc, ok := c.docs[file]
	if !ok {
		data, err := spec.Schemas.ReadFile(file)
		if err != nil {
			return nil, err
		}
		if doc, err = ParseJSON(data); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		c.docs[file] = doc
	}
	v := doc
	for _, tok := range strings.Split(ptr, "/")[1:] {
		switch x := v.(type) {
		case map[string]any:
			v, ok = x[unescape.Replace(tok)]
		case []any:
			i, err := strconv.Atoi(tok)
			ok = err == nil && i >= 0 && i < len(x)
			if ok {
				v = x[i]
			}
		default:
			ok = false
		}
		if !ok {
			return nil, fmt.Errorf("%s: no schema there", key)
		}
	}
	s := &schema{}
	c.done[key] = s // before its keywords, which may lead back to it
	if b, ok := v.(bool); ok {
		s.never = !b
		return s, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: not a schema", key)
	}
	at := func(kw ...string) string {
		p := ptr
		for _, k := range kw {
			p += "/" + escape.Replace(k)
		}
		return p
	}
	subs := func(kw string, x any) (map[string]*schema, error) {
		out := map[string]*schema{}
		for p := range x.(map[string]any) {
			s, err := c.compile(file, at(kw, p))
			if err != nil {
				return nil, err
			}
			out[p] = s
		}
		return out, nil
	}
	var err error
	for kw, x := range m {
		switch kw {
		case "description":
			s.description, _ = x.(string)
		case "$ref":
			f, p, _ := strings.Cut(x.(string), "#")
			if f == "" {
				f = file
			}
			s.ref, err = c.compile(f, p)
		case "type":
			if t, ok := x.(string); ok {
				s.types = []string{t}
			} else {
				for _, t := range x.([]any) {
					s.types = append(s.types, t.(string))
				}
			}
		case "enum":
			s.enum = x.([]any)
		case "const":
			s.constant = []any{x}
		case "pattern":
			s.pattern, err = regexp.Compile(x.(string))
		case "minLength":
			s.minLength, err = count(x)
		case "minItems":
			s.minItems, err = count(x)
		case "format":
			if s.dateTime = x == "date-time"; !s.dateTime {
				err = fmt.Errorf("format %v is not supported", x)
			}
		case "uniqueItems":
			s.unique = x.(bool)
		case "required":
			for _, r := range x.([]any) {
				s.required = append(s.required, r.(string))
			}
		case "properties":
			s.properties, err = subs(kw, x)
		case "dependentSchemas":
			s.dependent, err = subs(kw, x)
		case "additionalProperties":
			s.additional, err = c.compile(file, at(kw))
		case "items":
			s.items, err = c.compile(file, at(kw))
		case "if":
			s.ifs, err = c.compile(file, at(kw))
		case "then":
			s.then, err = c.compile(file, at(kw))
		case "not":
			s.not, err = c.compile(file, at(kw))
		case "allOf":
			for i := range x.([]any) {
				a, aerr := c.compile(file, at(kw, strconv.Itoa(i)))
				s.allOf, err = append(s.allOf, a), errors.Join(err, aerr)
			}
		default:
			if !annotations[kw] {
				err = fmt.Errorf("keyword %q is not supported", kw)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", at(kw), err)
		}
	}
	return s, nil
}

func count(x any) (int, error) {
	n, _ := x.(json.Number)
	i, err := strconv.Atoi(string(n))
	if err != nil || i < 0 {
		return 0, fmt.Errorf("not a count: %v", x)
	}
	return i, nil
}

// A failure is one keyword that an instance fails, at a location in it.
type failure struct {
	at  []string
	msg string
}

// validate returns one line per keyword v fails, or nil.
func (s *schema) validate(v any) error {
	var fs []failure
	s.check(v, nil, &fs)
	if len(fs) == 0 {
		return nil
	}
	lines := make([]string, len(fs))
	for i, f := range fs {
		lines[i] = fmt.Sprintf("at /%s: %s", strings.Join(f.at, "/"), f.msg)
	}
	return fmt.Errorf("%s", strings.Join(lines, "; "))
}

// check adds to out every keyword v, at the location at, fails.
func (s *schema) check(v any, at []string, out *[]failure) {
	fail := func(format string, a ...any) {
		*out = append(*out, failure{at: slices.Clone(at), msg: fmt.Sprintf(format, a...)})
	}
	// A failed "not" or "pattern" says nothing a reader can act on, so it
	// is told with the schema's own description of the value.
	explained := func(msg string) string {
		if s.description != "" {
			return msg + " (" + s.description + ")"
		}
		return msg
	}
	if s.never {
		fail("not allowed")
		return
	}
	if s.ref != nil {
		s.ref.check(v, at, out)
	}
	if len(s.types) > 0 && !slices.ContainsFunc(s.types, func(t string) bool { return isType(v, t) }) {
		fail("got %s, want %s", typeOf(v), strings.Join(s.types, " or "))
		return
	}
	if s.enum != nil && !slices.ContainsFunc(s.enum, func(e any) bool { return equal(v, e) }) {
		fail("value must be one of %s", quoteAll(s.enum))
	}
	if len(s.constant) == 1 && !equal(v, s.constant[0]) {
		fail("value must be %s", quoteAll(s.constant))
	}
	switch v := v.(type) {
	case string:
		if n := utf8.RuneCountInString(v); n < s.minLength {
			fail("length must be >= %d, but got %d", s.minLength, n)
		}
		if s.pattern != nil && !s.pattern.MatchString(v) {
			fail("%s", explained(fmt.Sprintf("%s does not match pattern %s", quoteAll([]any{v}), quoteAll([]any{s.pattern.String()}))))
		}
		if s.dateTime && !isDateTime(v) {
			fail("%s is not a valid date-time", quoteAll([]any{v}))
		}
	case []any:
		if len(v) < s.minItems {
			fail("minItems: got %d, want %d", len(v), s.minItems)
		}
		if s.unique {
			// One pair shows the items are not unique; finding it costs
			// one key per item, so a long list costs what it holds.
			first := map[string]int{}
			for i, e := range v {
				k := equalKey(e)
				if j, ok := first[k]; ok {
					fail("items at %d and %d are equal", j, i)
					break
				}
				first[k] = i
			}
		}
		if s.items != nil {
			for i, e := range v {
				s.items.check(e, append(at, strconv.Itoa(i)), out)
			}
		}
	case map[string]any:
		var missing []any
		for _, r := range s.required {
			if _, ok := v[r]; !ok {
				missing = append(missing, r)
			}
		}
		if len(missing) > 0 {
			fail("missing properties %s", quoteAll(missing))
		}
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		var extra []any
		for _, k := range keys {
			switch p := s.properties[k]; {
			case p != nil:
				p.check(v[k], append(at, k), out)
			case s.additional == nil:
			case s.additional.never:
				extra = append(extra, k)
			default:
				s.additional.check(v[k], append(at, k), out)
			}
			if d := s.dependent[k]; d != nil {
				d.check(v, at, out)
			}
		}
		if len(extra) > 0 {
			fail("additional properties %s not allowed", quoteAll(extra))
		}
	}
	for _, a := range s.allOf {
		a.check(v, at, out)
	}
	if s.ifs != nil && s.then != nil && s.ifs.holds(v) {
		s.then.check(v, at, out)
	}
	if s.not != nil && s.not.holds(v) {
		fail("%s", explained("must not be valid against the schema in not"))
	}
}

func (s *schema) holds(v any) bool {
	var fs []failure
	s.check(v, nil, &fs)
	return len(fs) == 0
}

func typeOf(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	case json.Number:
		if isType(v, "integer") {
			return "integer"
		}
		return "number"
	}
	return fmt.Sprintf("%T", v)
}

func isType(v any, t string) bool {
	if n, ok := v.(json.Number); ok {
		_, integer, ok := decimal(n)
		return ok && (t == "number" || t == "integer" && integer)
	}
	return typeOf(v) == t
}

// equalKey writes v so that two values have one key exactly when they are
// equal: numbers by value, objects whatever the order of their members.
func equalKey(v any) string {
	var b strings.Builder
	var write func(v any)
	write = func(v any) {
		switch v := v.(type) {
		case json.Number:
			if form, _, ok := decimal(v); ok {
				fmt.Fprintf(&b, "n%s;", form)
			} else {
				fmt.Fprintf(&b, "N%q;", string(v))
			}
		case string:
			fmt.Fprintf(&b, "s%q;", v)
		case []any:
			b.WriteString("[")
			for _, e := range v {
				write(e)
			}
			b.WriteString("]")
		case map[string]any:
			b.WriteString("{")
			for _, k := range slices.Sorted(maps.Keys(v)) {
				fmt.Fprintf(&b, "%q:", k)
				write(v[k])
			}
			b.WriteString("}")
		default:
			fmt.Fprintf(&b, "%T:%v;", v, v)
		}
	}
	write(v)
	return b.String()
}

// decimal writes n as its sign, its digits without leading or trailing
// zeros and the power of ten they are multiplied by, so that two numbers
// are equal exactly when their forms are, and reports whether n is an
// integer. The exponent is added to, never expanded, so the form is about
// as long as n: 1e1000000 is not a million digits.
func decimal(n json.Number) (form string, integer, ok bool) {
	m, e, _ := strings.Cut(strings.ToLower(string(n)), "e")
	sign := ""
	if rest, neg := strings.CutPrefix(m, "-"); neg {
		sign, m = "-", rest
	}
	whole, frac, _ := strings.Cut(m, ".")
	digits := whole + frac
	exp, ok := new(big.Int).SetString(cmp.Or(e, "0"), 10)
	if !ok || digits == "" || strings.Trim(digits, "0123456789") != "" {
		return "", false, false
	}
	digits = strings.TrimLeft(digits, "0")
	significant := strings.TrimRight(digits, "0")
	if significant == "" {
		return "0", true, true
	}
	exp.Add(exp, big.NewInt(int64(len(digits)-len(significant)-len(frac))))
	return sign + significant + "e" + exp.String(), exp.Sign() >= 0, true
}

// equal is JSON Schema's equality, under which numbers are equal by value.
func equal(a, b any) bool { return equalKey(a) == equalKey(b) }

// quoteAll writes values as JSON, so that a string with a line break or
// a control character stays on its line.
func quoteAll(vs []any) string {
	out := make([]string, len(vs))
	for i, v := range vs {
		raw, _ := json.Marshal(v)
		out[i] = string(raw)
	}
	return strings.Join(out, ", ")
}

// dateTime is the syntax of RFC 3339's date-time; isDateTime checks the
// ranges its prose adds.
var dateTime = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})[Tt](\d{2}):(\d{2}):(\d{2})(?:\.\d+)?(?:[Zz]|([+-])(\d{2}):(\d{2}))$`)

func isDateTime(s string) bool {
	m := dateTime.FindStringSubmatch(s)
	if m == nil {
		return false
	}
	if _, err := time.Parse("2006-01-02", m[1]); err != nil {
		return false
	}
	n := func(i int) int { x, _ := strconv.Atoi(m[i]); return x }
	h, min, sec := n(2), n(3), n(4)
	if h > 23 || min > 59 || sec > 60 {
		return false
	}
	if m[5] != "" {
		zh, zm := n(6), n(7)
		if zh > 23 || zm > 59 {
			return false
		}
		off := zh*60 + zm
		if m[5] == "+" {
			off = -off
		}
		hm := (h*60 + min + off + 24*60) % (24 * 60)
		h, min = hm/60, hm%60
	}
	// A leap second is the last second of a day in UTC.
	return sec < 60 || h == 23 && min == 59
}
