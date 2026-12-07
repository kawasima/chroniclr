package claudecode

import (
	"errors"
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
// require, except those skip holds, strongest force first, then by ID,
// and the binding decisions beyond the required reading that known does
// not hold. Files under .chroniclr/ are not code.
func (h *handler) unreadChanges(s *session.State, root string, rels []string, skip, known func(id, hash string) bool) corpusChanges {
	g := corpusChanges{root: root, inv: invocationFor(h.input.Cwd, root), complete: true}
	c := h.corpus(root)
	s.Loaded(root, c.Diagnostics)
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
		g.unreadable = c.Unreadable(decision.KindDecision, decision.KindWithdrawal)
		ds, res := pending(t, hashes)
		g.complete = g.complete && res.Complete
		required, more := requiredReading(ds)
		for _, d := range more {
			if !known(d.Decision.ID, d.hash) {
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
	return g
}

// audience is whom a check of the changes tells, and whose reading counts.
type audience struct {
	// told is the key of what this check told in session.Tree.Told.
	told string
	ctx  *session.Context
	// read reports whether the reading of a decision covering changes in
	// the tree at root was done.
	read    func(root, id, hash string) bool
	heading string
	// howToRead follows the request to run explain for each decision
	// listed, and says what to do with what it shows.
	howToRead string
}

// checkChanges checks every change not settled against what a has read
// and been told, and tells it what has not reached it: the required
// reading not done and not told, the binding decisions beyond it that it
// does not know of, and record files it was not shown that could not be
// read, as an edit with the edit tools would tell. What a check could not
// find, or the notice could not fit, has not reached it, so a later check
// tells it. Shell commands and the end of a turn both check this way; they
// differ only in a.
//
// It returns the roots whose changes it checked to the end: observed,
// resolved completely and everything found told.
func (h *handler) checkChanges(s *session.State, n *notice, observed map[string]bool, a audience) (done []string) {
	w := &s.Work
	var groups []corpusChanges
	for _, root := range w.Roots() {
		rels := w.Changed(root)
		if len(rels) == 0 {
			if observed[root] {
				done = append(done, root)
			}
			continue
		}
		skip := func(id, hash string) bool { return a.read(root, id, hash) || w.ToldOf(root, a.told, id, hash) }
		groups = append(groups, h.unreadChanges(s, root, rels, skip, a.ctx.Known))
	}
	several := len(groups) > 1
	for _, g := range groups {
		told := tellChanges(n, a.ctx, a.heading, a.howToRead, g, several)
		for _, u := range g.unread[:told] {
			w.TellOf(g.root, a.told, u.Decision.ID, u.hash)
		}
		beyond := tellBeyond(n, a.ctx, g.beyond, "the files observed to change"+inCorpus(g.root, g.inv, several), g.inv, "")
		unshown := a.ctx.Unshown(g.root, g.unreadable)
		unreadable := tellUnreadable(n, a.ctx, g.root, unshown, g.inv, several)
		if observed[g.root] && g.complete && told == len(g.unread) && beyond == len(g.beyond) && unreadable == len(unshown) {
			done = append(done, g.root)
		}
	}
	return done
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
			named[j] = render.Word(g.inv.Path(f))
		}
		lines[i] = fmt.Sprintf("%s (changed: %s%s)", u.line(), strings.Join(named, ", "), more)
	}
	ds := pendingOf(g.unread)
	shown, reached := n.list(heading+inCorpus(g.root, g.inv, several)+":", lines, ids(ds), "", "Run "+explainCommand(g.inv, "for each one")+" "+howToRead)
	delivered(c, ds, shown, reached)
	return reached
}

// inCorpus names the corpus at root for a heading, when the notice concerns
// several corpora or the agent reaches it with --root: what a list of that
// corpus names, decisions or record files, is then told apart from another
// corpus's.
func inCorpus(root string, inv render.Invocation, several bool) string {
	if several || inv.Rooted() {
		return fmt.Sprintf(" (decisions recorded in %s)", render.PathWord(root))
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
func (h *handler) namedFiles() ([]string, error) {
	command, err := h.input.bashCommand()
	if err != nil {
		return nil, err
	}
	words := strings.FieldsFunc(command, func(r rune) bool {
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
	return out, nil
}

// watchedRoots returns the corpus roots a Bash command may touch, as far as
// can be told before it runs: the working directory's and those of the
// files it names; and why any other root could not be found.
func (h *handler) watchedRoots(named []string) ([]string, error) {
	var roots []string
	var errs []error
	add := func(dir string) {
		r, err := findRoot(dir)
		if err != nil {
			errs = append(errs, notFound(err))
		} else if !slices.Contains(roots, r) {
			roots = append(roots, r)
		}
	}
	add(h.input.Cwd)
	for _, p := range named {
		add(filepath.Dir(p))
	}
	return roots, errors.Join(errs...)
}

// namedTargets returns the files of named that are inside a corpus, and why
// any other could not be checked.
func (h *handler) namedTargets(named []string) ([]fileTarget, error) {
	var out []fileTarget
	var errs []error
	for _, path := range named {
		root, err := findRoot(filepath.Dir(path))
		if err != nil {
			errs = append(errs, notFound(err))
			continue
		}
		t, ok, err := newTarget(h.corpus(root), h.input.Cwd, path)
		errs = append(errs, err)
		if ok && !t.inCorpusDir() {
			out = append(out, t)
		}
	}
	return out, errors.Join(errs...)
}
