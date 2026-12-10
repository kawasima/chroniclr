package session

import (
	"github.com/kawasima/chroniclr/internal/testenv"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// gitTree makes a repository at a new directory, with its links resolved
// as a key is, holding the files given, committed.
func gitTree(t *testing.T, files ...string) string {
	t.Helper()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	for _, f := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(root, f)), 0o755)
		os.WriteFile(filepath.Join(root, f), []byte(f+"\n"), 0o644)
	}
	for _, args := range [][]string{{"init", "-q", "--template="}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-qm", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return root
}

// TestMain keeps the state of every session apart from the user's, in one
// directory the tests share: each test is a session of its own
// (testenv.SessionID).
// A test that looks at the directory itself makes one of its own
// (stateDir), and does not run in parallel.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "chroniclr-state-")
	if err != nil {
		panic(err)
	}
	os.Setenv("CHRONICLR_STATE_DIR", dir)
	done := testenv.Git()
	code := m.Run()
	done()
	os.RemoveAll(dir)
	os.Exit(code)
}

// hook runs fn on the work as a hook does, in a process of its own: the
// work is read from where the session keeps it, and kept again.
func hook(t *testing.T, fn func(w *Work)) *Work {
	t.Helper()
	var got *Work
	if _, err := Update(t.Context(), testenv.SessionID(t, ""), true, Event{}, func(s *State) error { fn(&s.Work); got = &s.Work; return nil }); err != nil {
		t.Fatal(err)
	}
	return got
}

// lock makes dir unreadable until the test ends or the function returned
// is called.
func lock(t *testing.T, dir string) func() {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a directory from being read")
	}
	os.Chmod(dir, 0)
	unlock := func() { os.Chmod(dir, 0o755) }
	t.Cleanup(unlock)
	return unlock
}

// A file that could not be read is not taken for one gone, nor for one
// that came when it can be read again, whether it could not be read at an
// observation or at the record a turn started from, which the session
// keeps between hooks: the place that could not be read is told as it is,
// since what it held then is not known.
func TestWhatCouldNotBeReadIsToldAsItIs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		unread string // when the place could not be read
		want   []string
	}{
		{"record", []string{"blocked/"}},
		{"observation", []string{"blocked/"}},
		// What changed there is not known at either, so nothing is told.
		{"both", nil},
	} {
		t.Run(c.unread, func(t *testing.T) {
			t.Parallel()
			root := gitTree(t, "a", "blocked/tracked")
			blocked := filepath.Join(root, "blocked")
			os.WriteFile(filepath.Join(blocked, "untracked"), nil, 0o644)
			unlock := func() {}
			if c.unread != "observation" {
				unlock = lock(t, blocked)
			}
			hook(t, func(w *Work) { w.Meet(t.Context(), root) })
			unlock()
			// Every kind of file there changes.
			os.WriteFile(filepath.Join(blocked, "tracked"), []byte("changed"), 0o644)
			os.Remove(filepath.Join(blocked, "untracked"))
			os.WriteFile(filepath.Join(blocked, "new"), nil, 0o644)
			if c.unread != "record" {
				unlock = lock(t, blocked)
			}
			w := hook(t, func(w *Work) { w.Observe(t.Context(), root) })
			unlock()
			if got := w.Changed(root); !slices.Equal(got, c.want) {
				t.Errorf("changed %v, want %v", got, c.want)
			}
		})
	}
}

// A file that went unreadable since it was dirty is not compared, and
// does not keep what could be read from being found: files of the tree,
// or a repository nested in it.
func TestWhatCannotBeReadLeavesTheRestObserved(t *testing.T) {
	t.Parallel()
	for _, blocked := range []string{"tracked", "nested"} {
		t.Run(blocked, func(t *testing.T) {
			t.Parallel()
			root := gitTree(t, "a", "blocked/b")
			if blocked == "nested" {
				exec.Command("git", "init", "-q", "--template=", filepath.Join(root, "blocked")).Run()
			}
			os.WriteFile(filepath.Join(root, "blocked", "b"), []byte("dirty\n"), 0o644)
			hook(t, func(w *Work) { w.Meet(t.Context(), root) })
			lock(t, filepath.Join(root, "blocked"))
			os.WriteFile(filepath.Join(root, "a"), []byte("changed\n"), 0o644)
			w := hook(t, func(w *Work) { w.Observe(t.Context(), root) })
			if !slices.Equal(w.Changed(root), []string{"a", "blocked/"}) || w.Unobserved()[root] == "" {
				t.Errorf("changed %v, unobserved %q, want a, blocked/ and a gap", w.Changed(root), w.Unobserved()[root])
			}
		})
	}
}

// A tree whose key leads to another directory since it was met, through a
// link put in its place, or to none, is not recorded, observed or checked
// there: its failure is told at every hook, and its changes stay. One that
// was in Git and no longer is leaves a gap.
func TestATreeWhoseDirectoryIsGoneIsTold(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege")
	}
	for _, then := range []string{"linked", "removed", "outside Git"} {
		t.Run(then, func(t *testing.T) {
			t.Parallel()
			root := gitTree(t, "a")
			hook(t, func(w *Work) { w.Meet(t.Context(), root) })
			os.WriteFile(filepath.Join(root, "a"), []byte("changed\n"), 0o644)
			hook(t, func(w *Work) { w.Observe(t.Context(), root) })
			moved := root + "-moved"
			os.Rename(root, moved)
			t.Cleanup(func() { os.RemoveAll(moved) })
			switch then {
			case "linked":
				other := gitTree(t, "a", ".chroniclr/x")
				os.Symlink(other, root)
			case "outside Git":
				os.Mkdir(root, 0o755)
			}
			w := hook(t, func(w *Work) { w.Restart(t.Context()); w.ObserveAll(t.Context()) })
			why := w.Unobserved()[root]
			if then == "outside Git" {
				if why == "" || !slices.Equal(w.Changed(root), []string{"a"}) {
					t.Errorf("unobserved %q, changed %v, want a gap and a", why, w.Changed(root))
				}
				return
			}
			if why == "" || len(w.Changed(root)) > 0 || !slices.Equal(slices.Sorted(maps.Keys(w.Trees[root].Changed)), []string{"a"}) {
				t.Errorf("unobserved %q, changed to check %v, kept %v, want a failure, none and a", why, w.Changed(root), w.Trees[root].Changed)
			}
		})
	}
}

// What an observation found holds when it could not find all: the changes
// it saw are kept, and the part it could not see is a gap told until the
// changes are settled.
func TestAnIncompleteObservationKeepsWhatItFound(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a directory from being read")
	}
	root, _ := filepath.EvalSymlinks(t.TempDir())
	os.WriteFile(filepath.Join(root, "a"), []byte("a\n"), 0o644)
	for _, args := range [][]string{{"init", "-q", "--template="}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-qm", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	blocked := filepath.Join(root, "blocked")
	os.Mkdir(blocked, 0o755)
	os.WriteFile(filepath.Join(blocked, "x"), nil, 0o644)
	os.Chmod(blocked, 0)
	t.Cleanup(func() { os.Chmod(blocked, 0o755) })
	var w Work
	w.Meet(t.Context(), root)
	if w.Trees[root].Last == nil || w.Trees[root].Gap == "" {
		t.Fatalf("met: last %v, gap %q", w.Trees[root].Last != nil, w.Trees[root].Gap)
	}
	os.WriteFile(filepath.Join(root, "a"), []byte("changed\n"), 0o644)
	if err := w.Observe(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(w.Changed(root), "a") || w.Unobserved()[root] == "" {
		t.Errorf("changed %v, unobserved %q", w.Changed(root), w.Unobserved()[root])
	}
}

// Each reason part of the work went unobserved stays until the changes are
// settled: a later one is added, never put in its place.
func TestEveryReasonForAGapIsKept(t *testing.T) {
	t.Parallel()
	var tree Tree
	tree.gap("recording failed")
	tree.gap("part could not be read")
	tree.gap("recording failed")
	if want := "recording failed; part could not be read"; tree.Gap != want {
		t.Errorf("gap %q, want %q", tree.Gap, want)
	}
}

// A file changed where it can be read is found, however the places that
// cannot be read move from one observation to the next.
func TestAChangeIsFoundWhereverTheUnreadPlacesMove(t *testing.T) {
	t.Parallel()
	root := gitTree(t, "x/f", "y/g")
	unlockX := lock(t, filepath.Join(root, "x"))
	hook(t, func(w *Work) { w.Meet(t.Context(), root) })
	unlockX()
	unlockY := lock(t, filepath.Join(root, "y"))
	hook(t, func(w *Work) { w.Observe(t.Context(), root) })
	os.WriteFile(filepath.Join(root, "x", "f"), []byte("changed\n"), 0o644)
	hook(t, func(w *Work) { w.Observe(t.Context(), root) })
	unlockY()
	w := hook(t, func(w *Work) { w.Observe(t.Context(), root) })
	if got := w.Changed(root); !slices.Contains(got, "x/f") {
		t.Errorf("changed %v, want x/f among them", got)
	}
}

// A file changed and then made unreadable is told as the place that cannot
// be read at the end of the turn, before the next turn records the tree
// afresh.
func TestAChangeHiddenBeforeTheTurnEndsIsTold(t *testing.T) {
	t.Parallel()
	root := gitTree(t, "a", "x/f")
	hook(t, func(w *Work) { w.Meet(t.Context(), root) })
	os.WriteFile(filepath.Join(root, "x", "f"), []byte("changed\n"), 0o644)
	unlock := lock(t, filepath.Join(root, "x"))
	w := hook(t, func(w *Work) { w.Observe(t.Context(), root) })
	if got := w.Changed(root); !slices.Equal(got, []string{"x/"}) {
		t.Errorf("changed %v, want x/", got)
	}
	unlock()
	w = hook(t, func(w *Work) { w.Restart(t.Context()); w.Meet(t.Context(), root); w.Observe(t.Context(), root) })
	if got := w.Changed(root); !slices.Contains(got, "x/") {
		t.Errorf("changed after the next prompt %v, want x/ kept", got)
	}
}

// Rules Git reads from outside the tree that cannot be read leave nothing
// of the tree known, even where a directory that cannot be read explains
// part of what Git said: Git lists what they would have it ignore.
func TestUnreadRulesOutsideTheTreeLeaveNothingKnown(t *testing.T) {
	t.Parallel()
	root := gitTree(t, "a", "x/f")
	exclude := filepath.Join(root, ".git", "info", "exclude")
	os.MkdirAll(filepath.Dir(exclude), 0o755)
	os.WriteFile(exclude, []byte("junk\n"), 0o644)
	os.WriteFile(filepath.Join(root, "junk"), nil, 0o644)
	hook(t, func(w *Work) { w.Meet(t.Context(), root) })
	lock(t, filepath.Join(root, "x"))
	lock(t, exclude)
	w := hook(t, func(w *Work) { w.Observe(t.Context(), root) })
	if got := w.Changed(root); !slices.Equal(got, []string{"./"}) {
		t.Errorf("changed %v, want the whole tree, ./, since nothing of it is known", got)
	}
}

// A directory that cannot be read in a nested repository, which Git tells
// of through the outer one, nor one Git ignores, leaves the rest of the
// tree unknown or is told as a change.
func TestAPlaceGitNeedsNotIsNoGap(t *testing.T) {
	t.Parallel()
	for _, place := range []string{"nested", "ignored"} {
		t.Run(place, func(t *testing.T) {
			t.Parallel()
			root := gitTree(t, "a", ".gitignore", "y/g")
			os.WriteFile(filepath.Join(root, ".gitignore"), []byte("ignored/\n"), 0o644)
			var locked string
			switch place {
			case "nested":
				inner := gitTree(t, "f", "locked/g")
				exec.Command("git", "-C", root, "-c", "protocol.file.allow=always", "submodule", "add", "-q", inner, "sub").Run()
				exec.Command("git", "-C", root, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "sub").Run()
				locked = filepath.Join(root, "sub", "locked")
			case "ignored":
				locked = filepath.Join(root, "ignored")
				os.Mkdir(locked, 0o755)
			}
			lock(t, locked)
			unlockY := lock(t, filepath.Join(root, "y"))
			hook(t, func(w *Work) { w.Meet(t.Context(), root) })
			unlockY()
			os.WriteFile(filepath.Join(root, "a"), []byte("changed\n"), 0o644)
			w := hook(t, func(w *Work) { w.Observe(t.Context(), root) })
			if got := w.Changed(root); !slices.Equal(got, []string{"a", "y/"}) {
				t.Errorf("changed %v, want a and y/", got)
			}
		})
	}
}

// Rules of what to ignore above the directory observed, which Git reads
// for it, that cannot be read leave nothing of it known, whatever else
// cannot be read.
func TestUnreadRulesAboveTheDirectoryLeaveNothingKnown(t *testing.T) {
	t.Parallel()
	root := gitTree(t, ".gitignore", "a/f", "a/y/g")
	os.WriteFile(filepath.Join(root, ".gitignore"), []byte("*.tmp\n"), 0o644)
	os.WriteFile(filepath.Join(root, "a", "x.tmp"), nil, 0o644)
	dir := filepath.Join(root, "a")
	unlockRules := lock(t, filepath.Join(root, ".gitignore"))
	unlockY := lock(t, filepath.Join(dir, "y"))
	hook(t, func(w *Work) { w.Meet(t.Context(), dir) })
	unlockRules()
	unlockY()
	w := hook(t, func(w *Work) { w.Observe(t.Context(), dir) })
	if got := w.Changed(dir); !slices.Equal(got, []string{"./"}) {
		t.Errorf("changed %v, want the whole directory, ./", got)
	}
}

// A repository nested in a place that could not be read at either
// observation is not compared either: whether it is part of the tree is
// not known, as when the rules that would have Git ignore it cannot be
// read.
func TestARepositoryInAPlaceNotReadIsNotCompared(t *testing.T) {
	t.Parallel()
	root := gitTree(t, ".gitignore", "a")
	os.WriteFile(filepath.Join(root, ".gitignore"), []byte("nested/\n"), 0o644)
	nested := filepath.Join(root, "nested")
	os.Mkdir(nested, 0o755)
	os.WriteFile(filepath.Join(nested, "f"), []byte("x\n"), 0o644)
	exec.Command("git", "-C", nested, "init", "-q", "--template=").Run()
	lock(t, filepath.Join(root, ".gitignore"))
	hook(t, func(w *Work) { w.Meet(t.Context(), root) })
	os.WriteFile(filepath.Join(nested, "f"), []byte("y\n"), 0o644)
	w := hook(t, func(w *Work) { w.Observe(t.Context(), root) })
	if got := w.Changed(root); len(got) > 0 {
		t.Errorf("changed %v, want none: the tree was not known at either observation", got)
	}
}
