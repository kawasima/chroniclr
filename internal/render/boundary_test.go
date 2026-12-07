package render

import (
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/kawasima/chroniclr/internal/plain"
	"github.com/kawasima/chroniclr/internal/query"
)

// recordPieces are what a record's text can hold that Markdown, a terminal
// or the reader of explain's output gives a meaning of its own to.
var recordPieces = []string{
	"a", "Z", " ", "  ", "   ", "\t", "\n", "\n\n", "\r", "\r\n", "\x00", "\x1b[31m", "\x7f", "\u0085", "\u2028", "\u2029",
	"#", "# ", "## ", "###### ", "#x", "---", "===", "- ", "* ", ">", "`", "\\", "Context", "## Context", "Force: required",
	"é", "日本", "```", "~~~", "<div>", "<!--", "1. ", "12) ", "+ ", "[x]: /u", "    ", "> ", "***", "___",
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

// opens says which block of CommonMark a line can open, as the spec
// decides it: by the character after the line's leading spaces and tabs
// (a heading, a quote, a list, a thematic break, a fence, HTML, a link
// definition, the line under a heading) or a run of digits before "." or
// ")" (an ordered list). A line indented further opens a code block only
// where it cannot continue a paragraph, which its indentation decides.
func opens(line string) string {
	indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
	rest := line[len(indent):]
	switch {
	case rest == "":
		return indent + "blank"
	case strings.IndexByte("#>-+*_=`~<[", rest[0]) >= 0:
		return indent + rest[:1]
	}
	if d := len(rest) - len(strings.TrimLeft(rest, "0123456789")); d > 0 && d <= 9 && d < len(rest) && (rest[d] == '.' || rest[d] == ')') {
		return indent + "ordered"
	}
	return indent + "text"
}

// shapeOf returns text of the shape of s, with the same white space,
// whose other characters are letters, which open nothing. Strings that
// differ get letters that differ, since a rendering matches some fields by
// equality, such as an argument's option with the option's ID.
func shapeOf(s string, seen map[string]string) string {
	if t, ok := seen[s]; ok {
		return t
	}
	letter := rune('a' + len(seen)%26)
	t := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\n' {
			return r
		}
		return letter
	}, s)
	seen[s] = t
	return t
}

// What a record holds reaches the reader as its text and nothing else:
// whatever its strings hold, every form of an explanation, and the
// challenge page, has, line by line, the indentation and the blocks that
// text of the same shape gives it, so a record's text opens no block and
// every block Chroniclr opens ends where Chroniclr ends it; and no
// character a terminal or a reader would take as a line break or a control.
func TestRecordTextIsOnlyText(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(3, 4))
	// CHRONICLR_LONG, which CI sets, makes ten times as many.
	n := 60
	if os.Getenv("CHRONICLR_LONG") != "" {
		n *= 10
	}
	whole := 0
	for range n {
		nasty, shaped := pair[query.Explanation](r)
		// Both show the decisions now in effect instead, whatever their IDs.
		nasty.Status.SupersededBy, shaped.Status.SupersededBy = nil, nil
		for form, render := range forms {
			got, want := render(t, nasty), render(t, shaped)
			if form == "summary" {
				// The summary picks whole entries of the same blocks by
				// their length, which escapes change; it is compared where
				// it shows them all.
				if abridged(got) || abridged(want) {
					continue
				}
				whole++
			}
			sameShape(t, form, got, want)
		}
		cn, cs := pair[query.Challenge](r)
		page := func(ch *query.Challenge) string {
			out, _, err := ChallengePage(ch, PageRef{N: 1}, DefaultInvocation)
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
		sameShape(t, "challenge", page(cn), page(cs))
	}
	if whole < n/10 {
		t.Fatalf("only %d summaries showed everything", whole)
	}
}

// pair returns a T whose every string is made of recordPieces, and one
// whose every string is text of the same shape.
func pair[T any](r *rand.Rand) (*T, *T) {
	var texts []string
	nasty := new(T)
	fillAll(reflect.ValueOf(nasty), func() string {
		var b strings.Builder
		for range 1 + r.IntN(5) {
			b.WriteString(recordPieces[r.IntN(len(recordPieces))])
		}
		texts = append(texts, b.String())
		return b.String()
	})
	i, seen := 0, map[string]string{}
	shaped := new(T)
	fillAll(reflect.ValueOf(shaped), func() string { i++; return shapeOf(texts[i-1], seen) })
	return nasty, shaped
}

// sameShape fails unless got has, line by line, the indentation and the
// blocks want has, and no control character.
func sameShape(t *testing.T, form, got, want string) {
	t.Helper()
	gl, wl := strings.Split(got, "\n"), strings.Split(want, "\n")
	if len(gl) != len(wl) {
		t.Fatalf("%s: %d lines, want %d:\n%s", form, len(gl), len(wl), got)
	}
	for j := range gl {
		if g, w := opens(gl[j]), opens(wl[j]); g != w {
			t.Fatalf("%s: line %d opens %q, want %q: %q\n%s", form, j+1, g, w, gl[j], got)
		}
		if i := strings.IndexFunc(gl[j], func(c rune) bool { return c != '\t' && (unicode.IsControl(c) || c == '\u2028' || c == '\u2029') }); i >= 0 {
			t.Fatalf("%s: control %q in line %q", form, gl[j][i:i+1], gl[j])
		}
	}
}

func abridged(summary string) bool {
	return strings.Contains(summary, "left out for space") || strings.Contains(summary, "they are in section") || strings.Contains(summary, "all of it is in section")
}

// forms are every form an explanation is rendered in.
var forms = map[string]func(*testing.T, *query.Explanation) string{
	"document": func(t *testing.T, e *query.Explanation) string {
		var b strings.Builder
		if err := Document(&b, e); err != nil {
			t.Fatal(err)
		}
		return b.String()
	},
	"summary": func(_ *testing.T, e *query.Explanation) string {
		// Without its receipt, whose hashes are of other text.
		out := ExplainSummary(e, DefaultInvocation)
		return out[:strings.LastIndex(strings.TrimRight(out, "\n"), "\n")]
	},
	"sections": func(t *testing.T, e *query.Explanation) string {
		var b strings.Builder
		for _, name := range Sections {
			out, _, err := ExplainSection(e, name, PageRef{N: 1}, DefaultInvocation)
			if err != nil {
				t.Fatal(err)
			}
			b.WriteString(out)
		}
		return b.String()
	},
}

// Review of PR #19: paging is done after record text is shaped, so a line
// split across pages comes to start with what was inside it. Every line of
// a page opens what the line it is part of opened, and the part of a line
// that goes on from the page before opens nothing; the pages hold every
// line, each within the budget.
func TestPagingKeepsWhatEachLineOpens(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(7, 8))
	for range 3000 {
		var b strings.Builder
		for range 1 + r.IntN(8) {
			b.WriteString(recordPieces[r.IntN(len(recordPieces))])
			b.WriteString(strings.Repeat("x", r.IntN(3)*r.IntN(40)))
		}
		text, budget := plain.Text(b.String()), 8+r.IntN(64)
		var lines, opened []string
		for i, page := range paginate(text, budget) {
			if len(page) > budget {
				t.Fatalf("a page of %d bytes, over %d: %q", len(page), budget, page)
			}
			for j, l := range strings.Split(page, "\n") {
				if rest, ok := strings.CutPrefix(l, continued); ok && i > 0 && j == 0 {
					if o := opens(l); o != "text" {
						t.Fatalf("a line going on from the page before opens %q: %q", o, l)
					}
					lines[len(lines)-1] += rest
					continue
				}
				lines, opened = append(lines, l), append(opened, opens(l))
			}
		}
		want := strings.Split(strings.TrimRight(text, "\n"), "\n")
		if !slices.Equal(nonBlank(lines), nonBlank(want)) {
			t.Fatalf("pages give back\n%q\nfor\n%q", lines, want)
		}
		for k, l := range lines {
			// Only spaces may be left of it at the end of a page.
			if o := opens(l); o != opened[k] && !strings.HasSuffix(opened[k], "blank") {
				t.Fatalf("line %q opens %q on its page, %q whole", l, opened[k], o)
			}
		}
	}
}

func nonBlank(lines []string) []string {
	return slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return strings.TrimSpace(l) == "" })
}
