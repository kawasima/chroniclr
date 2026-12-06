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
// Two snapshots show the difference between two moments, not the history
// between them: a file changed and restored between them is not seen.
package worktree

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Snapshot is the state of the part of a working tree under one directory.
type Snapshot struct {
	// Top is the absolute path of the working tree.
	Top string `json:"top"`
	// Head is the commit HEAD named, or "" before the first commit.
	Head string `json:"head,omitempty"`
	// Dirty maps each modified, deleted or untracked file, relative to Top
	// with forward slashes, to what it holds.
	Dirty map[string]File `json:"dirty,omitempty"`
	// differs holds the dirty files that Git's status alone shows to hold
	// something other than HEAD does. It is not kept: it is only true of
	// this HEAD.
	differs map[string]bool
}

// File identifies what a file held when a snapshot was taken. Two Files
// are the same content exactly when they are equal.
type File struct {
	// Meta is the file's metadata with its change time, where the file
	// system keeps one.
	Meta string `json:"meta,omitempty"`
	// Sum, where there is no change time, is a hash of a regular file's
	// bytes or of a symbolic link's target. A missing file is "absent".
	Sum string `json:"sum,omitempty"`
}

// ErrNotGit is returned when Git cannot be used in a directory: Git is not
// installed, or Git refused, as it does outside a working tree or in one
// it does not trust. It is told by how Git failed, not by its message,
// which depends on the locale. Any other error may pass.
var ErrNotGit = errors.New("cannot use Git here")

// Take records the working tree under dir. Ignored files are left out.
func Take(dir string) (*Snapshot, error) {
	top, err := git(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		var exit *exec.ExitError
		if errors.Is(err, exec.ErrNotFound) || errors.As(err, &exit) {
			return nil, ErrNotGit
		}
		return nil, err
	}
	return take(dir, strings.TrimSpace(string(top)))
}

// Retake records the working tree under dir again, whose top before
// found: a repository does not move, so Git need not be asked where it
// starts. It is Take when before is nil.
func Retake(dir string, before *Snapshot) (*Snapshot, error) {
	if before == nil {
		return Take(dir)
	}
	return take(dir, before.Top)
}

// Since returns the files under dir that changed since before, relative to
// the top of the working tree with forward slashes, in sorted order, and a
// snapshot of now to compare later ones with.
func Since(dir string, before *Snapshot) ([]string, *Snapshot, error) {
	if before == nil {
		return nil, nil, fmt.Errorf("no snapshot to compare with")
	}
	now, err := take(dir, before.Top)
	if err != nil {
		return nil, nil, err
	}
	changed := map[string]bool{}
	// A file dirty before is compared by what it holds.
	for rel, f := range before.Dirty {
		g, ok := now.Dirty[rel]
		if !ok {
			if g, err = now.file(rel); err != nil {
				return nil, nil, err
			}
		}
		if g != f {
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
	for rel := range now.Dirty {
		if _, ok := before.Dirty[rel]; ok {
			continue
		}
		// With HEAD where it was, the status can settle it.
		if before.Head == now.Head && now.differs[rel] {
			changed[rel] = true
		} else {
			maybe = append(maybe, rel)
		}
	}
	// The earlier HEAD is looked up once, and only if something is compared
	// with it.
	if before.Head == now.Head && len(maybe) == 0 {
		return sorted(changed), now, nil
	}
	old, err := now.held(before.Head)
	if err != nil {
		return nil, nil, err
	}
	if before.Head != now.Head {
		committed, err := now.between(dir, old)
		if err != nil {
			return nil, nil, err
		}
		// A file clean then and now held each HEAD's, which the commits
		// compared.
		for _, rel := range committed {
			if _, ok := before.Dirty[rel]; !ok && !now.isDirty(rel) {
				changed[rel] = true
			}
		}
	}
	if len(maybe) > 0 {
		differ, err := now.differFrom(old, maybe)
		if err != nil {
			return nil, nil, err
		}
		for _, rel := range differ {
			changed[rel] = true
		}
	}
	return sorted(changed), now, nil
}

func sorted(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for rel := range set {
		out = append(out, rel)
	}
	slices.Sort(out)
	return out
}

// take records the working tree under dir, whose top is top, with one Git
// process: every hook that compares runs it.
func take(dir, top string) (*Snapshot, error) {
	// Paths are relative to the top of the working tree, whatever dir is.
	out, err := git(dir, "status", "--porcelain=v2", "--branch", "-z", "--no-renames", "--untracked-files=all", "--ignore-submodules=all", "--", ".")
	if err != nil {
		return nil, err
	}
	s := &Snapshot{Top: top, Dirty: map[string]File{}, differs: map[string]bool{}}
	removed := map[string]bool{}
	for _, e := range strings.Split(string(out), "\x00") {
		var rel string
		switch {
		case strings.HasPrefix(e, "# branch.oid "):
			if oid := strings.TrimPrefix(e, "# branch.oid "); oid != "(initial)" {
				s.Head = oid
			}
			continue
		case strings.HasPrefix(e, "1 "): // 1 XY sub mH mI mW hH hI path
			rel = field(e, 8)
			// Exactly one of the index and the working tree differs from
			// what is before it, so the file differs from HEAD; a file
			// removed from the index may still be in the working tree.
			x, y := e[2], e[3]
			switch {
			case x == 'D':
				removed[rel] = true
			case (x == '.') != (y == '.'):
				s.differs[rel] = true
			}
		case strings.HasPrefix(e, "u "): // u XY sub m1 m2 m3 mW h1 h2 h3 path
			rel = field(e, 10)
		case strings.HasPrefix(e, "? "):
			rel = e[2:]
			s.differs[rel] = true
		}
		if rel == "" {
			continue
		}
		if s.Dirty[rel], err = s.file(rel); err != nil {
			return nil, err
		}
	}
	// An untracked file removed from the index may be what HEAD holds.
	for rel := range removed {
		delete(s.differs, rel)
	}
	return s, nil
}

// field returns what follows the first n space-separated fields of e.
func field(e string, n int) string {
	parts := strings.SplitN(e, " ", n+1)
	if len(parts) <= n {
		return ""
	}
	return parts[n]
}

// file identifies what rel holds now. A file that is not there is
// "absent"; a file that could not be examined was not observed, so it is an
// error, not a state of the file: a snapshot that held it would make two
// different contents look the same.
func (s *Snapshot) file(rel string) (File, error) {
	path := filepath.Join(s.Top, filepath.FromSlash(rel))
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return File{Sum: "absent"}, nil
	}
	if err != nil {
		return File{}, err
	}
	meta, err := metadata(path, fi)
	if errors.Is(err, fs.ErrNotExist) {
		return File{Sum: "absent"}, nil
	}
	if err != nil {
		return File{}, err
	}
	if meta != "" {
		return File{Meta: meta}, nil
	}
	h := sha256.New()
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(path)
		if err != nil {
			return File{}, err
		}
		io.WriteString(h, "link\x00"+target)
	case fi.Mode().IsRegular():
		f, err := os.Open(path)
		if err != nil {
			return File{}, err
		}
		defer f.Close()
		io.WriteString(h, "file\x00")
		if _, err := io.Copy(h, f); err != nil {
			return File{}, err
		}
	default:
		io.WriteString(h, "other\x00"+fi.Mode().String())
	}
	// The mode is part of the content: chmod +x is a change.
	io.WriteString(h, "\x00"+fi.Mode().String())
	return File{Sum: hex.EncodeToString(h.Sum(nil))}, nil
}

func (s *Snapshot) isDirty(rel string) bool {
	_, ok := s.Dirty[rel]
	return ok
}

// ownIndex keeps the repository's settings for how an index is kept away
// from the throwaway index differFrom makes, which is not the repository's.
// They would mark its entries as assumed unchanged (core.ignoreStat), so
// that Git compares nothing; write shared index files into the repository
// (core.splitIndex); or take what a file system monitor or cache says for
// files never compared (core.fsmonitor, core.untrackedCache, index.sparse).
// The settings that say what a file holds, such as core.fileMode,
// core.symlinks, line endings and filters, stay the repository's: they are
// what Git compares by.
var ownIndex = []string{"-c", "core.ignoreStat=false", "-c", "core.splitIndex=false", "-c", "core.fsmonitor=false",
	"-c", "core.untrackedCache=false", "-c", "index.sparse=false"}

// maxPathArgs bounds the bytes of paths named on one command line, well
// under the shortest limit, Windows' 32,767 characters.
const maxPathArgs = 16 << 10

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
	var entries strings.Builder
	if from != "" {
		// Only the files compared are listed, unless naming them would make
		// the command line too long for some systems.
		args := []string{"ls-tree", "-r", "-z", "--full-tree", from}
		if n := len(strings.Join(rels, " ")); n < maxPathArgs {
			args = append(append(args, "--"), rels...)
		}
		out, err := git(s.Top, args...)
		if err != nil {
			return nil, err
		}
		for _, e := range strings.Split(string(out), "\x00") {
			// mode SP type SP object TAB path; a submodule is not looked at.
			meta, rel, ok := strings.Cut(e, "\t")
			if !ok || !want[rel] || strings.Contains(meta, " commit ") {
				continue
			}
			delete(want, rel)
			entries.WriteString(e + "\x00")
		}
	}
	var out []string
	// What from does not hold differs if it is there now.
	for rel := range want {
		f, err := s.file(rel)
		if err != nil {
			return nil, err
		}
		if f.Sum != "absent" {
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
	update := append(slices.Clone(ownIndex), "update-index", "-z", "--index-info")
	if _, err := gitWith(s.Top, []string{index}, strings.NewReader(entries.String()), update...); err != nil {
		return nil, err
	}
	diff, err := gitWith(s.Top, []string{index}, nil, append(slices.Clone(ownIndex), "diff", "--name-only", "-z", "--no-renames", "--ignore-submodules=all")...)
	if err != nil {
		return nil, err
	}
	for _, rel := range strings.Split(string(diff), "\x00") {
		if rel != "" {
			out = append(out, rel)
		}
	}
	return out, nil
}

// held returns the commit from if the repository still holds it, and ""
// if Git says it does not, as after a reset and a garbage collection: a
// commit that is gone is compared as no commit, which holds nothing. Git
// failing to say is not the commit being gone, and is an error. cat-file -e
// says an object is missing by exiting 1 with nothing on stderr; from is a
// full object name, so its format is valid.
func (s *Snapshot) held(from string) (string, error) {
	if from == "" {
		return "", nil
	}
	_, err := git(s.Top, "cat-file", "-e", from)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return from, nil
	case errors.As(err, &exit) && exit.ExitCode() == 1 && len(exit.Stderr) == 0:
		return "", nil
	default:
		return "", fmt.Errorf("cannot tell whether commit %s is still in %s: %w", from, s.Top, err)
	}
}

// between returns the files under dir that differ between the commit from
// and HEAD. No commit, from "", is compared as an empty tree: every file of
// the other side differs. No empty tree is named, since its ID depends on
// the repository's object format.
func (s *Snapshot) between(dir, from string) ([]string, error) {
	var out []byte
	var err error
	switch to := s.Head; {
	case from == "" && to == "":
		return nil, nil
	case from == "" || to == "":
		out, err = git(dir, "ls-tree", "-r", "--name-only", "-z", "--full-name", from+to, "--", ".")
	default:
		out, err = git(dir, "diff", "--name-only", "-z", "--no-renames", from, to, "--", ".")
	}
	if err != nil {
		return nil, err
	}
	var rels []string
	for _, rel := range strings.Split(string(out), "\x00") {
		if rel != "" {
			rels = append(rels, rel)
		}
	}
	return rels, nil
}

func git(dir string, args ...string) ([]byte, error) { return gitWith(dir, nil, nil, args...) }

// gitWith runs Git in dir with env added and stdin, if any.
func gitWith(dir string, env []string, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.quotePath=false"}, args...)...)
	// Status may refresh the index; it must not wait for or take a lock
	// another Git process holds.
	// Paths given to Git are files, never patterns: a file named
	// ":(glob)x" is that file.
	cmd.Env = append(append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_LITERAL_PATHSPECS=1"), env...)
	cmd.Stdin = stdin
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		// The exit stays inspectable; what Git said goes with it.
		err = fmt.Errorf("git %s: %w: %s", subcommand(args), err, strings.TrimSpace(string(exit.Stderr)))
	}
	return out, err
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
