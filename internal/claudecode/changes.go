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
	"github.com/kawasima/chroniclr/internal/render"
	"github.com/kawasima/chroniclr/internal/session"
	"github.com/kawasima/chroniclr/internal/worktree"
)

// unreadChange is a decision whose required reading was not done, with the
// changed files it covers.
type unreadChange struct {
	pendingDecision
	files []string
	inv   render.Invocation
}

// maxFilesNamed is the most changed files one line names.
const maxFilesNamed = 3

// changes compares the working tree of each corpus the turn met with the
// snapshot from picks, and returns the decisions whose reading an edit of
// a changed file would require and that read does not hold, strongest
// force first, then by ID. A file under .chroniclr/ is not code. Any
// change to code marks the turn as edited. With advance, the trees are
// compared from now on.
//
// This does not parse commands: what a command, a script or a subagent
// changes is known only once it has run, from the working tree. A tree
// that cannot be compared is skipped.
func (h *handler) changes(s *session.State, from func(*session.Tree) *worktree.Snapshot, advance bool, read func(id, hash string) bool) []unreadChange {
	roots := make([]string, 0, len(s.Turn.Trees))
	for root := range s.Turn.Trees {
		roots = append(roots, root)
	}
	sort.Strings(roots)
	byID := map[string]*unreadChange{}
	for _, root := range roots {
		tree := s.Turn.Trees[root]
		if tree.Base == nil {
			continue // not in Git
		}
		changed, now, err := worktree.Since(root, from(tree))
		if now != nil && advance {
			tree.Last = now
		}
		if err != nil || len(changed) == 0 {
			continue
		}
		c, err := corpus.Load(root)
		if err != nil {
			continue
		}
		// Git reports paths as the repository stores them, so they need
		// none of the forms corpus.RelPaths derives for a path an agent
		// wrote; working them out for each of many files was most of the cost.
		prefix := ""
		if rels := corpus.RelPaths(now.Top, root); len(rels) > 0 {
			prefix = rels[0] + "/"
		}
		inv := invocationFor(h.input.Cwd, root)
		for _, rel := range changed {
			if !strings.HasPrefix(rel, prefix) {
				continue
			}
			t := fileTarget{corpus: c, rels: []string{strings.TrimPrefix(rel, prefix)}, inv: inv}
			if t.inCorpusDir() {
				continue
			}
			markEdited(s, root)
			ds, _ := pending(t)
			required, _ := requiredReading(ds)
			for _, d := range required {
				if read(d.Decision.ID, d.hash) {
					continue
				}
				u := byID[d.Decision.ID]
				if u == nil {
					u = &unreadChange{pendingDecision: d, inv: t.inv}
					byID[d.Decision.ID] = u
				}
				u.files = append(u.files, t.display())
			}
		}
	}
	out := make([]unreadChange, 0, len(byID))
	for _, u := range byID {
		out = append(out, *u)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].Decision, out[j].Decision
		if a.Force != b.Force {
			return a.Force.Stronger(b.Force)
		}
		return a.ID < b.ID
	})
	return out
}

func changeLines(us []unreadChange) []string {
	out := make([]string, len(us))
	for i, u := range us {
		files := u.files
		more := ""
		if len(files) > maxFilesNamed {
			more = fmt.Sprintf(" and %d more", len(files)-maxFilesNamed)
			files = files[:maxFilesNamed]
		}
		out[i] = fmt.Sprintf("%s (changed: %s%s)", u.line(), strings.Join(files, ", "), more)
	}
	return out
}

func pendingOf(us []unreadChange) []pendingDecision {
	out := make([]pendingDecision, len(us))
	for i, u := range us {
		out[i] = u.pendingDecision
	}
	return out
}

// inv is how to reach the corpus of the first of us.
func inv(us []unreadChange) render.Invocation {
	if len(us) == 0 {
		return render.DefaultInvocation
	}
	return us[0].inv
}

// resolveAll is the command that lists every decision covering a file.
func resolveAll(us []unreadChange) string {
	return inv(us).Cmd("resolve", "--path", "<file>")
}

// maxNamedFiles is the most files named in one command that are looked up.
const maxNamedFiles = 10

// namedTargets returns the existing files, inside a corpus, that the Bash
// command names as words of its own. It is a guess, and only decides what
// the agent is told: a command can reach files it does not name, and what
// it changed is found from the working tree (changes).
func (h *handler) namedTargets() []fileTarget {
	words := strings.FieldsFunc(h.input.bashCommand(), func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("\"'`;|&<>(){}=,", r)
	})
	corpora := map[string]*corpus.Corpus{}
	var seen []string
	var out []fileTarget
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
		if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() || slices.Contains(seen, path) {
			continue
		}
		seen = append(seen, path)
		root, err := corpus.FindRoot(filepath.Dir(path))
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
