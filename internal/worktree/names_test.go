package worktree

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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
// not known, and where a link is put in its place, or in place of the
// tree's top above it, its path leads into another directory, whose files
// are not changes of the one watched: either way the observation fails
// rather than find nothing changed, or another directory's changes. This
// holds for a directory below the top and for the top itself.
func TestSinceFailsWhereTheDirectoryIsGone(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"sub", ""} {
		for _, then := range []string{"removed", "linked"} {
			t.Run(fmt.Sprintf("%q %s", at, then), func(t *testing.T) {
				t.Parallel()
				parent, _ := filepath.EvalSymlinks(t.TempDir())
				top := filepath.Join(parent, "top")
				if err := os.CopyFS(top, os.DirFS(repo(t))); err != nil {
					t.Fatal(err)
				}
				dir := filepath.Join(top, at)
				before, err := Take(dir, nil)
				if err != nil {
					t.Fatal(err)
				}
				// The top is replaced when it is the directory watched,
				// and the directory below it otherwise.
				moved := filepath.Join(parent, "moved")
				os.Rename(dir, moved)
				if then == "linked" {
					if err := os.Symlink(moved, dir); err != nil {
						t.Skip(err)
					}
				}
				if changed, _, err := Since(dir, before); err == nil {
					t.Errorf("got %q and no error", changed)
				}
			})
		}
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

// Git is asked about the whole tree, so what it cannot read may be outside
// the directory watched: then the changes there are all known. What it
// cannot read inside leaves the observation incomplete, and what it found
// is reported all the same.
func TestWhatGitCannotReadElsewhereLeavesTheDirectoryObserved(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a directory from being read")
	}
	for _, blocked := range []string{"elsewhere", "sub/blocked"} {
		t.Run(blocked, func(t *testing.T) {
			t.Parallel()
			top := repo(t)
			sub := filepath.Join(top, "sub")
			before, err := Take(sub, nil)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(top, filepath.FromSlash(blocked))
			put(t, filepath.Join(dir, "new"), "n\n")
			os.Chmod(dir, 0)
			t.Cleanup(func() { os.Chmod(dir, 0o755) })
			put(t, filepath.Join(sub, "a"), "changed\n")
			changed, _, err := Since(sub, before)
			_, incomplete := errors.AsType[*Incomplete](err)
			inside := blocked != "elsewhere"
			if !slices.Contains(changed, "a") || incomplete != inside || (err != nil && !incomplete) {
				t.Errorf("got %q, %v; want a, incomplete %v", changed, err, inside)
			}
		})
	}
}

// What Git reads above the directory watched decides what it finds there:
// a directory on the way it cannot list hides everything below it, so the
// observation is incomplete, even though the directory itself can be read.
func TestWhatGitCannotReadAboveTheDirectoryLeavesItIncomplete(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a directory from being listed")
	}
	top := repo(t)
	sub := filepath.Join(top, "mid", "sub")
	put(t, filepath.Join(sub, "a"), "a\n")
	run(t, top, "add", ".")
	run(t, top, "commit", "-qm", "mid")
	before, err := Take(sub, nil)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(sub, "new"), "n\n")
	mid := filepath.Join(top, "mid")
	os.Chmod(mid, 0o311)
	t.Cleanup(func() { os.Chmod(mid, 0o755) })
	changed, _, err := Since(sub, before)
	if _, incomplete := errors.AsType[*Incomplete](err); !incomplete && !slices.Contains(changed, "new") {
		t.Errorf("got %q, %v: new missed and told complete", changed, err)
	}
}

// A directory renamed only in case is the directory its path still leads
// to, where the file system ignores case, and is observed as before.
func TestSinceObservesADirectoryRenamedInCase(t *testing.T) {
	t.Parallel()
	top := repo(t)
	key := filepath.Join(top, "Sub")
	if _, err := os.Lstat(key); err != nil {
		if os.Getenv("CHRONICLR_CASEFOLD") != "" {
			t.Fatal(err)
		}
		t.Skip("the file system tells the two names apart")
	}
	before, err := Take(key, nil)
	if err != nil {
		t.Fatal(err)
	}
	os.Rename(filepath.Join(top, "sub"), filepath.Join(top, "tmp"))
	os.Rename(filepath.Join(top, "tmp"), filepath.Join(top, "SUB"))
	put(t, filepath.Join(top, "SUB", "a"), "changed\n")
	if changed, _, err := Since(key, before); err != nil || !slices.Contains(changed, "a") {
		t.Errorf("got %q, %v, want a", changed, err)
	}
}

// What Git ignores in the directory watched is not read, by Git or here,
// so a directory there that cannot be read leaves the observation
// complete, whatever else in the tree Git could not read.
func TestAnIgnoredDirectoryThatCannotBeReadIsNoGap(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a directory from being read")
	}
	top := repo(t)
	sub := filepath.Join(top, "sub")
	put(t, filepath.Join(top, ".gitignore"), "build/\n")
	before, err := Take(sub, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(sub, "build"), filepath.Join(top, "elsewhere")} {
		put(t, filepath.Join(d, "f"), "f\n")
		os.Chmod(d, 0)
		t.Cleanup(func() { os.Chmod(d, 0o755) })
	}
	put(t, filepath.Join(sub, "a"), "changed\n")
	if changed, _, err := Since(sub, before); err != nil || !slices.Equal(changed, []string{"a"}) {
		t.Errorf("got %q, %v, want a and no gap", changed, err)
	}
}

// A file Git cannot read in the directory watched is a gap only where the
// status asked about the directory could not see it: where the index names
// it in a form Git does not match with the directory's path, as on macOS,
// where Git turns the path to NFC and an index name in NFD is left out,
// whatever form the directory has.
func TestAFileGitCannotReadIsAGapOnlyWhereGitWasNotAsked(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a file from being read")
	}
	nfc, nfd := "caf\u00e9", "cafe\u0301"
	for _, stored := range []string{nfc, nfd} {
		for _, precompose := range []bool{true, false} {
			t.Run(fmt.Sprintf("%+q/precompose=%v", stored, precompose), func(t *testing.T) {
				t.Parallel()
				top := repo(t)
				dir := filepath.Join(top, stored)
				put(t, filepath.Join(dir, "locked"), "l\n")
				put(t, filepath.Join(dir, "a"), "a\n")
				run(t, top, "-c", fmt.Sprintf("core.precomposeunicode=%v", precompose), "add", ".")
				run(t, top, "commit", "-qm", "dir")
				indexed := stored
				if runtime.GOOS == "darwin" && precompose {
					indexed = nfc
				}
				before, err := Take(dir, nil)
				if err != nil {
					t.Fatal(err)
				}
				elsewhere := filepath.Join(top, "elsewhere")
				put(t, filepath.Join(elsewhere, "f"), "f\n")
				os.Chmod(elsewhere, 0)
				t.Cleanup(func() { os.Chmod(elsewhere, 0o755) })
				locked := filepath.Join(dir, "locked")
				os.Chmod(locked, 0)
				t.Cleanup(func() { os.Chmod(locked, 0o644) })
				put(t, filepath.Join(dir, "a"), "changed\n")
				_, _, err = Since(dir, before)
				_, incomplete := errors.AsType[*Incomplete](err)
				if err != nil && !incomplete {
					t.Fatal(err)
				}
				if want := runtime.GOOS == "darwin" && indexed == nfd; incomplete != want {
					t.Errorf("incomplete %v, want %v: %v", incomplete, want, err)
				}
			})
		}
	}
}
