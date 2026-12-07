// Package plain writes what a record holds as plain text: no string of a
// record may add a line, a block of Markdown or a control character to
// what Chroniclr prints, whatever it holds, since the reader takes the
// shape of the output as Chroniclr's. A field of free text is written by
// Text, as lines; any other by Line, on one line; and text labelling a
// record in a list by OneLine.
//
// Every limit on how much of a record is shown is measured on what these
// return, not on what was recorded, since that is what has to fit.
package plain

import (
	"strconv"
	"strings"
	"unicode"
)

// OneLine returns s whole on one line: its white space, line breaks
// included, as single spaces, and other control characters escaped. It
// labels a record in every list; a list that runs out of room leaves out
// items, never words.
func OneLine(s string) string { return visible(strings.Join(strings.Fields(s), " "), "") }

// Line returns s as one line: its line breaks and other control
// characters escaped, and the rest as it is.
func Line(s string) string { return visible(s, "\t") }

// Text returns s as lines of plain text: control characters other than
// line breaks and tabs escaped, and no line opening a block of CommonMark.
// A line opens a block, if it does, with the character after its leading
// spaces and tabs: an ASCII punctuation character (a heading, a list, a
// quote, a fence, a thematic break, HTML, a link definition, the line under
// a heading) or the "." or ")" after up to nine digits (an ordered list).
// A backslash before that character makes it plain, so the block a text is
// shown in ends where Chroniclr ends it.
func Text(s string) string {
	lines := strings.Split(visible(s, "\n\t"), "\n")
	for i, l := range lines {
		at := len(l) - len(strings.TrimLeft(l, " \t"))
		if digits := len(l[at:]) - len(strings.TrimLeft(l[at:], "0123456789")); digits > 0 && digits <= 9 {
			at += digits
			if at == len(l) || l[at] != '.' && l[at] != ')' {
				continue
			}
		}
		if at < len(l) && strings.IndexByte(punctuation, l[at]) >= 0 {
			lines[i] = l[:at] + `\` + l[at:]
		}
	}
	return strings.Join(lines, "\n")
}

// punctuation is CommonMark's ASCII punctuation, each of which a backslash
// makes plain.
const punctuation = "!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~"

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
