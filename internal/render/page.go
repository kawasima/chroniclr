package render

import (
	"strings"
	"unicode/utf8"
)

// PageBudget is the most bytes of text on one page of output. Claude Code
// shows a command's output in full only below about 30 KB; past that the
// agent sees the head of it. Pages stay well below, so a page always
// reaches the agent whole.
const PageBudget = 16 * 1024

// paginate splits text into pages of at most budget bytes, at line breaks
// where possible and inside an overlong line otherwise. It never splits a
// UTF-8 sequence.
func paginate(text string, budget int) []string {
	text = strings.TrimRight(text, "\n")
	var pages []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			pages = append(pages, strings.TrimRight(cur.String(), "\n"))
			cur.Reset()
		}
	}
	for _, line := range strings.SplitAfter(text, "\n") {
		for len(line) > budget {
			flush()
			cut := budget
			for cut > 0 && !utf8.RuneStart(line[cut]) {
				cut--
			}
			pages = append(pages, line[:cut])
			line = line[cut:]
		}
		if cur.Len()+len(line) > budget {
			flush()
		}
		cur.WriteString(line)
	}
	flush()
	if len(pages) == 0 {
		pages = []string{""}
	}
	return pages
}
