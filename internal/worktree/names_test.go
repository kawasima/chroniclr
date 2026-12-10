package worktree

import (
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// The part of a tree a corpus below the top is watched in is a directory,
// whatever names Git's index, the directory itself and the session have
// for it: where the file system takes them for one, by case, by Unicode
// case or by Unicode normalization, every change Git names in it is seen,
// and none elsewhere. Where the file system tells two of the names apart,
// the combination is not one directory and is left out. Git names a file
// whose index entry is spelled otherwise as untracked too, under the name
// the directory stores, which can hide a tracked file left out; a file the
// index holds that Git ignores is named only as the index has it.
func TestSinceSeesADirectoryWhateverItIsNamed(t *testing.T) {
	t.Parallel()
	nfc, nfd := "café", "café"
	type names struct{ indexed, stored, asked []string }
	one := func(i, s, a string) names { return names{[]string{i}, []string{s}, []string{a}} }
	var cases []names
	// Names that differ in case are compared by a key that folds them
	// alike whichever is which, so what varies is which of the three are
	// spelled alike: all, two of them in each way, or none.
	for _, f := range [][]string{{"module", "MODULE", "MoDuLe"}, {"ärea", "Ärea"}} {
		cases = append(cases, one(f[0], f[0], f[0]), one(f[0], f[0], f[1]), one(f[0], f[1], f[0]), one(f[1], f[0], f[0]))
		if len(f) > 2 {
			cases = append(cases, one(f[0], f[1], f[2]))
		}
	}
	// Git on macOS writes a decomposed name composed, one way only, so
	// which name is which matters: every combination.
	for _, i := range []string{nfc, nfd} {
		for _, s := range []string{nfc, nfd} {
			for _, a := range []string{nfc, nfd} {
				cases = append(cases, one(i, s, a))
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
			if !oneDirectory(t, c.indexed, c.stored, c.asked) {
				if os.Getenv("CHRONICLR_CASEFOLD") != "" && foldAlike(c.indexed, c.stored, c.asked) {
					t.Fatal("a file system that folds case tells names apart that differ only in case")
				}
				t.Skip("the file system tells these names apart")
			}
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
			before, err := Take(t.Context(), asked, nil)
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

// oneDirectory reports whether the file system takes the names indexed and
// asked for a directory stored under the names stored, level by level, as
// the subtests above make it, without Git.
func oneDirectory(t *testing.T, indexed, stored, asked []string) bool {
	top := t.TempDir()
	at := top
	for i, name := range stored {
		if err := os.Mkdir(filepath.Join(at, indexed[i]), 0o755); err != nil {
			t.Fatal(err)
		}
		os.Rename(filepath.Join(at, indexed[i]), filepath.Join(at, "tmp"))
		os.Rename(filepath.Join(at, "tmp"), filepath.Join(at, name))
		at = filepath.Join(at, name)
	}
	want := mustStat(t, at)
	for _, names := range [][]string{indexed, asked} {
		fi, err := os.Stat(filepath.Join(append([]string{top}, names...)...))
		if err != nil || !os.SameFile(fi, want) {
			return false
		}
	}
	return true
}

// foldAlike reports whether the names differ, level by level, in case
// only.
func foldAlike(indexed, stored, asked []string) bool {
	for i := range stored {
		if !strings.EqualFold(indexed[i], stored[i]) || !strings.EqualFold(asked[i], stored[i]) {
			return false
		}
	}
	return true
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
			before, err := Take(t.Context(), mod, nil)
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
	before, err := Take(t.Context(), n, nil)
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
			before, err := Take(t.Context(), sub, nil)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(top, filepath.FromSlash(blocked))
			put(t, filepath.Join(dir, "new"), "n\n")
			os.Chmod(dir, 0)
			t.Cleanup(func() { os.Chmod(dir, 0o755) })
			put(t, filepath.Join(sub, "a"), "changed\n")
			changed, _, err := Since(t.Context(), sub, before)
			_, incomplete := errors.AsType[*Incomplete](err)
			inside := blocked != "elsewhere"
			if !slices.Contains(changed, "a") || incomplete != inside || (err != nil && !incomplete) {
				t.Errorf("got %q, %v; want a, incomplete %v", changed, err, inside)
			}
		})
	}
}

// What Git reads above the directory watched decides what it finds there:
// a directory on the way it cannot list may hide what is below it, and a
// file of rules there it cannot read holds for all of it. Either the
// directory is found, or it is not known, as a whole: read before and not
// now, all of it may have changed.
func TestWhatGitCannotReadAboveTheDirectoryLeavesItIncomplete(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a directory from being listed")
	}
	for _, c := range []struct {
		name string
		// stored is the directory above as the file system stores it, and
		// so as Git names it; asked as the directory observed spells it.
		stored, asked string
		locked        string // under stored
		mode          os.FileMode
	}{
		{"a directory not listed", "mid", "mid", "", 0o311},
		{"its rules", "mid", "mid", ".gitignore", 0},
		// Review of PR #26: a name the file system takes for another that
		// fold misses, a medial sigma for a final one.
		{"a directory not listed, asked for by another name", "mi\u03c2", "mi\u03c3", "", 0o311},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			top := repo(t)
			stored := filepath.Join(top, c.stored)
			put(t, filepath.Join(stored, "sub", "a"), "a\n")
			put(t, filepath.Join(stored, ".gitignore"), "*.tmp\n")
			sub := filepath.Join(top, c.asked, "sub")
			if _, err := os.Stat(sub); err != nil {
				t.Skip("the file system tells the names apart")
			}
			run(t, top, "add", ".")
			run(t, top, "commit", "-qm", "mid")
			before, err := Take(t.Context(), sub, nil)
			if err != nil {
				t.Fatal(err)
			}
			put(t, filepath.Join(sub, "new"), "n\n")
			locked := filepath.Join(stored, c.locked)
			was, _ := os.Stat(locked)
			os.Chmod(locked, c.mode)
			t.Cleanup(func() { os.Chmod(locked, was.Mode()) })
			changed, _, err := Since(t.Context(), sub, before)
			_, incomplete := errors.AsType[*Incomplete](err)
			if !(slices.Equal(changed, []string{"new"}) && err == nil) && !(slices.Equal(changed, []string{"./"}) && incomplete) {
				t.Errorf("got %q, %v; want new, or ./ and incomplete", changed, err)
			}
		})
	}
}

// Review of PR #26: a cache of untracked files the person's Git keeps
// does not keep the observation's Git from reading a file of rules, so
// one it cannot read is told.
func TestAFileOfRulesUnreadUnderAnUntrackedCacheIsTold(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a file from being read")
	}
	top := repo(t)
	rules := filepath.Join(top, "sub", ".gitignore")
	put(t, rules, "*.o\n")
	// Git keeps the cache for a status that lists every untracked file
	// only where it is set to.
	run(t, top, "config", "core.untrackedCache", "true")
	run(t, top, "config", "status.showUntrackedFiles", "all")
	before, err := Take(t.Context(), top, nil)
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(rules, 0)
	t.Cleanup(func() { os.Chmod(rules, 0o644) })
	// The person's Git keeps what it found in sub only once the
	// directory's time is not the moment it looks.
	then := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	os.Chtimes(filepath.Join(top, "sub"), then, then)
	run(t, top, "status")
	if _, _, err := Since(t.Context(), top, before); !errors.As(err, new(*Incomplete)) {
		t.Fatalf("got %v, want the tree incomplete", err)
	}
}

// The names a file system may take for one fold alike, whether they differ
// in case, ASCII or not, or in normalization: fold finds the names to ask
// the file system about.
func TestNamesAFileSystemMayTakeForOneFoldAlike(t *testing.T) {
	for _, pair := range [][2]string{{"module", "MoDuLe"}, {"\u00e4rea", "\u00c4rea"}, {"caf\u00e9", "cafe\u0301"}, {"\u00c4rea", "a\u0308rea"}} {
		if fold(pair[0]) != fold(pair[1]) {
			t.Errorf("%q and %q fold apart", pair[0], pair[1])
		}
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
	before, err := Take(t.Context(), key, nil)
	if err != nil {
		t.Fatal(err)
	}
	os.Rename(filepath.Join(top, "sub"), filepath.Join(top, "tmp"))
	os.Rename(filepath.Join(top, "tmp"), filepath.Join(top, "SUB"))
	put(t, filepath.Join(top, "SUB", "a"), "changed\n")
	if changed, _, err := Since(t.Context(), key, before); err != nil || !slices.Contains(changed, "a") {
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
	before, err := Take(t.Context(), sub, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(sub, "build"), filepath.Join(top, "elsewhere")} {
		put(t, filepath.Join(d, "f"), "f\n")
		os.Chmod(d, 0)
		t.Cleanup(func() { os.Chmod(d, 0o755) })
	}
	put(t, filepath.Join(sub, "a"), "changed\n")
	if changed, _, err := Since(t.Context(), sub, before); err != nil || !slices.Equal(changed, []string{"a"}) {
		t.Errorf("got %q, %v, want a and no gap", changed, err)
	}
}

// A file Git cannot read in the directory watched is no gap of Git's,
// whatever else in the tree Git could not read and in whichever form the
// index names it: Git takes it for one that differs and says nothing, as
// for a file the status asked about the directory leaves out, where the
// index names it in another form than the directory stores, as on macOS,
// where git add may write an index name in NFC for a name stored in NFD.
// Its mode changed just now, so its metadata do not tell what it holds and
// it is not known itself, which is a change.
func TestAFileGitCannotReadIsNoGap(t *testing.T) {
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
				before, err := Take(t.Context(), dir, nil)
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
				changed, _, err := Since(t.Context(), dir, before)
				var inc *Incomplete
				if !errors.As(err, &inc) || len(inc.Unknown) != 1 || !slices.Equal(changed, []string{"a", "locked"}) {
					t.Fatalf("got %q, %v, want a and locked, and only locked unknown", changed, err)
				}
				for rel := range inc.Unknown {
					if !strings.HasSuffix(rel, "/locked") {
						t.Errorf("unknown: %v", inc.Unknown)
					}
				}
			})
		}
	}
}

// Each line Git writes on stderr names the place it could not read, in one
// of a few forms, confirmed on the file system; any other line, or one the
// file system does not confirm, leaves the whole directory unknown, as a
// file of rules Git could not read does, but a linked one in the tree, which
// Git never reads.
func TestEachLineGitWritesNamesWhatItCouldNotRead(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a directory from being read")
	}
	top := repo(t)
	for _, f := range []string{"locked/f", "open/f", "rules/.gitignore", "q': d/f", "real"} {
		put(t, filepath.Join(top, filepath.FromSlash(f)), "x\n")
	}
	if err := os.Symlink("../real", filepath.Join(top, "open", ".gitignore")); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"locked", "q': d"} {
		os.Chmod(filepath.Join(top, d), 0)
		t.Cleanup(func() { os.Chmod(filepath.Join(top, d), 0o755) })
	}
	os.Chmod(filepath.Join(top, "rules", ".gitignore"), 0)
	t.Cleanup(func() { os.Chmod(filepath.Join(top, "rules", ".gitignore"), 0o644) })
	const whole, none = "", "none"
	for _, c := range []struct{ line, unknown string }{
		{"warning: could not open directory 'locked/': Permission denied", "locked/"},
		{"warning: could not open directory 'q': d/': Permission denied", "q': d/"},
		{"warning: could not open directory '.': Permission denied", whole},
		{"warning: could not open directory 'open/': Permission denied", whole},
		{"warning: could not open directory 'missing/': Permission denied", whole},
		{"warning: unable to access 'rules/.gitignore': Permission denied", whole},
		{"warning: unable to access '.git/info/exclude': Permission denied", whole},
		{"warning: unable to access 'open/.gitignore': Too many levels of symbolic links", none},
		{"warning: unable to access 'rules/.gitignore': Too many levels of symbolic links", whole},
		{"locked/f: Permission denied", "locked/f"},
		{"locked/g: Permission denied", "locked/g"},
		{"open/f: Permission denied", whole},
		{"locked/h: Permission denied", whole}, // no file of the index
		{"hint: " + strings.Repeat("x", 300) + ": too long", whole},
		{"warning: the hook could not run: no such file", whole},
		{"hint: something", whole},
	} {
		s := observing(t, top, "")
		s.indexed = map[string]bool{"locked/f": true, "locked/g": true, "open/f": true}
		s.account(c.line + "\r\n")
		want := []string{c.unknown}
		if c.unknown == none {
			want = nil
		}
		if got := slices.Sorted(maps.Keys(s.Unknown)); !slices.Equal(got, want) {
			t.Errorf("%q: unknown %q, want %q", c.line, got, want)
		}
	}
}

// observing returns a snapshot of the tree at top that observes prefix, as
// take starts one.
func observing(t *testing.T, top, prefix string) *Snapshot {
	t.Helper()
	s := &Snapshot{Top: top, prefix: prefix}
	in, err := s.under(prefix)
	if err != nil {
		t.Fatal(err)
	}
	s.in = in
	return s
}

// Git is asked once about the whole tree, and each place it could not read
// is sorted by the directory observed, as the file system says: one under
// it is a place of its own, one that holds it stands for all of it, and one
// elsewhere is none of its concern, however Git spells them.
func TestWhatGitCouldNotReadIsSortedByTheDirectoryObserved(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a directory from being read")
	}
	probe := t.TempDir()
	put(t, filepath.Join(probe, "case"), "c\n")
	_, err := os.Lstat(filepath.Join(probe, "CASE"))
	folds := err == nil
	for _, c := range []struct {
		name, observed string
		tracked        []string // added under the names the index keeps
		locked         []string
		want           []string
		folding        bool
	}{
		// Git ignores the places locked, so it names only the files it
		// could not examine there.
		{"elsewhere", "sub/", []string{"far/locked/a"}, []string{"far/locked"}, nil, false},
		{"under it", "sub/", []string{"sub/locked/a"}, []string{"sub/locked"}, []string{"sub/locked/a"}, false},
		{"under it and elsewhere", "sub/", []string{"sub/locked/a", "far/locked/a"}, []string{"sub/locked", "far/locked"}, []string{"sub/locked/a"}, false},
		{"holding it", "sub/in/", []string{"sub/in/a"}, []string{"sub"}, []string{"sub/in/"}, false},
		// The index spells the directory otherwise than the corpus, and
		// Git names the file in the index's spelling.
		{"spelled otherwise", "module/", []string{"MODULE/locked/a"}, []string{"module/locked"}, []string{"MODULE/locked/a"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if c.folding && !folds {
				t.Skip("the file system tells case apart")
			}
			top := repo(t)
			put(t, filepath.Join(top, ".gitignore"), "locked/\n")
			put(t, filepath.Join(top, filepath.FromSlash(c.observed), "keep"), "k\n")
			for _, f := range c.tracked {
				full := filepath.Join(top, filepath.FromSlash(strings.ToLower(f)))
				put(t, full, "a\n")
				blob, err := exec.Command("git", "-C", top, "hash-object", "-w", full).Output()
				if err != nil {
					t.Fatal(err)
				}
				run(t, top, "update-index", "--add", "--cacheinfo", "100644,"+strings.TrimSpace(string(blob))+","+f)
			}
			run(t, top, "add", ".gitignore", filepath.FromSlash(c.observed+"keep"))
			run(t, top, "commit", "-qm", "files")
			for _, d := range c.locked {
				d := filepath.Join(top, filepath.FromSlash(d))
				mode := os.FileMode(0)
				if d == filepath.Join(top, "sub") {
					mode = 0o311 // its way stays open, its listing not
				}
				os.Chmod(d, mode)
				t.Cleanup(func() { os.Chmod(d, 0o755) })
			}
			s, err := take(t.Context(), top, c.observed, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Sorted(maps.Keys(s.Unknown)); !slices.Equal(got, c.want) {
				t.Errorf("unknown %q, want %q", got, c.want)
			}
		})
	}
}

// A directory Git could not read is a place of its own, whatever holds it
// and whatever else could not be read: in a directory holding .git that
// the outer repository still tracks, Git reads on and names it; in a
// repository nested whole, its own Git does.
func TestEveryDirectoryGitCouldNotReadIsKnown(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a directory from being read")
	}
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, top string) string // the directory to lock
		want  string
	}{
		{"a directory", func(t *testing.T, top string) string { return "d/locked" }, "d/locked/"},
		{"in a directory with .git the outer repository tracks", func(t *testing.T, top string) string {
			put(t, filepath.Join(top, "x", "a"), "a\n")
			run(t, top, "add", "x/a")
			run(t, top, "commit", "-qm", "x")
			run(t, filepath.Join(top, "x"), "init", "-q")
			return "x/locked"
		}, "x/locked/"},
		{"in a repository nested whole", func(t *testing.T, top string) string {
			run(t, filepath.Join(top, "n"), "init", "-q")
			return "n/locked"
		}, "n/locked/"},
	} {
		for _, other := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, another %v", c.name, other), func(t *testing.T) {
				t.Parallel()
				top := repo(t)
				os.MkdirAll(filepath.Join(top, "n"), 0o755)
				dir := c.setup(t, top)
				locked := []string{dir}
				want := []string{c.want}
				if other {
					locked, want = append(locked, "y"), append(want, "y/")
				}
				for _, d := range locked {
					put(t, filepath.Join(top, filepath.FromSlash(d), "u"), "u\n")
				}
				for _, d := range locked {
					d := filepath.Join(top, filepath.FromSlash(d))
					os.Chmod(d, 0)
					t.Cleanup(func() { os.Chmod(d, 0o755) })
				}
				s, err := Take(t.Context(), top, nil)
				got := slices.Sorted(maps.Keys(s.holes()))
				if !slices.Equal(got, want) {
					t.Errorf("unknown %q, want %q (%v)", got, want, err)
				}
			})
		}
	}
}

// Git takes a directory holding an empty .git for none and answers of the
// repository above, whose paths are not the directory's: the observation
// fails rather than take them for its own, wherever the directory is.
func TestADirectoryGitDoesNotTakeForARepositoryIsNotObservedAsOne(t *testing.T) {
	t.Parallel()
	parents := []string{"p"}
	if runtime.GOOS != "windows" {
		// A name holding the separator of a list of paths.
		parents = append(parents, "p:q")
	}
	for _, parent := range parents {
		t.Run(parent, func(t *testing.T) {
			t.Parallel()
			top := repo(t)
			s := filepath.Join(top, parent, "s")
			put(t, filepath.Join(s, "a"), "a\n")
			os.Mkdir(filepath.Join(s, ".git"), 0o755)
			if snap, err := Take(t.Context(), s, nil); err == nil {
				t.Errorf("observed %v, want a failure", snap.Dirty)
			}
		})
	}
}

// What Git warns of while it compares, but that changes nothing compared,
// such as line endings it would change, is no place it could not read.
func TestLineEndingsGitWouldChangeAreNoPlaceNotRead(t *testing.T) {
	t.Parallel()
	top := repo(t)
	run(t, top, "config", "core.safecrlf", "warn")
	put(t, filepath.Join(top, ".gitattributes"), "* text=auto eol=lf\n")
	put(t, filepath.Join(top, "a"), "1\n")
	run(t, top, "add", ".")
	run(t, top, "commit", "-qm", "a")
	before, err := Take(t.Context(), top, nil)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(top, "a"), "2\n")
	run(t, top, "commit", "-qam", "2")
	// Staged with other line endings, then changed again: compared with
	// the earlier commit through Git, which warns of the line endings.
	put(t, filepath.Join(top, "a"), "3\r\n")
	run(t, top, "add", "a")
	put(t, filepath.Join(top, "a"), "1\r\n")
	// What a holds is what the earlier commit did, as Git compares it.
	if changed, now, err := Since(t.Context(), top, before); err != nil || len(now.Unknown) > 0 || len(changed) > 0 {
		t.Errorf("got %v %v, unknown %v", changed, err, now.Unknown)
	}
}

// Advice Git gives, such as on a deprecated file, is not what it could not
// read.
func TestGitsAdviceIsNoWarning(t *testing.T) {
	t.Parallel()
	top := repo(t)
	head, err := exec.Command("git", "-C", top, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(top, ".git", "info", "grafts"), string(head))
	cmd := exec.Command("git", "-C", top, "status", "--porcelain")
	cmd.Env = append(os.Environ(), "GIT_ADVICE=0")
	if out, _ := cmd.CombinedOutput(); strings.Contains(string(out), "hint:") {
		t.Skip("this Git gives advice whatever GIT_ADVICE says")
	}
	if _, err := Take(t.Context(), top, nil); err != nil {
		t.Errorf("got %v, want a complete record", err)
	}
}

// A file Git names otherwise from one observation to the next, as once
// untracked and then added under another case, is one file where the file
// system takes the two names for one, and did not change.
func TestAFileNamedOtherwiseIsOneFile(t *testing.T) {
	t.Parallel()
	top := repo(t)
	put(t, filepath.Join(top, "file"), "x\n")
	if a, err := os.Lstat(filepath.Join(top, "File")); err != nil || !sameAs(t, a, filepath.Join(top, "file")) {
		t.Skip("the file system tells the two names apart")
	}
	before, err := Take(t.Context(), top, nil)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := exec.Command("git", "-C", top, "hash-object", "-w", "file").Output()
	if err != nil {
		t.Fatal(err)
	}
	run(t, top, "update-index", "--add", "--cacheinfo", "100644,"+strings.TrimSpace(string(blob))+",File")
	if got, _, err := Since(t.Context(), top, before); err != nil || len(got) > 0 {
		t.Errorf("got %q, %v; want nothing changed", got, err)
	}
}

func sameAs(t *testing.T, a os.FileInfo, other string) bool {
	t.Helper()
	b, err := os.Lstat(other)
	return err == nil && os.SameFile(a, b)
}

// A place not read holds a path when the path leads into it: a file hole
// holds its file under any name of the same entry, a directory hole what
// is under it, under any name of the same directory, and nothing else.
func TestAPlaceNotReadHoldsWhatLeadsIntoIt(t *testing.T) {
	t.Parallel()
	top := t.TempDir()
	put(t, filepath.Join(top, "dir", "file"), "x\n")
	_, err := os.Lstat(filepath.Join(top, "DIR", "FILE"))
	folds := err == nil
	// Where case is told apart, a hard link under a name that folds to the
	// file's own is another entry.
	linked := !folds && os.Link(filepath.Join(top, "dir", "file"), filepath.Join(top, "dir", "File")) == nil
	s := &Snapshot{Top: top}
	for _, c := range []struct {
		hole, rel string
		want      bool
	}{
		{"", "anything", true},
		{"dir/file", "dir/file", true},
		{"dir/file", "dir/FILE", folds},
		{"dir/file", "dir/file/x", false},
		{"dir/", "dir/file", true},
		{"dir/", "DIR/file", folds},
		{"dir/", "dir", false},
		{"dir/", "dir/", true},
		{"dir/", "dirt/file", false},
	} {
		if got := s.within(c.hole, c.rel); got != c.want {
			t.Errorf("within(%q, %q) = %v, want %v", c.hole, c.rel, got, c.want)
		}
	}
	if linked && s.within("dir/file", "dir/File") {
		t.Error("a hard link was taken for the file it links")
	}
}

// Git reads the files of rules in the working tree when it compares files
// with an earlier commit, and one it cannot read then is a place not read,
// when it is in the directory observed.
func TestWhatGitCannotReadToCompareIsKnown(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a file from being read")
	}
	for _, c := range []struct {
		observed string
		unknown  bool
	}{{"", true}, {"sub/", false}} {
		// The rules of rules/ may hold for any file Git compares.
		t.Run(c.observed, func(t *testing.T) {
			t.Parallel()
			top := repo(t)
			put(t, filepath.Join(top, "rules", ".gitattributes"), "f -text\n")
			put(t, filepath.Join(top, "rules", "f"), "1\n")
			put(t, filepath.Join(top, "sub", "s"), "s\n")
			run(t, top, "add", ".")
			run(t, top, "commit", "-qm", "rules")
			before, err := take(t.Context(), top, c.observed, nil)
			if err != nil {
				t.Fatal(err)
			}
			put(t, filepath.Join(top, "rules", "f"), "2\n")
			run(t, top, "commit", "-qam", "f")
			// Dirty now, it is compared with what the earlier commit held.
			put(t, filepath.Join(top, "rules", "f"), "1\n")
			now, err := take(t.Context(), top, c.observed, before)
			if err != nil {
				t.Fatal(err)
			}
			// Only after the status, which would have said so.
			attrs := filepath.Join(top, "rules", ".gitattributes")
			os.Chmod(attrs, 0)
			t.Cleanup(func() { os.Chmod(attrs, 0o644) })
			if _, err := compared(now, before); err != nil {
				t.Fatal(err)
			}
			if _, ok := now.Unknown[c.observed]; ok != c.unknown || len(now.Unknown) > 1 {
				t.Errorf("unknown %v, want the whole directory %v", now.Unknown, c.unknown)
			}
		})
	}
}

// Review of PR #26: what the working tree holds is what Git would store of
// its files, whatever the index says to spare Git looking, and is found
// without writing to the repository. Each case lists the files that hold
// what HEAD held under no name, and one that changes no file finds no
// change at all; every case also gives, path by path, what git add -A
// stores once the index no longer spares Git looking (added), but where
// the case says Chroniclr takes files otherwise.
func TestStoredIsWhatFilesHoldWhateverTheIndexSays(t *testing.T) {
	t.Parallel()
	nfc, nfd := "sub/\u00e9", "sub/e\u0301"
	// respell removes the file at from and writes it again, as it was, at
	// to, and skips the case where the file system takes them apart.
	respell := func(from, to string) func(*testing.T, string) {
		return func(t *testing.T, top string) {
			data, _ := os.ReadFile(filepath.Join(top, from))
			os.Remove(filepath.Join(top, from))
			put(t, filepath.Join(top, to), string(data))
			x, err1 := os.Stat(filepath.Join(top, from))
			y, err2 := os.Stat(filepath.Join(top, to))
			if err1 != nil || err2 != nil || !os.SameFile(x, y) {
				t.Skipf("the file system takes %q and %q apart", from, to)
			}
		}
	}
	edit := func(t *testing.T, top string) { put(t, filepath.Join(top, "sub", "a"), "a\nb\n") }
	upper := func(t *testing.T, top string) {
		run(t, top, "config", "filter.up.clean", "tr a-z A-Z")
		put(t, filepath.Join(top, ".gitattributes"), "sub/a filter=up\n")
		run(t, top, "add", ".gitattributes")
		run(t, top, "add", "--renormalize", "sub/a")
		run(t, top, "commit", "-qm", "up")
	}
	// link commits sub/l as a symbolic link to a name holding a reference,
	// and checks it out as a file holding the name, as Git does where it
	// makes no links.
	link := func(t *testing.T, top string) {
		put(t, filepath.Join(top, "sub", "l"), "b corp/lib#9")
		id := strings.TrimSpace(gitOut(t, top, "hash-object", "-w", "sub/l"))
		run(t, top, "update-index", "--add", "--cacheinfo", "120000,"+id+",sub/l")
		run(t, top, "commit", "-qm", "link")
		run(t, top, "config", "core.symlinks", "false")
		put(t, filepath.Join(top, "sub", "l"), "b corp/lib#9 x")
	}
	for _, c := range []struct {
		name  string
		do    func(*testing.T, string)
		want  map[string]string
		apart bool
	}{
		{"a new file", func(t *testing.T, top string) { put(t, filepath.Join(top, "sub", "n"), "n\n") }, map[string]string{"sub/n": "n\n"}, false},
		{"a new file named with a line break", func(t *testing.T, top string) {
			if runtime.GOOS == "windows" {
				t.Skip("no line break in a name here")
			}
			put(t, filepath.Join(top, "sub", "n\nx"), "n\n")
		}, map[string]string{"sub/n\nx": "n\n"}, false},
		{"a new file larger than the limit", func(t *testing.T, top string) {
			put(t, filepath.Join(top, "sub", "n"), strings.Repeat("n", 1<<20+1))
		}, map[string]string{"sub/n": ""}, false},
		{"an edit", edit, map[string]string{"sub/a": "a\nb\n"}, false},
		{"an edit staged", func(t *testing.T, top string) { edit(t, top); run(t, top, "add", "sub/a") }, map[string]string{"sub/a": "a\nb\n"}, false},
		{"removed from the index", func(t *testing.T, top string) { run(t, top, "rm", "-q", "--cached", "sub/a") }, map[string]string{}, false},
		{"an edit to a file assumed unchanged", func(t *testing.T, top string) {
			run(t, top, "update-index", "--assume-unchanged", "sub/a")
			edit(t, top)
		}, map[string]string{"sub/a": "a\nb\n"}, false},
		{"an edit to a file skipped in the working tree", func(t *testing.T, top string) {
			run(t, top, "update-index", "--skip-worktree", "sub/a")
			edit(t, top)
		}, map[string]string{"sub/a": "a\nb\n"}, false},
		{"a file a sparse checkout leaves out", func(t *testing.T, top string) {
			run(t, top, "update-index", "--skip-worktree", "sub/a")
			os.Remove(filepath.Join(top, "sub", "a"))
		}, map[string]string{}, false},
		{"written again in another case", respell("sub/a", "sub/A"), nil, true},
		{"written again in another normalization", respell(nfc, nfd), nil, true},
		{"a file replaced by a directory", func(t *testing.T, top string) {
			os.Remove(filepath.Join(top, "sub", "a"))
			put(t, filepath.Join(top, "sub", "a", "x"), "x\n")
		}, map[string]string{"sub/a/x": "x\n"}, false},
		{"a directory replaced by a file", func(t *testing.T, top string) {
			os.RemoveAll(filepath.Join(top, "sub"))
			put(t, filepath.Join(top, "sub"), "s\n")
		}, map[string]string{"sub": "s\n"}, false},
		{"a directory replaced by a link out of the tree", func(t *testing.T, top string) {
			outside := t.TempDir()
			put(t, filepath.Join(outside, "a"), "outside\n")
			os.RemoveAll(filepath.Join(top, "sub"))
			if err := os.Symlink(outside, filepath.Join(top, "sub")); err != nil {
				t.Skip("no symbolic links here:", err)
			}
		}, nil, false},
		{"a file stored through a filter, edited to store the same", func(t *testing.T, top string) {
			upper(t, top)
			put(t, filepath.Join(top, "sub", "a"), "A\n")
		}, map[string]string{}, false},
		{"an edit after the rules of its filter are removed", func(t *testing.T, top string) {
			upper(t, top)
			os.Remove(filepath.Join(top, ".gitattributes"))
			edit(t, top)
		}, map[string]string{"sub/a": "a\nb\n"}, false},
		{"a new file named as Git quotes a name", func(t *testing.T, top string) {
			if runtime.GOOS == "windows" {
				t.Skip("no quote in a name here")
			}
			put(t, filepath.Join(top, `"b"`), "quoted\n")
		}, map[string]string{`"b"`: "quoted\n"}, false},
		{"a symbolic link checked out as a file", link, map[string]string{}, false},
		{"a symbolic link checked out as a file, put in the index again", func(t *testing.T, top string) {
			link(t, top)
			run(t, top, "rm", "-q", "--cached", "sub/l")
			run(t, top, "add", "sub/l")
		}, map[string]string{"sub/l": "b corp/lib#9 x"}, false},
		{"an edit to a file stored with CRLF where Git converts line endings", func(t *testing.T, top string) {
			put(t, filepath.Join(top, "sub", "c"), "old\r\n")
			run(t, top, "add", "sub/c")
			run(t, top, "commit", "-qm", "crlf")
			run(t, top, "config", "core.autocrlf", "true")
			put(t, filepath.Join(top, "sub", "c"), "new\r\n")
		}, map[string]string{"sub/c": "new\r\n"}, false},
		{"a file in conflict", func(t *testing.T, top string) {
			run(t, top, "checkout", "-qb", "side")
			put(t, filepath.Join(top, "sub", "a"), "side\n")
			run(t, top, "commit", "-qam", "side")
			run(t, top, "checkout", "-q", "-")
			put(t, filepath.Join(top, "sub", "a"), "main\n")
			run(t, top, "commit", "-qam", "main")
			// It fails, in conflict.
			exec.Command("git", "-C", top, "-c", "user.name=t", "-c", "user.email=t@example.com", "merge", "-q", "side").Run()
		}, map[string]string{"sub/a": "<<<<<<< HEAD\nmain\n=======\nside\n>>>>>>> side\n"}, false},
		{"an edit outside what a sparse checkout keeps", func(t *testing.T, top string) {
			run(t, top, "sparse-checkout", "set", "--cone", "--sparse-index", "kept")
			if _, err := os.Stat(filepath.Join(top, "sub")); err == nil {
				t.Fatal("the sparse checkout kept sub")
			}
			put(t, filepath.Join(top, "other"), "o\np\n")
		}, map[string]string{"other": "o\np\n"}, false},
		{"a new file outside what a sparse checkout keeps", func(t *testing.T, top string) {
			run(t, top, "sparse-checkout", "set", "--cone", "--sparse-index", "kept")
			put(t, filepath.Join(top, "sub", "n"), "n\n")
		}, map[string]string{"sub/n": "n\n"}, false},
		{"an ignored file removed from the index", func(t *testing.T, top string) {
			put(t, filepath.Join(top, ".gitignore"), "sub/a\n")
			edit(t, top)
			run(t, top, "rm", "-q", "--cached", "sub/a")
		}, map[string]string{".gitignore": "sub/a\n"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			top := repo(t)
			put(t, filepath.Join(top, filepath.FromSlash(nfc)), "e\n")
			run(t, top, "add", ".")
			run(t, top, "commit", "-qm", "e")
			c.do(t, top)
			state := gitState(t, top)
			changes, err := Stored(t.Context(), top, "HEAD", 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			if now := gitState(t, top); now != state {
				t.Fatalf("the Git directory changed:\n%s\n%s", state, now)
			}
			held := map[string]int{}
			for _, ch := range changes {
				held[ch.Before.ID]--
				held[ch.After.ID]++
			}
			got := map[string]string{}
			for _, ch := range changes {
				if ch.After.ID != "" && held[ch.After.ID] > 0 {
					got[ch.Path] = string(ch.After.Data)
				}
			}
			if !maps.Equal(got, c.want) && len(got)+len(c.want) > 0 {
				t.Fatalf("got %q, want %q", got, c.want)
			}
			if c.want != nil && len(c.want) == 0 && len(changes) > 0 {
				t.Fatalf("no file changed, and Git found %+v", changes)
			}
			if c.apart {
				return
			}
			got = map[string]string{}
			for _, ch := range changes {
				got[ch.Path] = ch.Before.ID + " " + ch.After.ID
			}
			if want := added(t, top); !maps.Equal(got, want) {
				t.Fatalf("stored %q, git add -A %q", got, want)
			}
		})
	}
}

// added returns, for each path where git add -A --sparse, run once the index no
// longer spares Git looking, stores something else than HEAD, the
// regular files HEAD and the index then hold there, as Stored gives them.
func added(t *testing.T, top string) map[string]string {
	t.Helper()
	for _, e := range strings.Split(gitOut(t, top, "ls-files", "-v", "-z"), "\x00") {
		tag, rel, ok := strings.Cut(e, " ")
		if !ok {
			continue
		}
		if tag != strings.ToUpper(tag) {
			run(t, top, "update-index", "--no-assume-unchanged", "--", rel)
		}
		if _, err := os.Lstat(filepath.Join(top, filepath.FromSlash(rel))); err == nil && strings.ToUpper(tag) == "S" {
			run(t, top, "update-index", "--no-skip-worktree", "--", rel)
		}
	}
	run(t, top, "add", "-A", "--sparse")
	out := map[string]string{}
	parts := strings.Split(gitOut(t, top, "diff-index", "--cached", "-z", "--no-abbrev", "HEAD"), "\x00")
	for i := 0; i+1 < len(parts); i += 2 {
		f := strings.Fields(strings.TrimPrefix(parts[i], ":"))
		before, after := regular(f[0], f[2]), regular(f[1], f[3])
		if before.ID != "" || after.ID != "" {
			out[parts[i+1]] = before.ID + " " + after.ID
		}
	}
	return out
}

// gitOut runs Git in dir and returns what it prints.
func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}

// Review of PR #26: an object the repository lacks, as a partial clone
// lacks what it did not fetch, leaves what is there unknown, not empty,
// and is not fetched; a linked working tree finds the objects its
// repository shares.
func TestStoredTellsWhatTheRepositoryLacks(t *testing.T) {
	t.Parallel()
	top := repo(t)
	put(t, filepath.Join(top, "sub", "a"), "a2\n")
	run(t, top, "commit", "-qam", "2")
	run(t, top, "config", "uploadpack.allowFilter", "true")
	url := filepath.ToSlash(top)
	if !strings.HasPrefix(url, "/") {
		url = "/" + url
	}
	clone := filepath.Join(t.TempDir(), "clone")
	run(t, top, "clone", "-q", "--filter=blob:none", "file://"+url, clone)
	put(t, filepath.Join(clone, "sub", "a"), "a3\n")
	// A file larger than the limit is left out, which is not unknown.
	put(t, filepath.Join(clone, "sub", "big"), "0123456789")
	state := gitState(t, clone)
	changes, err := Stored(t.Context(), clone, "HEAD~1", 4)
	var inc *Incomplete
	if !errors.As(err, &inc) || len(inc.Unknown) != 1 || inc.Unknown["sub/a"] == "" {
		t.Fatalf("what the clone lacks: %v", err)
	}
	slices.SortFunc(changes, func(x, y Change) int { return strings.Compare(x.Path, y.Path) })
	if len(changes) != 2 || changes[0].Before.Data != nil || string(changes[0].After.Data) != "a3\n" ||
		changes[1].After.ID == "" || changes[1].After.Data != nil {
		t.Fatalf("%+v", changes)
	}
	if now := gitState(t, clone); now != state {
		t.Fatalf("the Git directory changed: %s", lineDiff(state, now))
	}

	// A filter that fails leaves a file edited not stored: an error, not
	// nothing there. The file is edited so that Git stores it whatever
	// the index's stat data say.
	run(t, top, "config", "filter.fail.clean", "false")
	run(t, top, "config", "filter.fail.required", "true")
	put(t, filepath.Join(top, ".gitattributes"), "sub/a filter=fail\n")
	put(t, filepath.Join(top, "sub", "a"), "a five\n")
	if _, err := Stored(t.Context(), top, "HEAD", 1<<20); err == nil || errors.As(err, &inc) {
		t.Fatalf("a filter that failed: %v", err)
	}
	os.Remove(filepath.Join(top, ".gitattributes"))
	run(t, top, "checkout", "--", "sub/a")

	linked := filepath.Join(t.TempDir(), "linked")
	run(t, top, "worktree", "add", "-q", linked)
	put(t, filepath.Join(linked, "sub", "a"), "a4\n")
	changes, err = Stored(t.Context(), linked, "HEAD~1", 1<<20)
	if err != nil || len(changes) != 1 || string(changes[0].Before.Data) != "a\n" || string(changes[0].After.Data) != "a4\n" {
		t.Fatalf("a linked working tree: %+v %v", changes, err)
	}
}

// Review of PR #26: an object ID is as long as the repository's object
// format makes it.
func TestStoredReadsAnyObjectFormat(t *testing.T) {
	t.Parallel()
	top, _ := filepath.EvalSymlinks(t.TempDir())
	put(t, filepath.Join(top, "a"), "a\n")
	put(t, filepath.Join(top, "b"), "b\n")
	run(t, top, "init", "-q", "--template=", "--object-format=sha256")
	run(t, top, "add", ".")
	run(t, top, "commit", "-qm", "init")
	os.Remove(filepath.Join(top, "b"))
	put(t, filepath.Join(top, "a"), "a2\n")
	changes, err := Stored(t.Context(), top, "HEAD", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(changes, func(x, y Change) int { return strings.Compare(x.Path, y.Path) })
	if len(changes) != 2 || string(changes[0].After.Data) != "a2\n" || len(changes[0].After.ID) != 64 ||
		string(changes[1].Before.Data) != "b\n" || changes[1].After.ID != "" {
		t.Fatalf("%+v", changes)
	}
}

// Review of PR #26: a file that cannot be read leaves what is there
// unknown, as Git is not asked to store it, in conflict or not.
func TestStoredLeavesWhatCannotBeRead(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a file from being read here")
	}
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprint("in conflict ", conflict), func(t *testing.T) {
			t.Parallel()
			top := repo(t)
			if conflict {
				run(t, top, "checkout", "-qb", "side")
				put(t, filepath.Join(top, "sub", "a"), "side\n")
				run(t, top, "commit", "-qam", "side")
				run(t, top, "checkout", "-q", "-")
				put(t, filepath.Join(top, "sub", "a"), "main\n")
				run(t, top, "commit", "-qam", "main")
				exec.Command("git", "-C", top, "-c", "user.name=t", "-c", "user.email=t@example.com", "merge", "-q", "side").Run()
			}
			put(t, filepath.Join(top, "sub", "a"), "a corp/lib#1\n")
			put(t, filepath.Join(top, "other"), "o2\n")
			locked := filepath.Join(top, "sub", "a")
			os.Chmod(locked, 0)
			t.Cleanup(func() { os.Chmod(locked, 0o644) })
			changes, err := Stored(t.Context(), top, "HEAD", 1<<20)
			var inc *Incomplete
			if !errors.As(err, &inc) || inc.Unknown["sub/a"] == "" {
				t.Fatalf("a file that cannot be read: %v", err)
			}
			other := false
			for _, ch := range changes {
				if ch.Path == "sub/a" && ch.After.ID != "" {
					t.Errorf("stored what could not be read: %+v", ch)
				}
				if ch.Path == "other" {
					other = string(ch.After.Data) == "o2\n"
				}
			}
			if !other {
				t.Errorf("the rest of the tree is not stored: %+v", changes)
			}
		})
	}
}

// Review of PR #26 (F23): Git takes an entry whose file changed no earlier
// than the index was written to say nothing of what the file holds, and
// reads the file; Stored keeps that, though Git writes its copy of the
// index again before it stores the files.
func TestStoredReadsWhatTheIndexCannotVouchFor(t *testing.T) {
	t.Parallel()
	top := repo(t)
	run(t, top, "update-index", "--assume-unchanged", "other")
	a, index := filepath.Join(top, "sub", "a"), filepath.Join(top, ".git", "index")
	then := time.Now().Add(-time.Hour)
	put(t, a, "x\n")
	os.Chtimes(a, then, then)
	run(t, top, "update-index", "sub/a")
	restate(t, index, "sub/a", strings.TrimSpace(gitOut(t, top, "rev-parse", "HEAD:sub/a")))
	os.Chtimes(index, then, then)
	changes, err := Stored(t.Context(), top, "HEAD", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].Path != "sub/a" || string(changes[0].After.Data) != "x\n" {
		t.Fatalf("%+v", changes)
	}
}

// restate gives the entry for name in the index at path the object id,
// keeping the stat data Git recorded for the file, as an index written in
// the second the file changed would hold it.
func restate(t *testing.T, path, name, id string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || binary.BigEndian.Uint32(data[4:]) != 2 {
		t.Fatalf("not an index of version 2: %v", err)
	}
	off := 12
	for range binary.BigEndian.Uint32(data[8:]) {
		n := int(binary.BigEndian.Uint16(data[off+60:]) & 0xfff)
		if string(data[off+62:off+62+n]) == name {
			if _, err := hex.Decode(data[off+40:off+60], []byte(id)); err != nil {
				t.Fatal(err)
			}
			sum := sha1.Sum(data[:len(data)-20])
			copy(data[len(data)-20:], sum[:])
			if err := os.WriteFile(path, data, 0o644); err != nil {
				t.Fatal(err)
			}
			return
		}
		off += (62 + n + 8) &^ 7
	}
	t.Fatalf("no entry for %s", name)
}

// Review of PR #26 (F24): the path of the repository is data, which Git
// is given and hands back whole, whatever it holds.
func TestStoredFindsTheRepositoryWhateverItsPath(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"line\nbreak", "trailing\n", `"quoted`, "list" + string(os.PathListSeparator) + "separator", "tab\tx", ` space`, `back\slash`} {
		t.Run(fmt.Sprintf("%q", name), func(t *testing.T) {
			t.Parallel()
			if runtime.GOOS == "windows" && strings.ContainsAny(name, "\n\t\"\\") {
				t.Skip("no such name here")
			}
			base, _ := filepath.EvalSymlinks(t.TempDir())
			top := filepath.Join(base, name, "r")
			put(t, filepath.Join(top, "a"), "a\n")
			put(t, filepath.Join(top, "b"), "b\n")
			run(t, top, "init", "-q", "--template=")
			run(t, top, "add", ".")
			run(t, top, "commit", "-qm", "init")
			put(t, filepath.Join(top, "a"), "a2\n")
			changes, err := Stored(t.Context(), top, "HEAD", 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			if len(changes) != 1 || changes[0].Path != "a" || string(changes[0].After.Data) != "a2\n" {
				t.Fatalf("%+v", changes)
			}
			s, err := Take(t.Context(), top, nil)
			if err != nil || len(s.Dirty) != 1 || len(s.Unknown) > 0 {
				t.Fatalf("%v %+v", err, s)
			}
		})
	}
}
