package corpus

import (
	"path"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"golang.org/x/text/unicode/norm"

	"github.com/kawasima/chroniclr/internal/decision"
)

// MatchScope reports whether the file whose slash-separated
// repository-relative spellings are rels (see RelPaths) is inside s, and
// which include pattern matched. The spellings are one file: an exclusion
// that matches any of them leaves it out.
//
// A spelling that ends in a slash is a directory whose files changed but
// cannot be listed, such as a nested repository that is gone, and "./"
// is every file: what it held is in s if some file under it could be, an
// include pattern reaching into it and no exclusion covering all of it.
//
// Patterns and paths are matched in Unicode NFC, so a name is matched
// whichever canonically equivalent form it is written or stored in, as
// macOS stores é decomposed where a pattern is usually written composed.
// The pattern returned is the one written in s.
func MatchScope(s decision.Scope, rels ...string) (string, bool) {
	nfc := make([]string, len(rels))
	for i, rel := range rels {
		nfc[i] = norm.NFC.String(rel)
	}
	match := func(patterns []string, under func(p, dir string) bool) (string, bool) {
		for _, written := range patterns {
			p := norm.NFC.String(written)
			for _, rel := range nfc {
				if dir, ok := strings.CutSuffix(rel, "/"); ok {
					if under(p, dir) {
						return written, true
					}
				} else if ok, _ := doublestar.Match(p, rel); ok {
					return written, true
				}
			}
		}
		return "", false
	}
	if _, ok := match(s.Exclude, coversAll); ok {
		return "", false
	}
	return match(s.Include, reachesInto)
}

// reachesInto reports whether p could match a file under dir: each of its
// segments matches the directory's, until a ** or the end of dir. A brace
// may hold a slash, so a pattern with one is taken to reach anywhere.
func reachesInto(p, dir string) bool {
	if dir == "." || strings.Contains(p, "{") {
		return true
	}
	ps, ds := strings.Split(p, "/"), strings.Split(dir, "/")
	for i, d := range ds {
		if i == len(ps) {
			return false
		}
		if ps[i] == "**" {
			return true
		}
		if ok, _ := doublestar.Match(ps[i], d); !ok {
			return false
		}
	}
	return len(ps) > len(ds)
}

// coversAll reports whether p matches every file under dir: it is **, or
// a directory pattern, ending in /**, that matches dir or a directory
// above it.
func coversAll(p, dir string) bool {
	if p == "**" {
		return true
	}
	stem, ok := strings.CutSuffix(p, "/**")
	if !ok {
		return false
	}
	for d := dir; d != "."; d = path.Dir(d) {
		if ok, _ := doublestar.Match(stem, d); ok {
			return true
		}
	}
	return false
}

// InCorpusDir reports whether a repository-relative path is inside .chroniclr/.
func InCorpusDir(rel string) bool { return rel == DirName || strings.HasPrefix(rel, DirName+"/") }
