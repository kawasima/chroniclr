package corpus

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
)

// pieces are what text in a record can hold that YAML, Markdown or a shell
// give a meaning of their own to.
var pieces = []string{
	"a", "Z", "1", "0x1F", "1e400", ".inf", "~", "null", "true", "yes", "no", "on",
	" ", "  ", "\t", "\n", "\r", "\r\n", "\u0085", "\u2028", "\u2029", "\uFEFF", "\x00", "\x01", "\x7f",
	"#", "# ", "- ", "-", ":", ": ", "'", "\"", "`", "\\", "|", ">", "*", "&", "!", "%", "@", "?", "[", "]", "{", "}", ",",
	"---", "...", "## Context", "Chroniclr-Explain-Receipt: D-0 sha256:0 payload=sha256:0", "é", "日本", "\U0001F600",
}

func nasty(r *rand.Rand) string {
	var b strings.Builder
	for range r.IntN(6) {
		b.WriteString(pieces[r.IntN(len(pieces))])
	}
	return b.String()
}

// fill sets every string of v, a pointer to a record, to nasty text, and
// gives every slice one element.
func fill(r *rand.Rand, v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		fill(r, v.Elem())
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fill(r, v.Field(i))
			}
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(r, v.Index(0))
	case reflect.String:
		v.SetString(nasty(r))
	}
}

// Every record reads back as it was written, whatever its text holds: the
// writer and the reader of YAML agree on every string.
func TestEveryRecordReadsBackAsWritten(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(1, 2))
	kinds := []Record{&decision.Decision{}, &decision.Question{}, &decision.Annotation{}, &decision.Withdrawal{}, &decision.Reframing{}}
	// CHRONICLR_LONG, which CI sets, makes ten times as many.
	n := 200
	if os.Getenv("CHRONICLR_LONG") != "" {
		n *= 10
	}
	for i := range n {
		rec := reflect.New(reflect.TypeOf(kinds[i%len(kinds)]).Elem())
		fill(r, rec)
		data, err := EncodeYAML(rec.Interface())
		if err != nil {
			t.Fatal(err)
		}
		got, err := ParseYAML(data)
		if err != nil {
			t.Fatalf("does not read back: %v\n%s", err, data)
		}
		js, _ := json.Marshal(rec.Interface())
		want, _ := ParseJSON(js)
		if !reflect.DeepEqual(got, want) {
			gj, _ := json.Marshal(got)
			t.Fatalf("read back differently:\n%s\ngot  %s\nwant %s", data, gj, js)
		}
	}
}
