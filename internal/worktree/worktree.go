// Package worktree tells which files of a Git working tree changed between
// two moments, whatever changed them: an edit tool, a shell command, a
// script or a subagent.
//
// A snapshot holds HEAD and, for every file that differs from HEAD or is
// untracked, what identifies its content. A file that was clean and is
// still clean, with HEAD unchanged, did not change; every other file is
// compared, and the files that commits in between touched are added.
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
	for rel, f := range before.Dirty {
		g, ok := now.Dirty[rel]
		if !ok {
			// Clean now: compare with what the file holds.
			if g, err = now.file(rel); err != nil {
				return nil, nil, err
			}
		}
		if g != f {
			changed[rel] = true
		}
	}
	for rel := range now.Dirty {
		if _, ok := before.Dirty[rel]; !ok {
			changed[rel] = true
		}
	}
	if before.Head != now.Head {
		committed, err := now.between(dir, before.Head)
		if err != nil {
			return nil, nil, err
		}
		// The commits speak only for files clean before, whose content was
		// the old HEAD's. A file dirty before was compared above by what it
		// holds, so committing a change already observed changes nothing.
		for _, rel := range committed {
			if _, ok := before.Dirty[rel]; !ok {
				changed[rel] = true
			}
		}
	}
	out := make([]string, 0, len(changed))
	for rel := range changed {
		out = append(out, rel)
	}
	slices.Sort(out)
	return out, now, nil
}

// take records the working tree under dir, whose top is top, with one Git
// process: every hook that compares runs it.
func take(dir, top string) (*Snapshot, error) {
	// Paths are relative to the top of the working tree, whatever dir is.
	out, err := git(dir, "status", "--porcelain=v2", "--branch", "-z", "--no-renames", "--untracked-files=all", "--ignore-submodules=all", "--", ".")
	if err != nil {
		return nil, err
	}
	s := &Snapshot{Top: top, Dirty: map[string]File{}}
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
		case strings.HasPrefix(e, "u "): // u XY sub m1 m2 m3 mW h1 h2 h3 path
			rel = field(e, 10)
		case strings.HasPrefix(e, "? "):
			rel = e[2:]
		}
		if rel == "" {
			continue
		}
		if s.Dirty[rel], err = s.file(rel); err != nil {
			return nil, err
		}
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

// between returns the files under dir that differ between the commit from
// and HEAD. A commit that no longer exists, or none at all, is compared as
// an empty tree: every file of the other side differs. No empty tree is
// named, since its ID depends on the repository's object format.
func (s *Snapshot) between(dir, from string) ([]string, error) {
	if from != "" {
		if _, err := git(dir, "cat-file", "-e", from+"^{commit}"); err != nil {
			// Only Git saying the commit is not there means it is gone.
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				return nil, err
			}
			from = ""
		}
	}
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

func git(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.quotePath=false"}, args...)...)
	// Status may refresh the index; it must not wait for or take a lock
	// another Git process holds.
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	return cmd.Output()
}
