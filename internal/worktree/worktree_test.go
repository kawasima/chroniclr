package worktree

import (
	"os"
	"os/exec"
	"path/filepath"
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
	want := []string{filepath.Join(sub, "a"), filepath.Join(sub, "b"), filepath.Join(sub, "new")}
	if !slices.Equal(changed, want) {
		t.Fatalf("got %v, want %v", changed, want)
	}
	// A file dirty before the turn that changes again is seen; one that
	// stays as it was is not.
	time.Sleep(10 * time.Millisecond)
	put(t, filepath.Join(sub, "dirty"), "changed again\n")
	if changed, _ := since(t, sub, now); !slices.Equal(changed, []string{filepath.Join(sub, "dirty")}) {
		t.Fatalf("got %v", changed)
	}
}

func TestSinceSeesCommitsAndResets(t *testing.T) {
	top := repo(t)
	before, _ := Take(top)
	put(t, filepath.Join(top, "sub", "a"), "committed\n")
	run(t, top, "commit", "-qam", "c")
	changed, after := since(t, top, before)
	if !slices.Equal(changed, []string{filepath.Join(top, "sub", "a")}) {
		t.Fatalf("commit: got %v", changed)
	}
	// A commit that no longer exists is compared as an empty tree.
	run(t, top, "reset", "-q", "--hard", "HEAD~1")
	after.Head = "0123456789012345678901234567890123456789"
	if changed, _ := since(t, top, after); len(changed) != 3 {
		t.Fatalf("lost commit: got %v", changed)
	}
}

func TestTakeOutsideGit(t *testing.T) {
	if _, err := Take(t.TempDir()); err != ErrNotGit {
		t.Fatalf("got %v", err)
	}
}
