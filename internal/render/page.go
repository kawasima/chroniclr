package render

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Invocation is how an agent reaches a corpus from its working directory.
// Every command Chroniclr tells an agent to run is built from it, so the
// command works as printed: it names the corpus when the working directory
// would find another one or none, its arguments are quoted for the shell,
// and the paths in it are written relative to the working directory, which
// is how the command will read them.
type Invocation struct {
	cwd, root string
	rooted    bool
}

// DefaultInvocation finds the corpus from the working directory and passes
// paths as given. It is for output whose reader's directory is unknown.
var DefaultInvocation = Invocation{}

// NewInvocation returns how to reach the corpus at root from cwd. rooted
// says whether commands must name it with --root.
func NewInvocation(cwd, root string, rooted bool) Invocation {
	return Invocation{cwd: cwd, root: root, rooted: rooted}
}

// Rooted reports whether commands name the corpus with --root.
func (inv Invocation) Rooted() bool { return inv.rooted }

// Cmd returns the command line for args, each written as a Word. Paths are
// written with forward slashes, which every shell leaves alone and every
// platform accepts. A placeholder that the agent replaces, such as <ID>, is
// not an argument: it is written after the command, by whoever builds the
// text around it.
func (inv Invocation) Cmd(args ...string) string {
	parts := []string{"chroniclr"}
	if inv.rooted {
		parts = append(parts, "--root", Word(filepath.ToSlash(inv.root)))
	}
	for _, a := range args {
		parts = append(parts, Word(a))
	}
	return strings.Join(parts, " ")
}

// Path returns how a command run from the working directory reaches the
// repository-relative path rel: relative to the working directory when the
// file is below it, otherwise absolute.
func (inv Invocation) Path(rel string) string {
	if inv.root == "" {
		return filepath.ToSlash(rel)
	}
	// A directory keeps its trailing slash, which says it is one.
	dir := ""
	if strings.HasSuffix(rel, "/") {
		dir = "/"
	}
	abs := filepath.Join(inv.root, filepath.FromSlash(rel))
	if inv.cwd != "" {
		if r, err := filepath.Rel(inv.cwd, abs); err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(r) + dir
		}
	}
	return filepath.ToSlash(abs) + dir
}

// PathWord writes a path from the file system as a Word, with forward
// slashes, as every path shown to an agent is written.
func PathWord(p string) string { return Word(filepath.ToSlash(p)) }

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// Word writes s, a command's argument or a name from the file system, as
// one word of a POSIX shell, which is what an agent's commands run in
// (Claude Code uses Git Bash on Windows). Every name shown to an agent is
// written this way, in a command or not, so that whatever it holds it
// reads as one name: a line break cannot start a line of its own and a
// backtick cannot end a code span. A name that needs it is written in
// ANSI-C quotes, with those characters escaped.
func Word(s string) string {
	plain := func(r rune, size int) bool {
		return r != '`' && r != '\\' && unicode.IsPrint(r) && !(r == utf8.RuneError && size == 1)
	}
	switch {
	case s != "" && shellSafe.MatchString(s):
		return s
	case utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return !plain(r, 0) }):
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	var b strings.Builder
	b.WriteString("$'")
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		switch {
		case r == '\'' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case !plain(r, size):
			// Byte by byte, which every Bash reads, older ones included.
			for _, c := range []byte(s[:size]) {
				fmt.Fprintf(&b, `\x%02x`, c)
			}
		default:
			b.WriteString(s[:size])
		}
		s = s[size:]
	}
	b.WriteByte('\'')
	return b.String()
}

// PageRef picks one page of an output: its number, from 1, and the digest
// of the output an earlier page came from, if any.
type PageRef struct {
	N  int
	Of string
}

// Page renders the page at of body under heading, and returns the number
// of pages. Every multi-page output goes through Page, so no output an
// agent reads is larger than PageBudget plus its heading.
//
// An output is rebuilt from the corpus for each page, and records added in
// between move the page boundaries. So a page that is not the last names
// the next with the digest of the output it was cut from, and a page asked
// for with a digest the output no longer has is refused: the reader learns
// that what it is reading changed, instead of skipping or repeating
// records unawares.
func Page(heading, body string, at PageRef, inv Invocation, cmd ...string) (string, int, error) {
	sum := sha256.Sum256([]byte(body))
	digest := hex.EncodeToString(sum[:8])
	first := inv.Cmd(append(slices.Clone(cmd), "--page", "1")...)
	if at.Of != "" && at.Of != digest {
		return "", 0, fmt.Errorf("the output changed since the earlier page you read: records were added or changed. Start again from `%s`", first)
	}
	return pageOf(digest, heading, body, at, inv, cmd...)
}

// pageOf renders the page at of body, made from what digest names, which
// the caller has found to be what at asks for. A page that is not the last
// names the next with digest.
func pageOf(digest, heading, body string, at PageRef, inv Invocation, cmd ...string) (string, int, error) {
	pages := paginate(body, PageBudget)
	with := func(n int, extra ...string) string {
		return inv.Cmd(append(append(slices.Clone(cmd), "--page", fmt.Sprint(n)), extra...)...)
	}
	n := at.N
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
		fmt.Fprintf(&b, "\nContinued: run `%s` (page %d of %d).\n", with(n+1, "--of", digest), n, len(pages))
	}
	return b.String(), len(pages), nil
}

// PageBudget is the most bytes of text on one page of output. Claude Code
// shows a command's output in full only below about 30 KB; past that the
// agent sees the head of it. Pages stay well below, so a page always
// reaches the agent whole.
const PageBudget = 16 * 1024

// continued starts the part of a line that goes on from the page before.
const continued = "…"

// paginate splits text into pages of at most budget bytes, at line breaks
// where possible and inside an overlong line otherwise. It never splits a
// UTF-8 sequence. A line split across pages goes on after continued, so
// that what the line has come to start with, whatever it is, opens no
// block: the text shaped before gave no thought to where a page breaks.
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
		lead := ""
		for len(lead)+len(line) > budget {
			flush()
			cut := budget - len(lead)
			for cut > 0 && !utf8.RuneStart(line[cut]) {
				cut--
			}
			if cut == 0 {
				cut = budget - len(lead)
			}
			pages = append(pages, lead+line[:cut])
			line, lead = line[cut:], continued
		}
		if cur.Len()+len(lead)+len(line) > budget {
			flush()
		}
		cur.WriteString(lead)
		cur.WriteString(line)
	}
	flush()
	if len(pages) == 0 {
		pages = []string{""}
	}
	return pages
}
