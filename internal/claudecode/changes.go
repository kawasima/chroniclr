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

// What changed and who knows what are kept apart (see session.Work). The
// hooks observe a working tree whoever changed it, and then check what was
// observed against one context's knowledge. A check keeps no progress of
// its own: each time, it tells the agent what has not reached it.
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
// an edit of one of the files rels (relative to the corpus root) would
// require, except those skip holds, strongest force first, then by ID.
// With known, it also returns the binding decisions beyond the required
// reading that known does not hold. Files under .chroniclr/ are not code;
// any other file marks the turn as edited. It reports false when the
// corpus could not be loaded.
func (h *handler) unreadChanges(s *session.State, root string, rels []string, skip, known func(id, hash string) bool) (corpusChanges, bool) {
	g := corpusChanges{root: root, inv: invocationFor(h.input.Cwd, root), complete: true}
	c, err := corpus.Load(root)
	if err != nil {
		return g, false
	}
	byID := map[string]*unreadChange{}
	beyond := map[string]pendingDecision{}
	hashes := map[string]string{} // many files share decisions
	// Git reports paths as the repository stores them, so they need none
	// of the forms corpus.RelPaths derives for a path an agent wrote.
	for _, rel := range rels {
		t := fileTarget{corpus: c, rels: []string{rel}, inv: g.inv}
		if t.inCorpusDir() {
			continue
		}
		markEdited(s, root)
		g.unreadable = c.Unreadable(decision.KindDecision, decision.KindWithdrawal)
		ds, res := pending(t, hashes)
		g.complete = g.complete && res.Complete
		required, more := requiredReading(ds)
		for _, d := range more {
			if known != nil && !known(d.Decision.ID, d.hash) {
				beyond[d.Decision.ID] = d
			}
		}
		for _, d := range required {
			if skip(d.Decision.ID, d.hash) {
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

// tellChanges lists the decisions of g under heading, followed by how to
// read them, records what reached context c, and returns how many reached
// it: g.unread[:k].
func tellChanges(n *notice, c *session.Context, heading, howToRead string, g corpusChanges, several bool) int {
	lines := make([]string, len(g.unread))
	for i, u := range g.unread {
		files := u.files
		more := ""
		if len(files) > maxFilesNamed {
			more = fmt.Sprintf(" and %d more", len(files)-maxFilesNamed)
			files = files[:maxFilesNamed]
		}
		named := make([]string, len(files))
		for j, f := range files {
			named[j] = g.inv.Path(f)
		}
		lines[i] = fmt.Sprintf("%s (changed: %s%s)", u.line(), strings.Join(named, ", "), more)
	}
	ds := pendingOf(g.unread)
	shown, reached := n.list(heading+inCorpus(g.root, g.inv, several)+":", lines, ids(ds), "", fmt.Sprintf(howToRead, g.inv.Cmd("explain", "<ID>")))
	delivered(c, ds, shown, reached)
	return reached
}

// inCorpus names the corpus at root for a heading, when the notice concerns
// several corpora or the agent reaches it with --root: what a list of that
// corpus names, decisions or record files, is then told apart from another
// corpus's.
func inCorpus(root string, inv render.Invocation, several bool) string {
	if several || inv.Rooted() {
		return fmt.Sprintf(" (decisions recorded in %s)", root)
	}
	return ""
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
