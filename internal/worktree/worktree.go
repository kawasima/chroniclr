// Package worktree tells which files of a Git working tree changed between
// two moments, whatever changed them: an edit tool, a shell command, a
// script or a subagent.
//
// A snapshot holds HEAD and, for every file that differs from HEAD or is
// untracked, a signature of its metadata. A file that was clean and is
// still clean, with HEAD unchanged, did not change; everything else is
// compared by signature, and the files that commits in between touched are
// added. Signatures are metadata, not content: a rewrite with the same
// bytes counts as a change.
package worktree

import (
	"bytes"
	"errors"
	"fmt"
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
	// with forward slashes, to its signature.
	Dirty map[string]string `json:"dirty,omitempty"`
}

// ErrNotGit is returned for a directory outside any Git working tree.
var ErrNotGit = errors.New("not in a Git working tree")

// Take records the working tree under dir. Ignored files are left out.
func Take(dir string) (*Snapshot, error) {
	top, err := git(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, ErrNotGit
	}
	return take(dir, strings.TrimSpace(string(top)))
}

// take records the working tree under dir, whose top is top, with one Git
// process: each hook that compares runs it, so it is kept to one.
func take(dir, top string) (*Snapshot, error) {
	// Paths are relative to the top of the working tree, whatever dir is.
	out, err := git(dir, "status", "--porcelain=v2", "--branch", "-z", "--no-renames", "--untracked-files=all", "--ignore-submodules=all", "--", ".")
	if err != nil {
		return nil, err
	}
	s := &Snapshot{Top: top, Dirty: map[string]string{}}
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
		if rel != "" {
			s.Dirty[rel] = s.signature(rel)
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
	for rel, sig := range before.Dirty {
		if now.signature(rel) != sig {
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
			return nil, now, err
		}
		for _, rel := range committed {
			changed[rel] = true
		}
	}
	out := make([]string, 0, len(changed))
	for rel := range changed {
		out = append(out, rel)
	}
	slices.Sort(out)
	return out, now, nil
}

// between returns the files under dir that differ between the commit from
// and HEAD. A commit that no longer exists, or none at all, compares with
// the empty tree.
func (s *Snapshot) between(dir, from string) ([]string, error) {
	const emptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	if from == "" {
		from = emptyTree
	} else if _, err := git(dir, "cat-file", "-e", from+"^{commit}"); err != nil {
		from = emptyTree
	}
	to := s.Head
	if to == "" {
		to = emptyTree
	}
	out, err := git(dir, "diff", "--name-only", "-z", "--no-renames", from, to, "--", ".")
	if err != nil {
		return nil, err
	}
	var rels []string
	for _, rel := range bytes.Split(out, []byte{0}) {
		if len(rel) > 0 {
			rels = append(rels, string(rel))
		}
	}
	return rels, nil
}

// signature describes a file's metadata now; a missing file has its own.
func (s *Snapshot) signature(rel string) string {
	fi, err := os.Lstat(filepath.Join(s.Top, filepath.FromSlash(rel)))
	if err != nil {
		return "absent"
	}
	return fmt.Sprintf("%o:%d:%d", fi.Mode(), fi.Size(), fi.ModTime().UnixNano())
}

func git(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.quotePath=false"}, args...)...)
	// Status may refresh the index; it must not wait for or take a lock
	// another Git process holds.
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
	return cmd.Output()
}
