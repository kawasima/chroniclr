package render

import (
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// What a record holds reaches its reader as text, and only as text: no
// string of a record may add a line, a heading or a control character to
// what Chroniclr prints, whatever it holds, since the reader takes the
// shape of the output as Chroniclr's. A record's strings take one of two
// shapes. A field its type tags render:"text" is written by Text, and
// any other by Line, so a field nobody thought about is one line. Names
// of files are written by Word, and text shown on one line in a list by
// OneLine.

// OneLine returns s whole on one line: its white space, line breaks
// included, as single spaces, and other control characters escaped. It
// labels a record in every list; a list that runs out of room leaves out
// items, never words.
func OneLine(s string) string { return visible(strings.Join(strings.Fields(s), " "), "") }

// Line returns s as one line: its line breaks and other control
// characters escaped, and the rest as it is.
func Line(s string) string { return visible(s, "\t") }

// heading matches a line Markdown reads as a heading, or as the line
// under one.
var heading = regexp.MustCompile(`^ {0,3}(#{1,6}([ \t]|$)|=+[ \t]*$|-+[ \t]*$)`)

// Text returns s as lines of text: control characters other than line
// breaks and tabs escaped, and a backslash before a line Markdown would
// read as a heading or the line under one.
func Text(s string) string {
	lines := strings.Split(visible(s, "\n\t"), "\n")
	for i, l := range lines {
		if heading.MatchString(l) {
			n := len(l) - len(strings.TrimLeft(l, " "))
			lines[i] = l[:n] + `\` + l[n:]
		}
	}
	return strings.Join(lines, "\n")
}

// visible escapes, as Go does, each control character or line separator
// in s that keep does not hold.
func visible(s, keep string) string {
	control := func(r rune) bool {
		return !strings.ContainsRune(keep, r) && (unicode.IsControl(r) || r == ' ' || r == ' ')
	}
	if strings.IndexFunc(s, control) < 0 {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if control(r) {
			q := strconv.QuoteRuneToASCII(r)
			b.WriteString(q[1 : len(q)-1])
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// readable returns a copy of v, records and what holds them, with every
// string written as its field's shape says. Rendering starts from it, so
// no string reaches the output another way.
func readable[T any](v T) T {
	src := reflect.ValueOf(&v).Elem()
	dst := reflect.New(src.Type()).Elem()
	copyReadable(dst, src, false)
	return dst.Interface().(T)
}

func copyReadable(dst, src reflect.Value, text bool) {
	switch src.Kind() {
	case reflect.Pointer:
		if !src.IsNil() {
			p := reflect.New(src.Type().Elem())
			copyReadable(p.Elem(), src.Elem(), text)
			dst.Set(p)
		}
	case reflect.Struct:
		dst.Set(src)
		for i := range src.NumField() {
			if f := src.Type().Field(i); f.IsExported() {
				copyReadable(dst.Field(i), src.Field(i), f.Tag.Get("render") == "text")
			}
		}
	case reflect.Slice:
		if !src.IsNil() {
			s := reflect.MakeSlice(src.Type(), src.Len(), src.Len())
			for i := range src.Len() {
				copyReadable(s.Index(i), src.Index(i), text)
			}
			dst.Set(s)
		}
	case reflect.Map:
		if !src.IsNil() {
			m := reflect.MakeMapWithSize(src.Type(), src.Len())
			for it := src.MapRange(); it.Next(); {
				k, e := reflect.New(src.Type().Key()).Elem(), reflect.New(src.Type().Elem()).Elem()
				copyReadable(k, it.Key(), false)
				copyReadable(e, it.Value(), false)
				m.SetMapIndex(k, e)
			}
			dst.Set(m)
		}
	case reflect.String:
		if text {
			dst.SetString(Text(src.String()))
		} else {
			dst.SetString(Line(src.String()))
		}
	default:
		dst.Set(src)
	}
}
