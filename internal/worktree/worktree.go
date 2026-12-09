// Package worktree tells which files of a Git working tree changed between
// two moments, whatever changed them: an edit tool, a shell command, a
// script or a subagent.
//
// A change is a file holding something else than it did. Git's state is
// how what a file holds is found, not what is compared: a commit or a reset
// moves HEAD, and so which files are dirty, without touching a file. A
// snapshot holds HEAD and, for every file that differs from HEAD or is
// untracked, what identifies its content; a clean file holds what HEAD
// does. A file dirty at the earlier snapshot is compared by what
// identifies it. Any other file held what the earlier HEAD holds: one clean
// at both changed if the commits in between changed it; one dirty now
// changed if the status shows it differs from HEAD and HEAD stayed, and
// otherwise if Git, comparing it with the earlier HEAD, says so.
//
// Where the file system keeps a change time, a file is identified by its
// metadata with that time, and no file is read: rewriting the same bytes,
// or chmod, counts as a change. It is a cheap, best-effort check after the
// stat data Git uses as a cue, not a check as strong as Git's, which also
// reads a file when its stat data cannot be trusted. A change that leaves
// size, times and mode as they were is missed; that takes a program
// setting the times back, as NTFS allows for its change time. Elsewhere a
// file is identified by a hash of its content.
//
// A repository nested in the tree, a submodule checked out or a repository
// Git does not track, has files of its own, which the outer HEAD does not
// hold: a submodule's entry holds a commit of the other repository. So a
// snapshot holds every nested repository there is, clean or not, as a
// snapshot of its own; which repositories there are is found apart from
// what state they are in. Two snapshots compare each repository with
// itself; one that appeared changed every file it holds, and one that is
// gone changed every file under its directory, which can no longer be
// listed and is named as the directory, with a trailing slash.
//
// What cannot be read is not known, which is neither absent nor what HEAD
// holds: a snapshot keeps in Unknown where it could not read, a directory
// Git could not, a file it could not examine or a nested repository where
// Git failed, and nothing there is compared with what the other snapshot
// holds. A place read at one moment and not at the other may have changed,
// and is named as a change; one read at neither is not. One unread place
// never fails the rest of the observation.
//
// A path can hold a file at one moment and a repository at another, and
// Git records each moment (HEAD, the index, the working tree) with a mode
// of its own. So what a path is, is never read from one of them: a moment
// holds a file there when its mode is a file's, and a repository is there
// while the directory holds .git. A file replaced by a repository is a
// file gone and a repository that appeared, and the reverse is both too.
//
// Two snapshots show the difference between two moments, not the history
// between them: a file changed and restored between them is not seen.
package worktree

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/fsread"
	"github.com/kawasima/chroniclr/internal/gitcmd"
	"github.com/kawasima/chroniclr/internal/render"
	"golang.org/x/text/unicode/norm"
)

// Snapshot is the state of a working tree, or of the part of it under one
// directory, and of the working trees nested in that part.
type Snapshot struct {
	// Top is the absolute path of the working tree.
	Top string `json:"top"`
	// Head is the commit HEAD named, or "" before the first commit.
	Head string `json:"head,omitempty"`
	// Dirty maps each modified, deleted or untracked file, relative to Top
	// with forward slashes, to what it holds.
	Dirty map[string]File `json:"dirty,omitempty"`
	// Nested maps each repository inside this one, a submodule checked out
	// or a repository Git does not track, by its path relative to Top with
	// a trailing slash, to its snapshot. Its files are files of this tree
	// too.
	Nested map[string]*Snapshot `json:"nested,omitempty"`
	// differs holds the dirty files that Git's status alone shows to hold
	// something other than HEAD does. It is not kept: it is only true of
	// this HEAD.
	differs map[string]bool
	// tracked holds the paths the index holds under the directory observed
	// (holds), indexed every path it holds, as it spells them, and
	// untracked the files the status lists as untracked. They are not kept.
	tracked, indexed, untracked map[string]bool
	// tags holds, for each path the index holds under the directory
	// observed other than as cached, the tag ls-files -v gives it: M for a
	// path in conflict, S for one skipped in the working tree, in lower case
	// where it is also assumed unchanged. It is not kept.
	tags map[string]string
	// dirs caches which paths, relative to Top, are directories of the
	// tree (stat).
	dirs map[string]bool
	// inside caches, for each nested repository, which paths are in it
	// (under).
	inside map[string]func(string) (string, bool)
	// Unknown maps each path, relative to Top, where the snapshot may not
	// hold what is there, a directory with a trailing slash for all that is
	// under it, to why: what Git listed there, or did not, says nothing.
	Unknown map[string]string `json:"unknown,omitempty"`
	// folds index the names of Dirty and tracked by how they fold (named).
	folds map[string]map[string][]string
	// listed holds the names each directory holds, once read (entry).
	listed map[string]map[string]bool
	// headed holds every name HEAD may hold: those in the index and those
	// staged to be removed from it.
	headed map[string]bool
	// prefix is the directory observed, and in tells what is under it
	// (under). They are not kept.
	prefix string
	in     func(string) (string, bool)
	// start is when the snapshot began to be taken (file). It is not kept.
	start time.Time
}

// Incomplete is the error of an observation that could not read part of
// the directory observed: nothing there is compared, and a change there is
// not found. Unknown maps each such place, relative to the top of the
// working tree as Snapshot.Unknown does, to why.
type Incomplete struct{ Unknown map[string]string }

func (e *Incomplete) Error() string {
	var why []string
	for _, rel := range slices.Sorted(maps.Keys(e.Unknown)) {
		why = append(why, render.Word(cmp.Or(rel, "./"))+": "+e.Unknown[rel])
	}
	return "part of the working tree could not be read, so changes there are not found: " + strings.Join(why, "; ")
}

// result returns s with the error that says what it may not hold.
func (s *Snapshot) result() error {
	if holes := s.holes(); len(holes) > 0 {
		return &Incomplete{Unknown: holes}
	}
	return nil
}

// holes returns where s may not hold what is there, its nested
// repositories included, relative to Top.
func (s *Snapshot) holes() map[string]string {
	out := maps.Clone(s.Unknown)
	for dir, n := range s.Nested {
		for rel, why := range n.holes() {
			if out == nil {
				out = map[string]string{}
			}
			out[dir+rel] = why
		}
	}
	return out
}

// hide records that what is at rel, or under it with a trailing slash,
// could not be read, for why, unless it is in a place already recorded:
// Unknown holds no place inside another.
func (s *Snapshot) hide(rel string, why error) {
	if s.unknown(rel) {
		return
	}
	if pe, ok := errors.AsType[*fs.PathError](why); ok {
		why = pe.Err
	}
	if s.Unknown == nil {
		s.Unknown = map[string]string{}
	}
	// The places it holds are no longer places of their own.
	for hole := range s.Unknown {
		if s.within(rel, hole) {
			delete(s.Unknown, hole)
		}
	}
	s.Unknown[rel] = why.Error()
}

// unknown reports whether s may not hold what is at rel.
func (s *Snapshot) unknown(rel string) bool {
	for hole := range s.Unknown {
		if s.within(hole, rel) {
			return true
		}
	}
	return false
}

// within reports whether rel is at hole or under it. Git can spell a name
// otherwise than the directory holds it, so a name that differs from the
// hole's only as a file system may take two names for one is the hole's
// when the file system says it leads to the same entry.
func (s *Snapshot) within(hole, rel string) bool {
	if hole == "" {
		return true
	}
	// A directory not read holds what is under it; what its path holds,
	// a directory, was read where it is.
	h, dir := strings.CutSuffix(hole, "/")
	names := strings.Split(strings.TrimSuffix(rel, "/"), "/")
	depth := strings.Count(h, "/") + 1
	if len(names) < depth || dir != (len(names) > depth || strings.HasSuffix(rel, "/")) {
		return false
	}
	lead := strings.Join(names[:depth], "/")
	switch {
	case lead == h:
		return true
	case !dir:
		// Two names of one file, hard links, are two files of the tree.
		return s.oneEntry(lead, h)
	}
	a, err1 := s.stat(lead)
	b, err2 := s.stat(h)
	return err1 == nil && err2 == nil && os.SameFile(a, b)
}

// unsure records in changed every place s or before could not read that
// the other could: what it holds at the other end is not known, so it may
// have changed, and it stands for all it holds, a directory with a
// trailing slash and the tree as "".
func (s *Snapshot) unsure(before *Snapshot, changed map[string]bool) {
	for hole := range s.Unknown {
		if !before.unknown(hole) {
			changed[hole] = true
		}
	}
	for hole := range before.Unknown {
		if !s.unknown(hole) {
			changed[hole] = true
		}
	}
}

// File identifies what a file held when a snapshot was taken (holds).
type File struct {
	// Meta is the file's metadata with its change time, where the file
	// system keeps one.
	Meta string `json:"meta,omitempty"`
	// Sum is a hash of a regular file's bytes or of a symbolic link's
	// target where there is no change time, or where the change time was
	// not settled when the snapshot began: a file system keeps times in
	// steps, so a file written again within the step of its last write
	// keeps its metadata. A missing file is "absent".
	Sum string `json:"sum,omitempty"`
}

// settled is the longest step a supported file system keeps times in,
// FAT's: a change time older than that when a snapshot began cannot be
// that of a later write.
const settled = 2 * time.Second

// holds reports whether g, what a file holds now, is what f, an earlier
// File of it, held: metadata that differ tell a change, settled metadata
// that do not tell none, and otherwise the hashes tell, which the caller
// gives g where f has one.
func (f File) holds(g File) bool {
	switch {
	case f.Meta != g.Meta:
		return false
	case f.Meta != "" && (f.Sum == "" || g.Sum == ""):
		return true
	default:
		return f.Sum == g.Sum
	}
}

// ErrNotGit is returned for a directory in no Git working tree: no
// directory from it up holds .git. That is a fact of the file system, so
// it is found there; Git failing in a working tree, as it does when it is
// missing, does not trust the repository or cannot read it, is an error.
var ErrNotGit = errors.New("not in a Git working tree")

// Take records the working tree under dir. Ignored files are left out.
// prev, an earlier snapshot of it or nil, only saves work.
func Take(dir string, prev *Snapshot) (*Snapshot, error) {
	top, prefix, err := locate(dir)
	if err != nil {
		return nil, err
	}
	s, err := take(top, prefix, prev)
	if err != nil {
		return nil, err
	}
	return s, s.result()
}

// locate returns the working tree dir is in, found as Git finds it by
// default: the nearest directory, from dir up, that holds .git. prefix is
// dir relative to it, with a trailing slash, or "" for the top itself,
// spelled as the directories store it: Git names a file as it found it in
// its directory, and dir may be spelled otherwise. dir has its symbolic
// links resolved, so its parents are the directories above it.
func locate(dir string) (top, prefix string, err error) {
	// The tree is found up from the directory itself, its path with links
	// resolved, which goes up alike on every system.
	var wd string
	if !filepath.IsAbs(dir) {
		if wd, err = os.Getwd(); err != nil {
			return "", "", err
		}
		if wd, err = corpus.Workdir(wd); err != nil {
			return "", "", err
		}
	}
	abs, err := corpus.Resolve(corpus.Abs(wd, dir))
	if err != nil {
		return "", "", err
	}
	for d := abs; ; d = filepath.Dir(d) {
		_, err := os.Lstat(filepath.Join(d, ".git"))
		switch {
		case err == nil:
			if rel, _ := filepath.Rel(d, abs); rel != "." {
				if stored, err := new(corpus.Names).Stored(d, filepath.ToSlash(rel)); err == nil {
					rel = stored
				}
				prefix = filepath.ToSlash(rel) + "/"
			}
			return d, prefix, nil
		case !absent(err):
			return "", "", err
		case filepath.Dir(d) == d:
			return "", "", ErrNotGit
		}
	}
}

// Since returns the files under dir that changed since before, relative to
// dir with forward slashes, in sorted order, and the snapshot to compare
// later ones with. A directory with a trailing slash stands for the files
// under it, which changed but cannot be listed: a nested repository that
// is gone, or whose earlier commit is, and "./" for every file when the
// tree's earlier commit is gone.
//
// Only what both snapshots hold is compared, and what one could not read
// is not taken for absent or for what HEAD holds. A place one of them
// could not read and the other could changed as far as is known, and is
// named as it is, a directory with a trailing slash; one neither could
// read is not named.
func Since(dir string, before *Snapshot) ([]string, *Snapshot, error) {
	if before == nil {
		return nil, nil, fmt.Errorf("no snapshot to compare with")
	}
	top, prefix, err := locate(dir)
	if err != nil {
		return nil, nil, err
	}
	now, err := take(top, prefix, before)
	if err != nil {
		return nil, nil, err
	}
	// Paths of two trees are not paths of one: the tree's top may be found
	// elsewhere, as when a nested repository's .git was removed and the
	// tree above holds the directory. Both are paths with links resolved.
	if now.Top != before.Top {
		return []string{"./"}, now, now.result()
	}
	changed, err := now.since(before)
	if err != nil {
		return nil, nil, err
	}
	// The tree itself stands for every file in it, under prefix too.
	if changed[""] {
		return []string{"./"}, now, now.result()
	}
	// Git can name one file twice, as its index does and as the directory
	// does, and never takes the two for one (gitcmd): below prefix they may
	// read the same.
	within, err := now.under(prefix)
	if err != nil {
		return nil, nil, err
	}
	var out []string
	for rel := range changed {
		if r, ok := within(rel); ok {
			// A place that stands for the directory observed stands for
			// every file in it.
			out = append(out, cmp.Or(r, "./"))
		}
	}
	if slices.Contains(out, "./") {
		out = []string{"./"}
	}
	slices.Sort(out)
	return slices.Compact(out), now, now.result()
}

// under returns a function giving the part of rel, a path Git names in
// the tree, below the directory at prefix, and whether rel is in it. Git
// names a path as its index has it, or as it found it in the directory,
// either of which may differ from prefix where the file system takes two
// names for one, by case or by Unicode normalization. So whether rel is
// below prefix is whether its first names are directories of the tree, as
// Git takes them, following no link (stat), and lead to the directory
// prefix does, as the file system says: never how they are spelled, and
// never a link that leads there. Where prefix is no directory of the tree,
// which files Git names are under it is not known, and that is an error,
// never an empty part.
func (s *Snapshot) under(prefix string) (func(rel string) (string, bool), error) {
	if prefix == "" {
		return func(rel string) (string, bool) { return rel, true }, nil
	}
	depth := strings.Count(prefix, "/")
	dir, err := s.stat(strings.TrimSuffix(prefix, "/"))
	if err == nil && !dir.IsDir() {
		err = &fs.PathError{Op: "observe", Path: filepath.Join(s.Top, filepath.FromSlash(prefix)), Err: syscall.ENOTDIR}
	}
	if err != nil {
		return nil, fmt.Errorf("the directory to observe is not one of the working tree: %w", err)
	}
	same := map[string]bool{}
	return func(rel string) (string, bool) {
		// The lead is rel up to its depth-th slash, which the index, in
		// its order, gives many paths in a row.
		end := 0
		for range depth {
			i := strings.IndexByte(rel[end:], '/')
			if i < 0 {
				return "", false
			}
			end += i + 1
		}
		lead := rel[:end]
		in, ok := same[lead]
		if !ok {
			fi, serr := s.stat(lead[:len(lead)-1])
			in = serr == nil && fi.IsDir() && os.SameFile(fi, dir)
			same[lead] = in
		}
		return rel[end:], in
	}, nil
}

// since returns the files, relative to Top, that changed from before to
// s, in the nested working trees too: those s and before hold, and those
// the commits in between changed anywhere in the tree, which Since keeps
// to the part it was asked about (under).
func (s *Snapshot) since(before *Snapshot) (map[string]bool, error) {
	changed := map[string]bool{}
	// What either snapshot could not read is compared with nothing: Git
	// may not have listed a file there, or listed one it ignores. The
	// comparison below runs as if every place were read, and what it finds
	// there is dropped where its result leaves (known), the one place that
	// rule is kept.
	unknown := func(rel string) bool { return before.unknown(rel) || s.unknown(rel) }
	// A file dirty before is compared by what it holds now: what is at a
	// path that is no longer a file of the tree, which Git ignores, is not
	// one, and the file is gone.
	for rel, f := range before.Dirty {
		var g File
		k, ok := named(s, s, "dirty", s.Dirty, rel)
		if ok {
			g = s.Dirty[k]
		}
		if !ok && !s.holds(rel) {
			g, ok = File{Sum: "absent"}, true
		}
		at := rel
		if ok {
			at = k
		} else {
			var err error
			if g, err = s.file(rel); err != nil {
				s.hide(rel, err)
				continue
			}
		}
		// The metadata it held then were not settled, so they do not tell
		// what it held: it is identified again, by what it holds, and is
		// not known when that cannot be read.
		if f.Meta != "" && f.Sum != "" && g.Meta == f.Meta && g.Sum == "" {
			var err error
			if g, err = s.identify(at, true); err != nil {
				s.hide(rel, err)
				continue
			}
		}
		if !f.holds(g) {
			changed[rel] = true
		}
	}
	// Any other file held what the old HEAD holds. It may hold something
	// else now only if it is dirty now or the commits in between touched it.
	// Being dirty is relative to HEAD, which a commit or reset moves without
	// touching a file, so a file dirty now is settled by the status only
	// when HEAD stayed and the status is conclusive, and otherwise by Git
	// comparing it with the old HEAD.
	var maybe []string
	for rel := range s.Dirty {
		if _, ok := named(s, before, "dirty", before.Dirty, rel); ok {
			continue
		}
		// With HEAD where it was, the status can settle it, unless HEAD may
		// hold the file under another name, which the status, comparing
		// names, takes for another file.
		if before.Head == s.Head && s.differs[rel] && !s.namedOtherwise(rel) {
			changed[rel] = true
		} else {
			maybe = append(maybe, rel)
		}
	}
	// The earlier HEAD is looked up once, and only if something is compared
	// with it. A snapshot holds only its ID: once the repository no longer
	// holds it, as after a garbage collection or with another repository in
	// its place, what the files clean then held is not known, and every file
	// of the tree is reported, as the tree itself ("").
	var old *string
	held := func() (string, error) {
		if old == nil {
			h, ok, err := s.held(before.Head)
			if err != nil {
				return "", err
			}
			if !ok {
				return "", errPastGone
			}
			old = &h
		}
		return *old, nil
	}
	gone := func(err error) (map[string]bool, error) {
		if errors.Is(err, errPastGone) {
			return map[string]bool{"": true}, nil
		}
		return nil, err
	}
	if before.Head != s.Head {
		from, err := held()
		if err != nil {
			return gone(err)
		}
		committed, err := s.between(from)
		if err != nil {
			return nil, err
		}
		// A file clean then and now held each HEAD's, which the commits
		// compared.
		for _, rel := range committed {
			if _, ok := named(s, before, "dirty", before.Dirty, rel); !ok && !s.isDirty(rel) {
				changed[rel] = true
			}
		}
	}
	if len(maybe) > 0 {
		from, err := held()
		if err != nil {
			return gone(err)
		}
		differ, err := s.differFrom(from, maybe)
		if err != nil {
			return nil, err
		}
		for _, rel := range differ {
			changed[rel] = true
		}
	}
	// Each nested repository is compared with itself. One that appeared
	// changed every file it holds, as from a repository with nothing; one
	// that is gone, or whose past is, changed every file under its
	// directory, kept as the directory.
	for path := range before.Nested {
		if s.Nested[path] == nil {
			changed[path] = true
		}
	}
	for path, n := range s.Nested {
		b := before.Nested[path]
		if b == nil {
			b = &Snapshot{Top: n.Top}
		}
		// Git failing in a nested repository leaves that part of the
		// tree unknown, as one it cannot read does.
		inner, err := n.since(b)
		if err != nil {
			s.hide(path, err)
			continue
		}
		for rel := range inner {
			changed[path+rel] = true
		}
	}
	// known: nothing in a place either snapshot could not read, including
	// one found while comparing, is reported; a place only one of them
	// could read is reported as itself (unsure).
	for rel := range changed {
		if unknown(rel) {
			delete(changed, rel)
		}
	}
	s.unsure(before, changed)
	return changed, nil
}

// take records the working tree at top, or the part of it under prefix,
// with two Git processes, and the same again for each repository nested in
// it: every hook that compares runs it.
//
// Git names a path either as its index holds it or, for a file the index
// does not hold, as the directory stores it (gitcmd). Where the file
// system takes two names for one, by case or by Unicode normalization,
// those may differ from prefix and from each other, and Git matches a
// pathspec to them as a string, so no set of pathspecs can be shown to
// name them all. Git is asked about the whole tree, and what is under prefix is
// told by the file system alone (under), before anything is looked at.
//
// What a path holds is decided in one place, look, from the file system
// alone. Git only names paths: the status vouches for a file it compared
// with HEAD and the index, and every other path Git names, where it found
// no file and so names none of what may be there instead, or where Git did
// not look at a file or a repository may be, is looked at. Git does not
// look at a file the index marks as assumed unchanged or to be skipped,
// which it takes to hold what the index does, nor into a submodule's
// directory, which may hold a repository, files, or nothing.
func take(top, prefix string, prev *Snapshot) (*Snapshot, error) {
	s := &Snapshot{Top: top, start: time.Now(), Dirty: map[string]File{}, differs: map[string]bool{}, tracked: map[string]bool{}, indexed: map[string]bool{}, untracked: map[string]bool{}, tags: map[string]string{}}
	// Where the directory above top holds the separator of a list of paths,
	// GIT_CEILING_DIRECTORIES cannot name it (gitWarned), and Git is asked
	// which top it found.
	if strings.ContainsRune(filepath.Dir(top), os.PathListSeparator) {
		cdup, err := git(top, "rev-parse", "--show-cdup")
		if err != nil {
			return nil, err
		}
		if c := strings.TrimSpace(string(cdup)); c != "" {
			return nil, fmt.Errorf("git takes %s for part of the repository at %s", top, c)
		}
	}
	within, err := s.under(prefix)
	if err != nil {
		return nil, err
	}
	s.prefix, s.in = prefix, within
	out, warning, err := gitWarned(top, nil, nil, status("--branch")...)
	if err != nil {
		return nil, err
	}
	// Git lists what it could read and names on stderr each place it could
	// not (account), once, for the whole tree: a place it could not read
	// is a fact that nothing asked later takes back. A file Git cannot read
	// it takes for one that differs from the index, and says nothing: its
	// metadata tells whether it changed.
	// unseen holds the paths to look at, true for those Git names nothing
	// under, which are submodules: what is in a submodule's directory is not
	// the outer repository's to name.
	removed, unseen := map[string]bool{}, map[string]bool{}
	s.headed = removed
	name := func(rel string, gitlinked bool) { unseen[rel] = unseen[rel] || gitlinked }
	for _, e := range strings.Split(string(out), "\x00") {
		var rel string
		var modes []string
		switch {
		case strings.HasPrefix(e, "# branch.oid "):
			if oid := strings.TrimPrefix(e, "# branch.oid "); oid != "(initial)" {
				s.Head = oid
			}
			continue
		case strings.HasPrefix(e, "1 "): // 1 XY sub mH mI mW hH hI path
			rel, modes = field(e, 8), strings.Fields(e)[3:6]
		case strings.HasPrefix(e, "u "): // u XY sub m1 m2 m3 mW h1 h2 h3 path
			rel, modes = field(e, 10), strings.Fields(e)[3:7]
		case strings.HasPrefix(e, "? "):
			rel, modes = e[2:], []string{"100644"}
		}
		if _, in := within(rel); !in || rel == "" {
			continue
		}
		switch {
		case e[0] == '?' && !strings.HasSuffix(rel, "/"):
			s.differs[rel], s.untracked[rel] = true, true
		case e[0] == '1':
			// Exactly one of the index and the working tree differs from
			// what is before it, so the file differs from HEAD; a file
			// removed from the index may still be in the working tree.
			switch x, y := e[2], e[3]; {
			case x == 'D':
				removed[rel] = true
			case (x == '.') != (y == '.'):
				s.differs[rel] = true
			}
		}
		switch dir, ok := strings.CutSuffix(rel, "/"); {
		case ok:
			// Git lists a repository it does not track as one entry.
			name(dir, false)
		case slices.Contains(modes, gitlink):
			name(rel, true)
		default:
			// Where Git found no file, a repository may be, which Git does
			// not name where its index holds a file.
			f, err := s.file(rel)
			if err != nil {
				s.hide(rel, err)
				continue
			}
			s.Dirty[rel] = f
			if f.Sum == "absent" {
				name(rel, false)
			}
		}
	}
	// An untracked file removed from the index may be what HEAD holds.
	for rel := range removed {
		delete(s.differs, rel)
	}
	// The index names the submodules, which the status shows only while
	// they differ, and the files Git does not look at, and holds what is a
	// file of the tree without being dirty.
	out, err = git(top, "ls-files", "--stage", "-v", "-z")
	if err != nil {
		return nil, err
	}
	for _, e := range strings.Split(string(out), "\x00") {
		// tag SP mode SP object SP stage TAB path
		meta, rel, ok := strings.Cut(e, "\t")
		if ok {
			s.indexed[rel] = true
		}
		if _, in := within(rel); !ok || !in {
			continue
		}
		s.tracked[rel], s.headed[rel] = true, true
		f := strings.Fields(meta)
		if f[0] != "H" {
			s.tags[rel] = f[0]
		}
		if f[1] == gitlink || f[0] == "S" || strings.ToUpper(f[0]) != f[0] {
			name(rel, f[1] == gitlink)
		}
	}
	for rel, gitlinked := range unseen {
		s.look(rel, prev, gitlinked)
	}
	s.account(warning)
	return s, nil
}

// status returns the arguments of a status of the whole tree, with more.
// Git reads every directory and every file of rules it needs (gitcmd),
// so that what it could not read it says it could not (account). It does
// not go into a submodule: each nested repository is observed by a
// snapshot of its own, whose Git speaks of it alone, relative to its own
// top.
func status(more ...string) []string {
	return append([]string{"status", "--porcelain=v2", "-z", "--no-renames", "--untracked-files=all", "--ignore-submodules=all"}, more...)
}

// account records in Unknown the places Git said, in said, it could not
// read: one under the directory observed as itself, one that holds that
// directory as all of it, and none elsewhere, each found as under finds
// a path, by what the file system says, never by how Git spells it. Git
// names each place on a line of its own, relative to the top, in one of a
// few forms (unread); a line of another form, or naming a place the file
// system does not show as one that cannot be read, may concern any part
// of the directory, which is then not known at all.
func (s *Snapshot) account(said string) {
	for _, line := range strings.Split(said, "\n") {
		if line = strings.TrimSuffix(line, "\r"); line == "" {
			continue
		}
		if s.refused(line) {
			continue
		}
		place, ok := s.unread(line)
		_, in := s.in(place)
		switch {
		case !ok || s.within(place, s.prefix):
			s.hide(s.prefix, errors.New(line))
		case in:
			s.hide(place, errors.New(line))
		}
	}
}

// unread returns the place a line Git wrote on stderr says it could not
// read, and whether the line is one of the forms that name one and the
// file system confirms it: a directory it could not open below the top, or
// a file of the index, as the index spells it, that it could not examine,
// which the file system cannot examine either, wherever it is. A file of rules it could
// not read names no place: which files Git's rules hold for is Git's to
// know, so the line stays one of another form. A name may hold "': " or
// ": ", so the path ends at the last one.
func (s *Snapshot) unread(line string) (string, bool) {
	const opened = "warning: could not open directory '"
	cannot := func(err error) bool { return err != nil && !absent(err) }
	if dir, ok := strings.CutPrefix(line, opened); ok {
		end := strings.LastIndex(dir, "': ")
		if end < 0 {
			return "", false
		}
		// The top is the whole tree, no place in it.
		if dir = dir[:end]; path.Clean(dir) == "." {
			return "", false
		}
		fi, err := s.stat(strings.TrimSuffix(dir, "/"))
		if err != nil || !fi.IsDir() || !strings.HasSuffix(dir, "/") {
			return "", false
		}
		_, err = fsread.Dir(filepath.Join(s.Top, filepath.FromSlash(dir)))
		return dir, cannot(err)
	}
	end := strings.LastIndex(line, ": ")
	if end < 0 || !s.indexed[line[:end]] {
		return "", false
	}
	_, err := s.stat(line[:end])
	return line[:end], cannot(err)
}

// refused reports whether line is Git saying it does not read a file of
// rules in the tree that is a symbolic link, which it never follows: it
// reads every time what it reads, and nothing there is unread.
func (s *Snapshot) refused(line string) bool {
	const accessed, loop = "warning: unable to access '", "': Too many levels of symbolic links"
	file, named := strings.CutPrefix(line, accessed)
	file, looped := strings.CutSuffix(file, loop)
	if !named || !looped {
		return false
	}
	if base := path.Base(file); base != ".gitignore" && base != ".gitattributes" {
		return false
	}
	fi, err := s.stat(file)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}

// look records what rel holds, from the file system alone, in place of
// whatever Git said of it. A file, or nothing, is listed whatever it is,
// so that the snapshot never takes the path to hold what HEAD does, and
// whether it differs from HEAD is left to Git comparing files; a directory
// holds no file there, and is a repository while it holds .git, as the
// tree itself is (locate).
//
// Which files of a directory are files of the tree is Git's to say, by
// its index and its rules of what to ignore, and the status names them;
// look goes into a directory only within a submodule's, gitlinked, where
// Git names nothing and every file counts.
//
// What cannot be read is recorded in Unknown, the whole repository nested
// at rel when Git fails there: it is a part of the tree, as a directory
// Git cannot read is.
func (s *Snapshot) look(rel string, prev *Snapshot, gitlinked bool) {
	f, err := s.file(rel)
	if err != nil {
		s.hide(rel, err)
		return
	}
	s.Dirty[rel] = f
	delete(s.differs, rel)
	if fi, err := s.stat(rel); absent(err) || err == nil && !fi.IsDir() {
		return
	} else if err != nil {
		s.hide(rel+"/", err)
		return
	}
	dir := filepath.Join(s.Top, filepath.FromSlash(rel))
	_, err = os.Lstat(filepath.Join(dir, ".git"))
	switch {
	case err == nil:
		var p *Snapshot
		if prev != nil {
			p = prev.Nested[rel+"/"]
		}
		n, err := take(dir, "", p)
		if err != nil {
			s.hide(rel+"/", err)
			return
		}
		if s.Nested == nil {
			s.Nested = map[string]*Snapshot{}
		}
		s.Nested[rel+"/"] = n
		return
	case !absent(err):
		s.hide(rel+"/", err)
		return
	}
	if !gitlinked {
		return
	}
	entries, err := fsread.Dir(dir)
	if err != nil {
		s.hide(rel+"/", err)
		return
	}
	for _, e := range entries {
		s.look(rel+"/"+e.Name(), prev, true)
	}
}

// holds reports whether rel is a file of the tree, which Git says: one
// that is dirty, one the index holds, or one a nested repository holds by
// its own index and rules. What else is there Git ignores.
func (s *Snapshot) holds(rel string) bool {
	if _, ok := named(s, s, "dirty", s.Dirty, rel); ok {
		return true
	}
	if _, ok := named(s, s, "tracked", s.tracked, rel); ok {
		return true
	}
	// Which repository a path is in is the file system's to say, as for
	// the corpus (under): Git names the repository as the directory gives
	// it and a path as the index may, in another case or normalization.
	for dir, n := range s.Nested {
		in, ok := s.inside[dir]
		if !ok {
			in, _ = s.under(dir)
			if s.inside == nil {
				s.inside = map[string]func(string) (string, bool){}
			}
			s.inside[dir] = in
		}
		if in == nil {
			continue
		}
		if inner, ok := in(rel); ok {
			return n.holds(inner)
		}
	}
	return false
}

// stat describes what is at rel in the tree, as os.Lstat does, except that
// nothing is there under a path that is not a directory of the tree, a
// symbolic link to a directory included: the operating system follows a
// link on the way to a path, and Git does not, so a file reached through
// one is not a file of the tree. Which paths are directories is found once
// for a snapshot.
func (s *Snapshot) stat(rel string) (fs.FileInfo, error) {
	if dir := path.Dir(rel); dir != "." {
		is, ok := s.dirs[dir]
		if !ok {
			fi, err := s.stat(dir)
			switch {
			case err == nil:
				is = fi.IsDir()
			case !absent(err):
				return nil, err
			}
			if s.dirs == nil {
				s.dirs = map[string]bool{}
			}
			s.dirs[dir] = is
		}
		if !is {
			return nil, fs.ErrNotExist
		}
	}
	return os.Lstat(filepath.Join(s.Top, filepath.FromSlash(rel)))
}

// absent reports whether err says that nothing is at a path: the path, or
// a directory on the way to it, is not there or is not a directory. Any
// other error leaves what is there unknown.
func absent(err error) bool { return corpus.Absent(err) }

// gitlink is the mode of a submodule's entry, which holds a commit of
// another repository rather than a file.
const gitlink = "160000"

// isFile reports whether an entry of mode holds a file: anything but a
// submodule or nothing (000000).
func isFile(mode string) bool { return mode != gitlink && strings.Trim(mode, "0") != "" }

// field returns what follows the first n space-separated fields of e.
func field(e string, n int) string {
	parts := strings.SplitN(e, " ", n+1)
	if len(parts) <= n {
		return ""
	}
	return parts[n]
}

// file identifies what rel holds now. A file that is not there, or a
// directory, such as a repository nested there, is "absent"; a file that
// could not be examined was not observed, so it is an error, not a state
// of the file: a snapshot that held it would make two different contents
// look the same. The caller keeps the file as unknown (hide).
func (s *Snapshot) file(rel string) (File, error) { return s.identify(rel, false) }

// identify is file, which, with hashed, hashes what the file holds
// whatever its change time, and fails when it cannot: a hash that is
// asked for is what the file is compared by, which its metadata cannot
// stand for.
func (s *Snapshot) identify(rel string, hashed bool) (File, error) {
	path := filepath.Join(s.Top, filepath.FromSlash(rel))
	fi, err := s.stat(rel)
	if absent(err) {
		return File{Sum: "absent"}, nil
	}
	if err != nil {
		return File{}, err
	}
	if fi.IsDir() {
		return File{Sum: "absent"}, nil
	}
	meta, changed, err := metadata(path, fi)
	if absent(err) {
		return File{Sum: "absent"}, nil
	}
	if err != nil {
		return File{}, err
	}
	if meta != "" && !hashed && changed.Before(s.start.Add(-settled)) {
		return File{Meta: meta}, nil
	}
	// A file gone since it was examined is absent, and one that cannot be
	// read is told by its metadata alone, as it would be once they settle,
	// unless its hash was asked for.
	switch sum, err := hash(path, fi); {
	case err == nil:
		return File{Meta: meta, Sum: sum}, nil
	case absent(err):
		return File{Sum: "absent"}, nil
	case meta != "" && !hashed:
		return File{Meta: meta}, nil
	default:
		return File{}, err
	}
}

// hash returns the hash of what the file at path, of which fi tells, holds.
func hash(path string, fi os.FileInfo) (string, error) {
	h := sha256.New()
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		io.WriteString(h, "link\x00"+target)
	case fi.Mode().IsRegular():
		f, err := fsread.Open(path, fi)
		if err != nil {
			return "", err
		}
		defer f.Close()
		io.WriteString(h, "file\x00")
		if _, err := io.Copy(h, f); err != nil {
			return "", err
		}
	default:
		io.WriteString(h, "other\x00"+fi.Mode().String())
	}
	// The mode is part of the content: chmod +x is a change.
	io.WriteString(h, "\x00"+fi.Mode().String())
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s *Snapshot) isDirty(rel string) bool {
	_, ok := named(s, s, "dirty", s.Dirty, rel)
	return ok
}

// named returns the name in m, of the snapshot of, that is rel, or that
// leads now, in the tree of s, to the file rel leads to. Git can name one
// file otherwise from one observation to the next, and in its status and
// its index: as the index holds it, as a directory gives it, or after a
// directory was renamed in case or normalization, which a file system may
// take for the same name. Whether two names are one file is the file
// system's to say (os.SameFile); folding them only finds the names to ask
// about, so a name it misses is only taken for another file.
func named[V any](s, of *Snapshot, kind string, m map[string]V, rel string) (string, bool) {
	if _, ok := m[rel]; ok {
		return rel, true
	}
	if ks := others(s, of, kind, m, rel); len(ks) > 0 {
		return ks[0], true
	}
	return "", false
}

// others returns the names in m other than rel that lead now, in the tree
// of s, to the file rel leads to (named).
func others[V any](s, of *Snapshot, kind string, m map[string]V, rel string) []string {
	if len(m) == 0 {
		return nil
	}
	if of.folds[kind] == nil {
		if of.folds == nil {
			of.folds = map[string]map[string][]string{}
		}
		index := map[string][]string{}
		for k := range m {
			f := fold(k)
			index[f] = append(index[f], k)
		}
		of.folds[kind] = index
	}
	// Folding only finds the names to ask the file system about, in every
	// directory alike, since a file system may fold case in one directory
	// and not another; a name it misses is taken for another file, which
	// at most reports a change that did not happen.
	var out []string
	for _, k := range of.folds[kind][fold(rel)] {
		if k != rel && s.oneEntry(rel, k) {
			out = append(out, k)
		}
	}
	return out
}

// oneEntry reports whether a and b, two paths of the tree, spell one
// entry of one directory: their directories are one (os.SameFile), and
// the directory holds one entry for both names. Two entries of one file,
// hard links, are two files of the tree, as they are to Git.
func (s *Snapshot) oneEntry(a, b string) bool {
	da, db := path.Dir(a), path.Dir(b)
	if da != db {
		x, err1 := s.stat(da)
		y, err2 := s.stat(db)
		if da == "." || db == "." || err1 != nil || err2 != nil || !os.SameFile(x, y) {
			return false
		}
	}
	ea, ok := s.entry(da, path.Base(a))
	if !ok {
		return false
	}
	eb, ok := s.entry(db, path.Base(b))
	return ok && ea == eb
}

// entry returns the name the directory at dir stores for name: name if it
// holds an entry so named, or else the one entry it holds that the file
// system takes name for, which leads to the same file.
func (s *Snapshot) entry(dir, name string) (string, bool) {
	names, ok := s.listed[dir]
	if !ok {
		entries, err := fsread.Dir(filepath.Join(s.Top, filepath.FromSlash(dir)))
		if err != nil {
			return "", false
		}
		names = map[string]bool{}
		for _, e := range entries {
			names[e.Name()] = true
		}
		if s.listed == nil {
			s.listed = map[string]map[string]bool{}
		}
		s.listed[dir] = names
	}
	if names[name] {
		return name, true
	}
	fi, err := s.stat(path.Join(dir, name))
	if err != nil {
		return "", false
	}
	found := ""
	for e := range names {
		if fold(e) != fold(name) {
			continue
		}
		if fe, err := s.stat(path.Join(dir, e)); err == nil && os.SameFile(fi, fe) {
			if found != "" {
				return "", false
			}
			found = e
		}
	}
	return found, found != ""
}

// namedOtherwise reports whether HEAD may hold the file at rel under
// another name: whether one in the index or staged to be removed from it
// leads to the same file.
func (s *Snapshot) namedOtherwise(rel string) bool {
	return len(others(s, s, "headed", s.headed, rel)) > 0
}

// fold writes a name as it is without regard to case or Unicode
// normalization, to find the names a file system may take for one. It
// only finds names to ask the file system about, and decides nothing: a
// name it misses is taken for another file, which at most reports a
// change that did not happen.
func fold(name string) string {
	return strings.ToLower(norm.NFC.String(name))
}

// differFrom returns those of rels, relative to Top, whose file in the
// working tree differs from what the commit from holds, as Git compares
// them: with its filters, modes and symbolic links, so a difference those
// leave out, such as line endings a filter normalizes, is none. Only rels
// are put in a throwaway index of from, so Git reads only their files, and
// the repository's index and Git directory are left as they were. A file from does
// not hold differs if it is there now; from is "" for no commit, which
// holds nothing.
func (s *Snapshot) differFrom(from string, rels []string) ([]string, error) {
	want := make(map[string]bool, len(rels))
	for _, rel := range rels {
		want[rel] = true
	}
	// The files from holds, by path, as ls-tree lists them, each taken to
	// every name it is asked for that leads to the same file (named): the
	// commit can name a file otherwise than the index and the status, and
	// they can name it twice.
	held, asked := map[string]string{}, map[string][]string{}
	var asking Snapshot // the fold index of want, for this call only
	if from != "" {
		// The whole commit is listed: Git matches a pathspec to its names
		// as a string after rewriting it by its settings, so a file named
		// in the commit otherwise than here would be left out (take).
		out, err := git(s.Top, "ls-tree", "-r", "-z", "--full-tree", from)
		if err != nil {
			return nil, err
		}
		for _, e := range strings.Split(string(out), "\x00") {
			// mode SP type SP object TAB path
			meta, k, ok := strings.Cut(e, "\t")
			if !ok || !isFile(strings.Fields(meta)[0]) {
				continue
			}
			for _, rel := range append(others(s, &asking, "want", want, k), k) {
				if want[rel] {
					held[rel] = e
					asked[k] = append(asked[k], rel)
				}
			}
		}
	}
	// A file that is on one side only differs; Git compares the files on
	// both.
	var out []string
	var entries strings.Builder
	written := map[string]bool{}
	for _, rel := range rels {
		f, ok := s.Dirty[rel]
		if !ok {
			var err error
			if f, err = s.file(rel); err != nil {
				s.hide(rel, err)
				continue
			}
		}
		e, inFrom := held[rel]
		switch there := f.Sum != "absent"; {
		case there && inFrom:
			if !written[e] {
				entries.WriteString(e + "\x00")
				written[e] = true
			}
		case there || inFrom:
			out = append(out, rel)
		}
	}
	if entries.Len() == 0 {
		return out, nil
	}
	tmp, err := os.MkdirTemp("", "chroniclr-index-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	index := "GIT_INDEX_FILE=" + filepath.Join(tmp, "index")
	if _, err := gitWith(s.Top, []string{index}, strings.NewReader(entries.String()), "update-index", "-z", "--index-info"); err != nil {
		return nil, err
	}
	// The index holds no stat data, so Git compares every file it holds
	// once it is refreshed, and only then; it reads the files of rules in
	// the working tree to compare.
	_, said, err := gitWarned(s.Top, []string{index}, nil, "update-index", "-q", "--ignore-submodules", "--refresh")
	if err != nil {
		return nil, err
	}
	s.account(said)
	diff, said, err := gitWarned(s.Top, []string{index}, nil, "diff-files", "--name-only", "-z", "--ignore-submodules=all")
	if err != nil {
		return nil, err
	}
	s.account(said)
	for _, k := range strings.Split(string(diff), "\x00") {
		if rels, ok := asked[k]; ok {
			out = append(out, rels...)
		} else if k != "" {
			out = append(out, k)
		}
	}
	return out, nil
}

// errPastGone says that the commit an earlier snapshot was taken at is no
// longer in the repository.
var errPastGone = errors.New("the earlier commit is gone")

// held returns the commit from, "" being no commit, and whether the
// repository still holds it. A commit that is gone, as after a reset and a
// garbage collection, or with another repository in the place of the one
// it was in, is not taken for no commit: what it held is not known. Git
// says so on stdout, in the answer it was asked for; failing to answer is
// an error.
func (s *Snapshot) held(from string) (string, bool, error) {
	if from == "" {
		return "", true, nil
	}
	out, err := gitWith(s.Top, nil, strings.NewReader(from+"\n"), "cat-file", "--batch-check")
	if err != nil {
		return "", false, fmt.Errorf("cannot tell whether commit %s is still in the repository: %w", from, err)
	}
	switch f := strings.Fields(string(out)); {
	case len(f) == 2 && f[1] == "missing":
		return "", false, nil
	case len(f) == 3 && f[1] == "commit":
		return from, true, nil
	default:
		return "", false, fmt.Errorf("cannot tell whether commit %s is still in the repository: git cat-file said %q", from, out)
	}
}

// between returns the files, relative to Top, that differ between the
// commit from and HEAD, in the whole tree: Git compares two commits by the
// trees that differ, so the whole costs what the changes do, and paths
// are not narrowed by how they are spelled (under). No commit, from "", is compared as an
// empty tree: every file of the other side differs. No empty tree is named,
// since its ID depends on the repository's object format.
func (s *Snapshot) between(from string) ([]string, error) {
	// A path differs as a file where either commit holds a file there: a
	// submodule's entry is not one, its files are its repository's.
	var rels []string
	switch to := s.Head; {
	case from == "" && to == "":
		return nil, nil
	case from == "" || to == "":
		out, err := git(s.Top, "ls-tree", "-r", "-z", "--full-tree", from+to)
		if err != nil {
			return nil, err
		}
		for _, e := range strings.Split(string(out), "\x00") {
			// mode SP type SP object TAB path
			if meta, rel, ok := strings.Cut(e, "\t"); ok && isFile(strings.Fields(meta)[0]) {
				rels = append(rels, rel)
			}
		}
	default:
		out, err := git(s.Top, "diff-tree", "-r", "-z", "--no-abbrev", from, to)
		if err != nil {
			return nil, err
		}
		// :mode mode object object status NUL path NUL, for each path. A
		// file the commits name otherwise, renamed in case or normalization
		// only, is gone under one name and added under the other, holding
		// the same: it did not change if the two names lead to one file
		// now (named), which only a file system taking them for one says.
		// The names to is at are those of the index and those staged to be
		// removed from it (headed); from also had those it removed.
		type side struct{ rel, in, held string }
		var once []side
		gone := map[string]bool{}
		parts := strings.Split(string(out), "\x00")
		for i := 0; i+1 < len(parts); i += 2 {
			f := strings.Fields(strings.TrimPrefix(parts[i], ":"))
			if len(f) < 5 || !isFile(f[0]) && !isFile(f[1]) {
				continue
			}
			rel := parts[i+1]
			rels = append(rels, rel)
			switch f[4] {
			case "A":
				once = append(once, side{rel, from, f[1] + " " + f[3]})
			case "D":
				once = append(once, side{rel, to, f[0] + " " + f[2]})
				gone[rel] = true
			}
		}
		// A file one commit names and the other does not may be one the
		// other holds under another name, as after a rename in case or
		// normalization: it did not change if the other holds the same
		// there, under a name leading to the same file now.
		listed := map[string]map[string]string{}
		same := map[string]bool{}
		var removing Snapshot // the fold index of gone, for this call only
		for _, o := range once {
			for _, k := range append(others(s, s, "headed", s.headed, o.rel), others(s, &removing, "gone", gone, o.rel)...) {
				if listed[o.in] == nil {
					if listed[o.in], err = s.tree(o.in); err != nil {
						return nil, err
					}
				}
				if listed[o.in][k] == o.held {
					same[o.rel] = true
				}
			}
		}
		rels = slices.DeleteFunc(rels, func(rel string) bool { return same[rel] })
	}
	return rels, nil
}

// tree returns what commit holds, as mode and object by path.
func (s *Snapshot) tree(commit string) (map[string]string, error) {
	out, err := git(s.Top, "ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		return nil, err
	}
	held := map[string]string{}
	for _, e := range strings.Split(string(out), "\x00") {
		// mode SP type SP object TAB path
		if meta, rel, ok := strings.Cut(e, "\t"); ok {
			if f := strings.Fields(meta); len(f) == 3 {
				held[rel] = f[0] + " " + f[2]
			}
		}
	}
	return held, nil
}

func git(dir string, args ...string) ([]byte, error) { return gitWith(dir, nil, nil, args...) }

// gitWith runs Git at dir, the top of a working tree, with env added and
// stdin, if any. Git runs at the top, so that no setting of how paths are
// shown relative to where Git runs, such as diff.relative, applies; every
// path given to it and read from it is relative to the top. It runs as
// gitcmd sets it up: it takes no Git variable of the environment it was
// started in, reads paths as files and takes no optional lock.
func gitWith(dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	out, _, err := gitWarned(dir, env, stdin, args...)
	return out, err
}

// gitWarned is gitWith, which also returns what Git said on stderr when it
// succeeded.
func gitWarned(dir string, env []string, stdin io.Reader, args ...string) ([]byte, string, error) {
	cmd := gitcmd.Command(dir, args...)
	// Git finds the repository at dir or nowhere: where dir holds no
	// repository Git takes for one, such as an empty .git, Git fails rather
	// than answer of one above, whose paths are not relative to dir.
	cmd.Env = append(append(cmd.Env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir)), env...)
	cmd.Stdin = stdin
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	said := strings.TrimSpace(stderr.String())
	if err != nil {
		// The exit stays inspectable; what Git said goes with it.
		return nil, "", fmt.Errorf("git %s: %w: %s", subcommand(args), err, said)
	}
	return out, said, nil
}

// subcommand names the Git command args run, past the options before it.
func subcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-c":
			i++
		case !strings.HasPrefix(args[i], "-"):
			return args[i]
		}
	}
	return ""
}
