package claudecode

import (
	"errors"
	"fmt"
	"io/fs"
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

// unreadChange is a binding decision that covers changed files and has
// not reached the agent for their latest changes, with those files: their
// names as shown, and as the tree keeps them (session.Tree.Changed).
type unreadChange struct {
	pendingDecision
	files, rels []string
	// required is whether an edit of one of the files would require its
	// reading (requiredReading).
	required bool
	// last is the number of the last delivery that told the agent of this
	// decision, 0 if none did (session.Work.LastTold).
	last uint64
}

// before orders what a check lists: the decision told longest ago first,
// one never told before any, then, among those told at once or never, the
// reading an edit would require, strongest force and ID. A list cut short
// goes on from there at the next check. The order is by when a decision
// was told, a number of the session's deliveries, never by the changes it
// was told for: a change's number names the change within its tree, and a
// decision told late of an old change, or of a new file, was still told.
// Each check delivers at least the first decision it lists, which is the
// one told longest ago of all corpora (checkChanges), so while the
// decisions covering the changes stay the same, each reaches the agent
// within as many checks as there are of them.
func (u unreadChange) before(v unreadChange) bool {
	switch {
	case u.last != v.last:
		return u.last < v.last
	case u.required != v.required:
		return u.required
	case u.Decision.Force != v.Decision.Force:
		return u.Decision.Force.Stronger(v.Decision.Force)
	}
	return u.Decision.ID < v.Decision.ID
}

// corpusChanges is what has not reached the agent of the changed files of
// one corpus.
type corpusChanges struct {
	root   string
	inv    render.Invocation
	unread []unreadChange
	// unreadable are the record files that could not be read, so that a
	// decision may cover a changed file without being listed.
	unreadable []corpus.Diagnostic
	// complete is whether every changed file was resolved completely, so
	// that what is listed is all that covers them.
	complete bool
}

// maxFilesNamed is the most changed files one line names.
const maxFilesNamed = 3

// unreadChanges returns the binding decisions of the corpus at root that
// cover the files rels (relative to the corpus root) and are not read,
// each with the files whose latest change told does not report, in the
// order of before: told reports whether the agent was told that a file's
// latest change falls under a decision, which decides what is listed, and
// last when it was last told of the decision, which decides only the
// order. A decision required for
// one file and beyond the required ones for another is one entry with both
// files: what is asked after a change is the same of both, and what reached
// the agent is recorded per file. Files under .chroniclr/ are not code.
func (h *handler) unreadChanges(s *session.State, root string, rels []string, read func(id, hash string) bool, told func(rel, id, hash string) bool, last func(id, hash string) uint64) corpusChanges {
	g := corpusChanges{root: root, inv: h.invocationFor(root), complete: true}
	c := h.corpus(root)
	s.Loaded(c)
	byID := map[string]*unreadChange{}
	hashes := map[string]string{} // many files share decisions
	for _, rel := range rels {
		spelled, ok := h.spellings(root, rel)
		t := fileTarget{corpus: c, rels: spelled, inv: g.inv}
		if t.inCorpusDir() {
			continue
		}
		g.unreadable = c.Unreadable(decision.KindDecision, decision.KindWithdrawal)
		ds, res := pending(t, hashes)
		g.complete = g.complete && ok && res.Complete
		required, beyond := requiredReading(ds, render.MaxRequired)
		add := func(d pendingDecision, req bool) {
			if read(d.Decision.ID, d.hash) {
				return
			}
			if told(rel, d.Decision.ID, d.hash) {
				return
			}
			u := byID[d.Decision.ID]
			if u == nil {
				u = &unreadChange{pendingDecision: d, last: last(d.Decision.ID, d.hash)}
				byID[d.Decision.ID] = u
			}
			u.files = append(u.files, t.display())
			u.rels = append(u.rels, rel)
			u.required = u.required || req
		}
		for _, d := range required {
			add(d, true)
		}
		for _, d := range beyond {
			add(d, false)
		}
	}
	for _, u := range byID {
		g.unread = append(g.unread, *u)
	}
	sort.Slice(g.unread, func(i, j int) bool { return g.unread[i].before(g.unread[j]) })
	return g
}

// audience is whom a check of the changes tells, and whose reading counts.
type audience struct {
	// told is the key of what this check told in session.Tree.Told.
	told string
	ctx  *session.Context
	// read reports whether the reading of a decision covering changes in
	// the tree at root was done. Reading does not depend on the change, so
	// a decision read is not told again for any change.
	read    func(root, id, hash string) bool
	heading string
	// howToRead follows the request to run explain for each decision
	// listed, and says what to do with what it shows.
	howToRead string
}

// checkChanges checks every change not settled against what a has read
// and been told, and tells it what has not reached it: the binding
// decisions covering a changed file that it has not read and was not told
// of for that file's latest change, whether or not an edit of the file
// would require them, and record files it was not shown that could not be
// read. What a check could not
// find, or the notice could not fit, has not reached it, so a later check
// tells it. Shell commands and the end of a turn both check this way; they
// differ only in a.
//
// Before the decisions goes only what a delivery takes out of later
// notices: the record files that could not be read, which the context
// records as shown, and once, a function that adds the caller's own of the
// same kind. The decisions can come back with every change and take the
// room of what follows them, whereas what a delivery takes out leaves room
// for them once told. What no delivery takes out, told again at every
// check, goes after them, or it would take their room at every check and
// the changes would never be settled.
//
// It returns the roots whose changes it checked to the end: observed,
// resolved completely and everything found told.
func (h *handler) checkChanges(s *session.State, n *notice, observed map[string]bool, a audience, once func()) (done []string) {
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
		read := func(id, hash string) bool { return a.read(root, id, hash) }
		told := func(rel, id, hash string) bool { return w.ToldOf(root, a.told, id, hash, rel) }
		last := func(id, hash string) uint64 { return w.LastTold(root, a.told, id, hash) }
		groups = append(groups, h.unreadChanges(s, root, rels, read, told, last))
	}
	// The corpus whose list starts with the decision told longest ago goes
	// first, so that the first decision of the notice is that of all
	// corpora: a corpus whose decisions come back with each change does not
	// keep another's from being told.
	sort.SliceStable(groups, func(i, j int) bool {
		gi, gj := groups[i].unread, groups[j].unread
		return len(gi) > 0 && (len(gj) == 0 || gi[0].before(gj[0]))
	})
	several := len(groups) > 1
	for _, g := range groups {
		tellUnreadable(n, a.ctx, g.root, a.ctx.Unshown(g.root, g.unreadable), g.inv, several)
	}
	if once != nil {
		once()
	}
	for _, g := range groups {
		told := tellChanges(n, a.ctx, a.heading, a.howToRead, g, several)
		for _, u := range g.unread[:told] {
			w.TellOf(g.root, a.told, u.Decision.ID, u.hash, u.rels)
		}
		// A record file that cannot be read leaves the check incomplete.
		if observed[g.root] && g.complete && told == len(g.unread) {
			done = append(done, g.root)
		}
	}
	return done
}

// A check after a change asks for the explanations of the decisions that
// bear on what changed and of those the agent cannot rule out, not of
// every decision listed: each line shows a decision's statement, which is
// enough to judge most of them. Bearing is between a decision and a
// change, so the agent cannot rule one out when it knows either side only
// in part: a decision named only by its ID, or changes left out of a line
// or named by a directory. Nothing records a decision judged not to bear
// on a change: it stays unread, and the reading an edit with the edit tools
// requires is decided as before (beforeEdit).
const (
	ChangeReadingWhich = "for each one that bears on what changed, or that you cannot rule out,"
	ChangeReadingLeft  = "You cannot rule one out when it is named only by its ID, or when you do not know all of the changes it covers, as when a line leaves files out or names a directory. Leaving one unread because it does not bear on the change does not count as reading it."
)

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
	shown, reached := n.list(heading+inCorpus(g.root, g.inv, several)+":", lines, ids(ds), "", "Run "+explainCommand(g.inv, ChangeReadingWhich)+" "+howToRead+" "+ChangeReadingLeft)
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

// spellings returns the spellings of rel, a path Git reports in the working
// tree of the corpus at root, and whether all were found: Git names a file
// as its index does, which after a rename that changed only case is not as
// its directory stores it (corpus.Names.Stored). A directory keeps its
// trailing slash, and "./", the whole tree, is already every spelling.
func (h *handler) spellings(root, rel string) ([]string, bool) {
	name, dir := strings.CutSuffix(rel, "/")
	rels := []string{rel}
	if name == "." {
		return rels, true
	}
	stored, err := h.names.Stored(root, name)
	if err != nil {
		h.fail(unspelled(filepath.Join(root, name), err))
	} else if stored != name {
		if dir {
			stored += "/"
		}
		rels = append(rels, stored)
	}
	return rels, err == nil
}

// maxNamedFiles is the most files named in one command that are looked up.
const maxNamedFiles = 10

// namedPlaces returns where the existing regular files are that the Bash
// command names as words of its own (handler.places). It is a guess, and
// decides only what the agent is told and which working trees are
// watched: a command can reach files it does not name, and what it changed
// is found from the working tree. A command that cannot be read names no
// file, which is a failure.
func (h *handler) namedPlaces() [][]corpus.Place {
	command, err := h.input.bashCommand()
	h.fail(err)
	words := strings.FieldsFunc(command, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("\"'`;|&<>(){}=,", r)
	})
	var named []string
	for _, w := range words {
		if len(named) == maxNamedFiles {
			break
		}
		if strings.HasPrefix(w, "-") {
			continue
		}
		path := corpus.Abs(h.input.Cwd, w)
		fi, err := os.Stat(path)
		if errors.Is(err, fs.ErrPermission) {
			// A word is only taken for a path; one that cannot be one
			// fails as nothing there, and only one that may be a file the
			// system will not show leaves whether the command names a
			// file unknown.
			h.fail(unspelled(path, err))
		}
		if err != nil || !fi.Mode().IsRegular() || slices.Contains(named, path) {
			continue
		}
		named = append(named, path)
	}
	var out [][]corpus.Place
	for _, path := range named {
		out = append(out, h.places(path))
	}
	return out
}

// watchedRoots returns the corpus roots a Bash command may touch, as far as
// can be told before it runs: the working directory's and those holding
// the files it names.
func (h *handler) watchedRoots(named [][]corpus.Place) []string {
	var roots []string
	if root, ok := h.findRoot(h.input.Cwd); ok {
		roots = append(roots, root)
	}
	for _, places := range named {
		for _, p := range places {
			if !slices.Contains(roots, p.Root) {
				roots = append(roots, p.Root)
			}
		}
	}
	return roots
}
