package corpus

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/spec"
)

// oracle compiles the schemas with a complete JSON Schema implementation,
// which the command does not link: it compiles every draft's meta-schemas
// when a process starts (#20).
func oracle(t *testing.T) map[decision.Kind]*jsonschema.Schema {
	t.Helper()
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	for _, name := range schemaFiles {
		f, err := spec.Schemas.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := jsonschema.UnmarshalJSON(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		if err := c.AddResource(spec.BaseURL+name, doc); err != nil {
			t.Fatal(err)
		}
	}
	out := map[decision.Kind]*jsonschema.Schema{}
	for k, name := range schemaFiles {
		s, err := c.Compile(spec.BaseURL + name)
		if err != nil {
			t.Fatal(err)
		}
		out[k] = s
	}
	return out
}

// oracleFailures returns where the oracle finds v fails.
func oracleFailures(s *jsonschema.Schema, v any) []string {
	var ve *jsonschema.ValidationError
	if !errors.As(s.Validate(v), &ve) {
		return nil
	}
	seen := map[string]bool{}
	var walk func(e *jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		if len(e.Causes) == 0 {
			seen["/"+strings.Join(e.InstanceLocation, "/")] = true
		}
		for _, c := range e.Causes {
			walk(c)
		}
	}
	walk(ve)
	return slices.Sorted(func(yield func(string) bool) {
		for k := range seen {
			if !yield(k) {
				return
			}
		}
	})
}

func ownFailures(s *schema, v any) []string {
	var fs []failure
	s.check(v, nil, &fs)
	seen := map[string]bool{}
	for _, f := range fs {
		seen["/"+strings.Join(f.at, "/")] = true
	}
	return slices.Sorted(func(yield func(string) bool) {
		for k := range seen {
			if !yield(k) {
				return
			}
		}
	})
}

// values are what a mutation puts somewhere in a record: values every
// keyword of the schemas accepts somewhere and refuses elsewhere.
var values = []any{
	"", "x", "D-0123456789AB", "D-0123456789AI", "Q-0123456789AB", "A-0123456789AB", "R-0123456789AB", "C1", "K1", "O1", "C", "K0x",
	"2026-12-06T01:10:20Z", "2026-12-06t01:10:20z", "2026-12-06T23:59:60Z", "2026-12-06T12:59:60Z", "2026-12-06T23:59:60.5+00:00",
	"2026-12-06T08:59:60+09:00", "2026-02-30T01:10:20Z", "2026-12-06T24:00:00Z", "2026-12-06T01:10:20+24:00", "2026-12-06 01:10:20Z",
	"2026-12-06T01:10:20.Z", "2026-12-06T01:10:20-05:30",
	"required", "preferred", "precedent", "fact", "assumption", "requirement", "unverified", "confirmed", "refuted",
	"agent", "human:a", "human:", "quote", "summary", "inference", "observation", "pro", "con", "must", "high",
	"broader", "narrower", "related", "refines", "supersedes", "git:abc", "code:a.go", "src/**", "./src", "/src", "src/", "a/../b",
	true, false, json.Number("1"), json.Number("1.0"), json.Number("-2"), json.Number("10E-1"), json.Number("0.5e1"), json.Number("-0"), json.Number("1e400"), json.Number("2.5"), nil,
	[]any{}, []any{"x"}, []any{"D-0123456789AB", "D-0123456789AB"}, []any{json.Number("1"), json.Number("1.0")}, []any{json.Number("100e-2"), json.Number("1")}, []any{json.Number("0"), json.Number("-0.0")},
	map[string]any{}, map[string]any{"text": "x"},
}

// mutate changes v at one random place, and returns the result.
func mutate(r *rand.Rand, v any) any {
	pick := func() any { return clone(values[r.IntN(len(values))]) }
	switch x := v.(type) {
	case map[string]any:
		keys := slices.Sorted(func(yield func(string) bool) {
			for k := range x {
				if !yield(k) {
					return
				}
			}
		})
		switch n := r.IntN(10); {
		case n == 0 || len(keys) == 0:
			x[[]string{"extra", "id", "text", "assumed", "verifyBy", "status", "supersedes", "source", "excerpt"}[r.IntN(9)]] = pick()
		case n == 1:
			delete(x, keys[r.IntN(len(keys))])
		case n == 2:
			x[keys[r.IntN(len(keys))]] = pick()
		default:
			k := keys[r.IntN(len(keys))]
			x[k] = mutate(r, x[k])
		}
	case []any:
		switch n := r.IntN(6); {
		case n == 0 || len(x) == 0:
			return append(x, pick())
		case n == 1:
			return append(x, clone(x[r.IntN(len(x))]))
		case n == 2:
			return x[1:]
		default:
			i := r.IntN(len(x))
			x[i] = mutate(r, x[i])
		}
	default:
		return pick()
	}
	return v
}

func clone(v any) any {
	raw, _ := json.Marshal(v)
	out, _ := ParseJSON(raw)
	return out
}

// seeds are the records of this repository, which hold most of what a
// record can, and records of every kind with every field filled.
func seeds(t *testing.T) map[decision.Kind][]any {
	t.Helper()
	out := map[decision.Kind][]any{}
	for k, dir := range map[decision.Kind]string{decision.KindDecision: "decisions", decision.KindQuestion: "questions",
		decision.KindAnnotation: "annotations", decision.KindReframing: "reframings", decision.KindWithdrawal: "withdrawals"} {
		paths, _ := filepath.Glob(filepath.Join("..", "..", ".chroniclr", dir, "*.yaml"))
		for _, p := range paths {
			data, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			v, err := ParseYAML(data)
			if err != nil {
				t.Fatal(err)
			}
			out[k] = append(out[k], v)
		}
	}
	r := rand.New(rand.NewPCG(3, 4))
	for k, rec := range map[decision.Kind]any{decision.KindDecision: &decision.Decision{}, decision.KindQuestion: &decision.Question{},
		decision.KindAnnotation: &decision.Annotation{}, decision.KindWithdrawal: &decision.Withdrawal{}, decision.KindReframing: &decision.Reframing{}} {
		fill(r, reflect.ValueOf(rec))
		v, err := ToGeneric(rec)
		if err != nil {
			t.Fatal(err)
		}
		out[k] = append(out[k], v)
	}
	return out
}

// The schemas are checked as a complete implementation of JSON Schema
// checks them: over records changed at random places, both find a record
// valid or not alike, and find it fails at the same places.
func TestRecordsAreCheckedAsJSONSchemaSays(t *testing.T) {
	t.Parallel()
	want := oracle(t)
	got, err := schemas()
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(5, 6))
	// Enough mutations to meet every rule; CHRONICLR_LONG, which CI sets,
	// makes ten times as many.
	n := 300
	if os.Getenv("CHRONICLR_LONG") != "" {
		n *= 10
	}
	valid, invalid := 0, 0
	for k, vs := range seeds(t) {
		for i := range n {
			v := clone(vs[i%len(vs)])
			for range 1 + r.IntN(3) {
				v = mutate(r, v)
			}
			w, g := oracleFailures(want[k], v), ownFailures(got[k], v)
			if !slices.Equal(w, g) {
				raw, _ := json.Marshal(v)
				t.Fatalf("%v: JSON Schema fails at %v, Chroniclr at %v (%v):\n%s", k, w, g, got[k].validate(v), raw)
			}
			if len(w) == 0 {
				valid++
			} else {
				invalid++
			}
		}
	}
	if valid < n/3 || invalid < n/3 {
		t.Fatalf("too few of one: %d valid, %d invalid", valid, invalid)
	}
}

// Review of PR #19: a list whose items must differ is checked at the cost
// of what it holds, and fails once however many items repeat.
func TestAListOfItemsThatMustDifferFailsOnce(t *testing.T) {
	t.Parallel()
	ss, err := schemas()
	if err != nil {
		t.Fatal(err)
	}
	const n = 20000
	same, distinct := make([]any, n), make([]any, n)
	for i := range n {
		same[i], distinct[i] = "D-0123456789AB", fmt.Sprintf("D-%012d", i)
	}
	for items, want := range map[*[]any]int{&same: 1, &distinct: 0} {
		v := clone(seeds(t)[decision.KindDecision][0]).(map[string]any)
		v["supersedes"] = *items
		var fs []failure
		ss[decision.KindDecision].check(v, nil, &fs)
		if got := len(slices.DeleteFunc(fs, func(f failure) bool { return !slices.Equal(f.at, []string{"supersedes"}) })); got != want {
			t.Fatalf("%d failures at supersedes, want %d", got, want)
		}
	}
}

// Review of PR #19: a number is compared and typed by a form about as long
// as it is written, with no exponent expanded.
func TestNumbersAreComparedAsWritten(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		a, b    string
		same    bool
		integer bool
	}{
		{"1", "1.0", true, true}, {"1", "10e-1", true, true}, {"0.5e1", "5", true, true}, {"-0", "0.0", true, true},
		{"1e1000000", "1E+1000000", true, true}, {"1.5", "15e-1", true, false}, {"1", "-1", false, true}, {"1e-1000000", "0", false, false},
	} {
		fa, ia, oka := decimal(json.Number(c.a))
		fb, _, okb := decimal(json.Number(c.b))
		if !oka || !okb || (fa == fb) != c.same || ia != c.integer || len(fa) > len(c.a)+2 {
			t.Errorf("%s as %q (integer %v), %s as %q", c.a, fa, ia, c.b, fb)
		}
	}
}
