package worktree

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func put(t *testing.T, path, text string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func repo(t *testing.T) string {
	t.Helper()
	top, _ := filepath.EvalSymlinks(t.TempDir())
	put(t, filepath.Join(top, "sub", "a"), "a\n")
	put(t, filepath.Join(top, "sub", "b"), "b\n")
	put(t, filepath.Join(top, "other"), "o\n")
	run(t, top, "init", "-q")
	run(t, top, "add", ".")
	run(t, top, "commit", "-qm", "init")
	return top
}

func since(t *testing.T, dir string, before *Snapshot) ([]string, *Snapshot) {
	t.Helper()
	changed, now, err := Since(dir, before)
	if err != nil {
		t.Fatal(err)
	}
	return changed, now
}

func TestSinceSeesEveryKindOfChangeUnderTheDirectory(t *testing.T) {
	top := repo(t)
	sub := filepath.Join(top, "sub")
	put(t, filepath.Join(sub, "dirty"), "untracked before\n")
	before, err := Take(sub)
	if err != nil {
		t.Fatal(err)
	}
	if changed, _ := since(t, sub, before); len(changed) != 0 {
		t.Fatalf("nothing changed, got %v", changed)
	}
	put(t, filepath.Join(sub, "a"), "changed\n")
	os.Remove(filepath.Join(sub, "b"))
	put(t, filepath.Join(sub, "new"), "n\n")
	put(t, filepath.Join(top, "other"), "outside sub\n")
	changed, now := since(t, sub, before)
	want := []string{"sub/a", "sub/b", "sub/new"}
	if !slices.Equal(changed, want) {
		t.Fatalf("got %v, want %v", changed, want)
	}
	// A file dirty before the turn that changes again is seen; one that
	// stays as it was is not.
	time.Sleep(10 * time.Millisecond)
	put(t, filepath.Join(sub, "dirty"), "changed again\n")
	if changed, _ := since(t, sub, now); !slices.Equal(changed, []string{"sub/dirty"}) {
		t.Fatalf("got %v", changed)
	}
}

func TestSinceSeesCommitsAndResets(t *testing.T) {
	top := repo(t)
	before, _ := Take(top)
	put(t, filepath.Join(top, "sub", "a"), "committed\n")
	run(t, top, "commit", "-qam", "c")
	changed, after := since(t, top, before)
	if !slices.Equal(changed, []string{"sub/a"}) {
		t.Fatalf("commit: got %v", changed)
	}
	// A commit that no longer exists is compared as an empty tree.
	run(t, top, "reset", "-q", "--hard", "HEAD~1")
	after.Head = "0123456789012345678901234567890123456789"
	if changed, _ := since(t, top, after); len(changed) != 3 {
		t.Fatalf("lost commit: got %v", changed)
	}
}

func TestTakeBeforeTheFirstCommitAndWithConflicts(t *testing.T) {
	top, _ := filepath.EvalSymlinks(t.TempDir())
	run(t, top, "init", "-q")
	put(t, filepath.Join(top, "with space"), "x\n")
	s, err := Take(top)
	if err != nil || s.Head != "" || s.Dirty["with space"] == (File{}) {
		t.Fatalf("initial: %+v %v", s, err)
	}
	run(t, top, "add", ".")
	run(t, top, "commit", "-qm", "a")
	run(t, top, "checkout", "-qb", "other")
	put(t, filepath.Join(top, "with space"), "other\n")
	run(t, top, "commit", "-qam", "b")
	run(t, top, "checkout", "-q", "-")
	put(t, filepath.Join(top, "with space"), "main\n")
	run(t, top, "commit", "-qam", "c")
	exec.Command("git", "-C", top, "-c", "user.name=t", "-c", "user.email=t@example.com", "merge", "-q", "other").Run()
	if s, _ := Take(top); s.Dirty["with space"] == (File{}) || s.Head == "" {
		t.Fatalf("conflict not recorded: %+v", s)
	}
}

func TestTakeOutsideGit(t *testing.T) {
	if _, err := Take(t.TempDir()); err != ErrNotGit {
		t.Fatalf("got %v", err)
	}
}

// Review of PR #10, P2-1: a dirty file rewritten with the same size and
// times is seen.
func TestSinceSeesARewriteThatKeepsSizeAndTimes(t *testing.T) {
	top := repo(t)
	path := filepath.Join(top, "sub", "a")
	put(t, path, "one\n")
	fi, _ := os.Stat(path)
	before, _ := Take(top)
	put(t, path, "two\n")
	os.Chtimes(path, fi.ModTime(), fi.ModTime())
	if changed, _ := since(t, top, before); !slices.Equal(changed, []string{"sub/a"}) {
		t.Fatalf("got %v", changed)
	}
}

// Where the file system keeps a change time, files are not read: a large
// untracked file costs nothing to record.
func TestFilesWithAChangeTimeAreNotRead(t *testing.T) {
	top := repo(t)
	path := filepath.Join(top, "unreadable")
	put(t, path, "x")
	os.Chmod(path, 0)
	defer os.Chmod(path, 0o644)
	if m, _ := metadata(path, mustStat(t, path)); m == "" {
		t.Skip("no change time on this file system")
	}
	s, err := Take(top)
	if err != nil {
		t.Fatal(err)
	}
	f := s.Dirty["unreadable"]
	if f.Meta == "" || f.Sum != "" {
		t.Fatalf("file was read: %+v", f)
	}
}

func mustStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

// Whether Git can be used is told by how it failed, not by its message,
// which follows the locale.
func TestOutsideGitWhateverTheLocale(t *testing.T) {
	t.Setenv("LC_ALL", "ja_JP.UTF-8")
	t.Setenv("LANGUAGE", "ja")
	if _, err := Take(t.TempDir()); err != ErrNotGit {
		t.Fatalf("got %v", err)
	}
}

// A file that could not be examined was not observed: it is an error, not
// a state that two different contents would share.
func TestAFileThatCannotBeExaminedIsNotObserved(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not stop this user")
	}
	top := repo(t)
	put(t, filepath.Join(top, "locked", "f"), "x")
	os.Chmod(filepath.Join(top, "locked"), 0)
	defer os.Chmod(filepath.Join(top, "locked"), 0o755)
	s := &Snapshot{Top: top}
	if _, err := s.file("locked/f"); err == nil {
		t.Fatal("a file that could not be examined was observed")
	}
	if f, err := s.file("gone"); err != nil || f.Sum != "absent" {
		t.Fatalf("a missing file is a state: %+v %v", f, err)
	}
}
