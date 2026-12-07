package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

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
	w.Meet(root)
	if w.Trees[root].Last == nil || w.Trees[root].Gap == "" {
		t.Fatalf("met: last %v, gap %q", w.Trees[root].Last != nil, w.Trees[root].Gap)
	}
	os.WriteFile(filepath.Join(root, "a"), []byte("changed\n"), 0o644)
	if err := w.Observe(root); err != nil {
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
