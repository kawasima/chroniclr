package claudecode

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/render"
	"github.com/kawasima/chroniclr/internal/session"
)

// What changed and who knows what are kept apart (see session.Turn). The
// hooks observe a working tree whoever changed it, and only then check
// what was observed against one context's knowledge. Checking is a step
// of its own, recorded per agent: one agent's check never counts as
// another's, and a check that could not be done or told is done again.
//
// Notices are built per corpus. Each corpus has its own decisions and its
// own way to reach them (render.Invocation), so the files, decisions and
// commands of one corpus are listed together.

// unreadChange is a decision whose required reading was not done, with the
// changed files it covers, relative to its repository.
type unreadChange struct {
	pendingDecision
	files []string
}

// corpusChanges is the unread required reading of changed files in one
// corpus.
type corpusChanges struct {
	root   string
	inv    render.Invocation
	unread []unreadChange
	// beyond are the binding decisions beyond the required reading of some
	// changed file that the agent did not know of.
	beyond []pendingDecision
	// unreadable are the record files that could not be read, so that a
	// decision may cover a changed file without being listed.
	unreadable []corpus.Diagnostic
	// complete is whether every changed file was resolved completely, so
	// that what is listed is all that covers them.
	complete bool
}

// maxFilesNamed is the most changed files one line names.
const maxFilesNamed = 3

// unreadChanges returns the decisions of the corpus at root whose reading
// an edit of one of the files rels (relative to the top of its working
// tree) would require and that read does not hold, strongest force first,
// then by ID. With known, it also returns the binding decisions beyond the
// required reading that known does not hold. Files under .chroniclr/ are
// not code; any other file marks the turn as edited. It reports false when
// the corpus could not be loaded.
func (h *handler) unreadChanges(s *session.State, root string, rels []string, read, known func(id, hash string) bool) (corpusChanges, bool) {
	g := corpusChanges{root: root, inv: invocationFor(h.input.Cwd, root), complete: true}
	c, err := corpus.Load(root)
	if err != nil {
		return g, false
	}
	// Git reports paths as the repository stores them, so they need none
	// of the forms corpus.RelPaths derives for a path an agent wrote.
	prefix := ""
	if rs := corpus.RelPaths(s.Turn.Trees[root].Last.Top, root); len(rs) > 0 {
		prefix = rs[0] + "/"
	}
	byID := map[string]*unreadChange{}
	beyond := map[string]pendingDecision{}
	for _, rel := range rels {
		if !strings.HasPrefix(rel, prefix) {
			continue
		}
		t := fileTarget{corpus: c, rels: []string{strings.TrimPrefix(rel, prefix)}, inv: g.inv}
		if t.inCorpusDir() {
			continue
		}
		markEdited(s, root)
		g.unreadable = c.Unreadable(decision.KindDecision, decision.KindWithdrawal)
		ds, res := pending(t)
		g.complete = g.complete && res.Complete
		required, more := requiredReading(ds)
		for _, d := range more {
			if known != nil && !known(d.Decision.ID, d.hash) {
				beyond[d.Decision.ID] = d
			}
		}
		for _, d := range required {
			if read(d.Decision.ID, d.hash) {
				continue
			}
			u := byID[d.Decision.ID]
			if u == nil {
				u = &unreadChange{pendingDecision: d}
				byID[d.Decision.ID] = u
			}
			u.files = append(u.files, t.display())
		}
	}
	for _, u := range byID {
		g.unread = append(g.unread, *u)
	}
	for _, d := range beyond {
		if _, ok := byID[d.Decision.ID]; !ok {
			g.beyond = append(g.beyond, d)
		}
	}
	sort.Slice(g.beyond, func(i, j int) bool { return g.beyond[i].Decision.ID < g.beyond[j].Decision.ID })
	sort.Slice(g.unread, func(i, j int) bool {
		a, b := g.unread[i].Decision, g.unread[j].Decision
		if a.Force != b.Force {
			return a.Force.Stronger(b.Force)
		}
		return a.ID < b.ID
	})
	return g, true
}

// tellChanges lists us, decisions of the corpus at root, under heading,
// followed by how to read them, and returns how many it showed and how many
// it reached (see listReaching). The heading names the corpus when the
// notice has several or the agent reaches it with --root.
func tellChanges(n *notice, heading, howToRead, root string, inv render.Invocation, us []unreadChange, several bool) (shown, reached int) {
	if several || inv.Rooted() {
		heading += fmt.Sprintf(" (decisions recorded in %s)", root)
	}
	lines := make([]string, len(us))
	for i, u := range us {
		files := u.files
		more := ""
		if len(files) > maxFilesNamed {
			more = fmt.Sprintf(" and %d more", len(files)-maxFilesNamed)
			files = files[:maxFilesNamed]
		}
		named := make([]string, len(files))
		for j, f := range files {
			named[j] = inv.Path(f)
		}
		lines[i] = fmt.Sprintf("%s (changed: %s%s)", u.line(), strings.Join(named, ", "), more)
	}
	return n.listReaching(heading+":", lines, ids(pendingOf(us)), fmt.Sprintf(howToRead, inv.Cmd("explain", "<ID>")))
}

func pendingOf(us []unreadChange) []pendingDecision {
	out := make([]pendingDecision, len(us))
	for i, u := range us {
		out[i] = u.pendingDecision
	}
	return out
}

// maxNamedFiles is the most files named in one command that are looked up.
const maxNamedFiles = 10

// namedFiles returns the existing regular files that the Bash command names
// as words of its own, as absolute paths. It is a guess, and decides only
// what the agent is told and which working trees are watched: a command
// can reach files it does not name, and what it changed is found from the
// working tree.
func (h *handler) namedFiles() []string {
	words := strings.FieldsFunc(h.input.bashCommand(), func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("\"'`;|&<>(){}=,", r)
	})
	var out []string
	for _, w := range words {
		if len(out) == maxNamedFiles {
			break
		}
		if strings.HasPrefix(w, "-") {
			continue
		}
		path := w
		if !filepath.IsAbs(path) {
			path = filepath.Join(h.input.Cwd, path)
		}
		path = filepath.Clean(path)
		if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() || slices.Contains(out, path) {
			continue
		}
		out = append(out, path)
	}
	return out
}

// watchedRoots returns the corpus roots a Bash command may touch, as far as
// can be told before it runs: the working directory's and those of the
// files it names.
func (h *handler) watchedRoots(named []string) []string {
	var roots []string
	add := func(dir string) {
		if r, err := findRoot(dir); err == nil && !slices.Contains(roots, r) {
			roots = append(roots, r)
		}
	}
	add(h.input.Cwd)
	for _, p := range named {
		add(filepath.Dir(p))
	}
	return roots
}

// namedTargets returns the files of named that are inside a corpus.
func (h *handler) namedTargets(named []string) []fileTarget {
	corpora := map[string]*corpus.Corpus{}
	var out []fileTarget
	for _, path := range named {
		root, err := findRoot(filepath.Dir(path))
		if err != nil {
			continue
		}
		c := corpora[root]
		if c == nil {
			if c, err = corpus.Load(root); err != nil {
				continue
			}
			corpora[root] = c
		}
		if t, ok := newTarget(c, h.input.Cwd, path); ok && !t.inCorpusDir() {
			out = append(out, t)
		}
	}
	return out
}
