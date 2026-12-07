package worktree

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The part of a tree a corpus below the top is watched in is a directory,
// whatever names Git's index, the directory itself and the session have
// for it: where the file system takes them for one, by case, by Unicode
// case or by Unicode normalization, every change Git names in it is seen,
// and none elsewhere. Where the file system tells two of the names apart,
// the combination is not one directory and is left out. Git names a file
// its core.ignorecase does not match to its index entry, which folds ASCII
// only, as untracked too, which can hide a tracked file left out; a file
// the index holds that Git ignores is named only as the index has it.
func TestSinceSeesADirectoryWhateverItIsNamed(t *testing.T) {
	t.Parallel()
	nfc, nfd := "café", "café"
	type names struct{ indexed, stored, asked []string }
	var cases []names
	for _, family := range [][]string{{"module", "MODULE", "MoDuLe"}, {"ärea", "Ärea"}, {nfc, nfd}} {
		for _, i := range family {
			for _, s := range family {
				for _, a := range family {
					cases = append(cases, names{[]string{i}, []string{s}, []string{a}})
				}
			}
		}
	}
	// Two levels, each named otherwise by each.
	cases = append(cases,
		names{[]string{"Pkg", "Ärea"}, []string{"pkg", "ärea"}, []string{"PKG", "ÄREA"}},
		names{[]string{"pkg", nfd}, []string{"PKG", nfc}, []string{"Pkg", "CAFÉ"}})
	for _, c := range cases {
		t.Run(fmt.Sprintf("%q/%q/%q", c.indexed, c.stored, c.asked), func(t *testing.T) {
			t.Parallel()
			top, _ := filepath.EvalSymlinks(t.TempDir())
			indexed := filepath.Join(append([]string{top}, c.indexed...)...)
			put(t, filepath.Join(indexed, "a"), "a\n")
			put(t, filepath.Join(indexed, "b"), "b\n")
			put(t, filepath.Join(indexed, "i"), "i\n")
			put(t, filepath.Join(top, ".gitignore"), "i\n")
			put(t, filepath.Join(top, "other"), "o\n")
			run(t, top, "init", "-q", "--template=")
			// Git on macOS stores a name as NFC unless told not to; a
			// repository made elsewhere holds the name as it was written.
			run(t, top, "-c", "core.precomposeunicode=false", "add", ".")
			run(t, top, "-c", "core.precomposeunicode=false", "add", "-f", filepath.Join(indexed, "i"))
			run(t, top, "commit", "-qm", "init")
			// Store each level under its own name, through another so
			// that a rename that changes only case takes.
			at := top
			for i, name := range c.stored {
				from := filepath.Join(at, c.indexed[i])
				os.Rename(from, filepath.Join(at, "tmp"))
				os.Rename(filepath.Join(at, "tmp"), filepath.Join(at, name))
				at = filepath.Join(at, name)
			}
			asked := filepath.Join(append([]string{top}, c.asked...)...)
			for _, p := range []string{indexed, asked} {
				if fi, err := os.Stat(p); err != nil || !os.SameFile(fi, mustStat(t, at)) {
					if os.Getenv("CHRONICLR_CASEFOLD") != "" && strings.EqualFold(p, at) {
						t.Fatalf("%s is not %s", p, at)
					}
					t.Skip("the file system tells these names apart")
				}
			}
			before, err := Take(asked, nil)
			if err != nil {
				t.Fatal(err)
			}
			put(t, filepath.Join(at, "a"), "changed\n")
			os.Remove(filepath.Join(at, "b"))
			put(t, filepath.Join(at, "c"), "new\n")
			put(t, filepath.Join(at, "i"), "changed\n")
			put(t, filepath.Join(top, "other"), "changed\n")
			changed, _ := since(t, asked, before)
			if !slices.Equal(unique(changed), []string{"a", "b", "c", "i"}) {
				t.Errorf("got %q, want a, b, c and i", changed)
			}
		})
	}
}

// A directory Git names that only differs in case from the one watched is
// another directory where the file system tells them apart, and so is one
// put in its place that is a link to the one watched: Git follows no link
// in the tree, so what it names under the link is not a file of the
// directory watched.
func TestSinceLeavesOutADirectoryNamedAlikeOrLinked(t *testing.T) {
	t.Parallel()
	for _, linked := range []bool{false, true} {
		t.Run(fmt.Sprint("linked ", linked), func(t *testing.T) {
			t.Parallel()
			top, _ := filepath.EvalSymlinks(t.TempDir())
			put(t, filepath.Join(top, "module", "a"), "a\n")
			if _, err := os.Lstat(filepath.Join(top, "MODULE")); err == nil {
				t.Skip("the file system takes the two names for one")
			}
			put(t, filepath.Join(top, "MODULE", "a"), "A\n")
			run(t, top, "init", "-q", "--template=")
			run(t, top, "add", ".")
			run(t, top, "commit", "-qm", "init")
			mod := filepath.Join(top, "module")
			before, err := Take(mod, nil)
			if err != nil {
				t.Fatal(err)
			}
			if linked {
				os.RemoveAll(filepath.Join(top, "MODULE"))
				if err := os.Symlink("module", filepath.Join(top, "MODULE")); err != nil {
					t.Skip(err)
				}
			} else {
				put(t, filepath.Join(top, "MODULE", "a"), "changed\n")
			}
			if changed, _ := since(t, mod, before); len(changed) != 0 {
				t.Errorf("got %q, want nothing", changed)
			}
		})
	}
}

// unique leaves one of the names a file has in each Unicode normalization:
// Git names a file whose index name is not the one the directory gives
// both ways, each of which leads to the file.
func unique(names []string) []string {
	var out []string
	for _, n := range names {
		if c := strings.ReplaceAll(n, "e\u0301", "\u00e9"); !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// Where the directory watched is gone, which files Git names are in it is
// not known: the observation fails rather than find nothing changed. A
// link put at its path leads to where the directory went, which is
// observed: the path is the session's, resolved as the system does, and
// the files Git still names at the old path are gone from there.
func TestSinceFailsWhereTheDirectoryIsGone(t *testing.T) {
	t.Parallel()
	for _, then := range []string{"removed", "linked"} {
		t.Run(then, func(t *testing.T) {
			t.Parallel()
			top := repo(t)
			sub := filepath.Join(top, "sub")
			before, err := Take(sub, nil)
			if err != nil {
				t.Fatal(err)
			}
			os.Rename(sub, filepath.Join(top, "moved"))
			if then == "linked" {
				if err := os.Symlink("moved", sub); err != nil {
					t.Skip(err)
				}
			}
			changed, _, err := Since(sub, before)
			switch {
			case then == "removed" && err == nil:
				t.Errorf("got %q and no error", changed)
			case then == "linked" && (err != nil || !slices.Equal(changed, []string{"a", "b"})):
				t.Errorf("got %q, %v, want a and b", changed, err)
			}
		})
	}
}

// Two snapshots are compared only when they are of one tree: where the
// tree's top is found elsewhere, as when a nested repository's .git is
// removed and the tree above holds the directory, the paths of the two
// are not paths of one tree, and the whole is reported.
func TestSinceComparesOnlySnapshotsOfOneTree(t *testing.T) {
	t.Parallel()
	top := repo(t)
	put(t, filepath.Join(top, ".gitignore"), "n/\n")
	n := filepath.Join(top, "n")
	nest(t, n)
	put(t, filepath.Join(n, "sub", "a"), "dirty\n")
	before, err := Take(n, nil)
	if err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(filepath.Join(n, ".git"))
	put(t, filepath.Join(n, "sub", "a"), "dirty again\n")
	if changed, _ := since(t, n, before); !slices.Equal(changed, []string{"./"}) {
		t.Errorf("got %q, want the whole tree", changed)
	}
}
