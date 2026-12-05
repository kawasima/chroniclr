package corpus

import (
	"path/filepath"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/kawasima/chroniclr/internal/decision"
)

// MatchScope reports whether rel (a slash-separated repository-relative path)
// is inside s, and which include pattern matched.
func MatchScope(s decision.Scope, rel string) (string, bool) {
	for _, p := range s.Exclude {
		if ok, _ := doublestar.Match(p, rel); ok {
			return "", false
		}
	}
	for _, p := range s.Include {
		if ok, _ := doublestar.Match(p, rel); ok {
			return p, true
		}
	}
	return "", false
}

// RelPath turns path (absolute, or relative to the working directory) into a
// slash-separated path relative to root. Symlinks are resolved on both sides.
// It reports false when the path is outside root.
func RelPath(root, path string) (string, bool) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	if r, err := evalExisting(abs); err == nil {
		abs = r
	}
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
