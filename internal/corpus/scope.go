package corpus

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/kawasima/chroniclr/internal/decision"
)

// MatchScope reports whether the file whose slash-separated
// repository-relative spellings are rels (see RelPaths) is inside s, and
// which include pattern matched. The spellings are one file: an exclusion
// that matches any of them leaves it out.
func MatchScope(s decision.Scope, rels ...string) (string, bool) {
	match := func(patterns []string) (string, bool) {
		for _, p := range patterns {
			for _, rel := range rels {
				if ok, _ := doublestar.Match(p, rel); ok {
					return p, true
				}
			}
		}
		return "", false
	}
	if _, ok := match(s.Exclude); ok {
		return "", false
	}
	return match(s.Include)
}

// RelPaths returns the slash-separated paths of path relative to root: the
// path as written, the path with symlinks resolved and the path as the file
// system stores it (which differs in case on a case-insensitive one),
// without duplicates.
// A symlink in the repository that points outside it is still the
// repository path it was written as, and a path outside the repository that
// resolves into it is the repository path it resolves to. It returns nothing
// when neither form is inside root.
func RelPaths(root, path string) []string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil
	}
	roots := []string{filepath.Clean(root)}
	if r, err := filepath.EvalSymlinks(root); err == nil {
		roots = append(roots, r)
	}
	if r, ok := diskPath(root); ok {
		roots = append(roots, r)
	}
	candidates := []string{abs}
	if r, err := evalExisting(abs); err == nil {
		candidates = append(candidates, r)
	}
	if r, ok := onDisk(abs); ok {
		candidates = append(candidates, r)
	}
	var out []string
	for _, p := range candidates {
		for _, r := range roots {
			if rel, ok := within(r, p); ok && !slices.Contains(out, rel) {
				out = append(out, rel)
			}
		}
	}
	return out
}

// Canonical returns one spelling for an existing directory, whichever path
// reached it: symbolic links resolved, and names as the file system stores
// them. State kept per repository is keyed by it, so that two paths to the
// same repository are one repository. A directory it cannot resolve is
// returned cleaned.
func Canonical(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return filepath.Clean(dir)
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		abs = r
	}
	if r, ok := diskPath(abs); ok {
		abs = r
	}
	return abs
}

// InCorpusDir reports whether a repository-relative path is inside .chroniclr/.
func InCorpusDir(rel string) bool { return rel == DirName || strings.HasPrefix(rel, DirName+"/") }

func within(root, abs string) (string, bool) {
	rel, err := filepath.Rel(root, abs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// evalExisting resolves symlinks in the longest existing prefix of p, so a
// file that is about to be created still maps into the repository.
func evalExisting(p string) (string, error) {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r, nil
	}
	parent := filepath.Dir(p)
	if parent == p {
		return p, nil
	}
	r, err := evalExisting(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(r, filepath.Base(p)), nil
}

// onDisk returns p as the file system stores it: the stored path of its
// longest existing prefix, followed by the rest as written, so a file about
// to be created is placed where it will be.
func onDisk(p string) (string, bool) {
	if r, ok := diskPath(p); ok {
		return r, true
	}
	parent := filepath.Dir(p)
	if parent == p {
		return "", false
	}
	r, ok := onDisk(parent)
	if !ok {
		return "", false
	}
	return filepath.Join(r, filepath.Base(p)), true
}
