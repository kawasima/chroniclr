package render

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Invocation is the command an agent should run to reach the same corpus,
// such as "chroniclr --root /work/project-a". Every command Chroniclr tells
// an agent to run is built from it, so the advice works from any directory.
type Invocation string

// DefaultInvocation finds the corpus from the working directory.
const DefaultInvocation Invocation = "chroniclr"

// RootInvocation names the corpus at root explicitly.
func RootInvocation(root string) Invocation {
	return Invocation("chroniclr --root " + shellQuote(root))
}

// Cmd returns the command line for args.
func (inv Invocation) Cmd(args ...string) string {
	return strings.Join(append([]string{string(inv)}, args...), " ")
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Page renders page n (from 1) of body under heading, and returns the
// number of pages. A page that is not the last says how to get the next one
// with the command more returns. Every multi-page output goes through Page,
// so no output an agent reads is larger than PageBudget plus its heading.
func Page(heading, body string, n int, more func(next int) string) (string, int, error) {
	pages := paginate(body, PageBudget)
	if n < 1 || n > len(pages) {
		return "", len(pages), fmt.Errorf("page %d does not exist; there are %d page(s)", n, len(pages))
	}
	var b strings.Builder
	b.WriteString(heading)
	if len(pages) > 1 {
		fmt.Fprintf(&b, " (page %d of %d)", n, len(pages))
	}
	b.WriteString("\n\n")
	b.WriteString(strings.Trim(pages[n-1], "\n"))
	b.WriteString("\n")
	if n < len(pages) {
		fmt.Fprintf(&b, "\nContinued: run `%s` (page %d of %d).\n", more(n+1), n, len(pages))
	}
	return b.String(), len(pages), nil
}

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
