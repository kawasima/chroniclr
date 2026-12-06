package render

import (
	"math/rand/v2"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode"

	"github.com/kawasima/chroniclr/internal/query"
)

// recordPieces are what a record's text can hold that Markdown, a terminal
// or the reader of explain's output gives a meaning of its own to.
var recordPieces = []string{
	"a", "Z", " ", "  ", "   ", "\t", "\n", "\n\n", "\r", "\r\n", "\x00", "\x1b[31m", "\x7f", "\u0085", "\u2028", "\u2029",
	"#", "# ", "## ", "###### ", "#x", "---", "===", "- ", "* ", ">", "`", "\\", "Context", "## Context", "Force: required",
	"é", "日本",
}

// fillAll sets every string reachable from v to text made of pieces, using
// one piece at least, and gives every slice and map one element.
func fillAll(v reflect.Value, text func() string) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		fillAll(v.Elem(), text)
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fillAll(v.Field(i), text)
			}
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillAll(v.Index(0), text)
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fillAll(k, text)
		fillAll(e, text)
		m.SetMapIndex(k, e)
		v.Set(m)
	case reflect.String:
		v.SetString(text())
	}
}

var (
	atxHeading = regexp.MustCompile(`^ {0,3}#{1,6}([ \t]|$)`)
	setextLine = regexp.MustCompile(`^ {0,3}(=+|-+)[ \t]*$`)
)

// headings counts the lines of a Markdown text that are headings, as
// CommonMark reads them: an ATX heading, or a line of text underlined.
func headings(text string) int {
	n := 0
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		if atxHeading.MatchString(l) || i > 0 && strings.TrimSpace(lines[i-1]) != "" && !atxHeading.MatchString(lines[i-1]) && setextLine.MatchString(l) {
			n++
		}
	}
	return n
}

// statusLines counts the lines before the first block heading that start
// at the margin.
func statusLines(text string) int {
	n := 0
	for _, l := range strings.Split(text, "\n")[1:] {
		if strings.HasPrefix(l, "## ") {
			break
		}
		if l != "" && !strings.HasPrefix(l, " ") {
			n++
		}
	}
	return n
}

// What a record holds reaches the reader as its text and nothing else:
// whatever its strings hold, the explanation has the headings of its
// blocks and no others, and no character a terminal or a reader would
// take as a line break or a control.
func TestRecordTextIsOnlyText(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(3, 4))
	for range 300 {
		nasty := &query.Explanation{}
		fillAll(reflect.ValueOf(nasty), func() string {
			var b strings.Builder
			for range 1 + r.IntN(5) {
				b.WriteString(recordPieces[r.IntN(len(recordPieces))])
			}
			return b.String()
		})
		plain := &query.Explanation{}
		fillAll(reflect.ValueOf(plain), func() string { return "x" })
		// Both show the decisions now in effect instead, whatever their IDs.
		nasty.Status.SupersededBy, plain.Status.SupersededBy = nil, nil
		var got, want strings.Builder
		if err := Document(&got, nasty); err != nil {
			t.Fatal(err)
		}
		if err := Document(&want, plain); err != nil {
			t.Fatal(err)
		}
		if g, w := headings(got.String()), headings(want.String()); g != w {
			t.Fatalf("%d headings, want %d:\n%s", g, w, got.String())
		}
		// The lines of the status block that are not indented are its own.
		if g, w := statusLines(got.String()), statusLines(want.String()); g != w {
			t.Fatalf("%d lines in the status block, want %d:\n%s", g, w, got.String())
		}
		for _, l := range strings.Split(got.String(), "\n") {
			if i := strings.IndexFunc(l, func(c rune) bool { return c != '\t' && (unicode.IsControl(c) || c == '\u2028' || c == '\u2029') }); i >= 0 {
				t.Fatalf("control %q in line %q", l[i:i+1], l)
			}
		}
	}
}
