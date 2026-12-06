package worktree

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	// No maintenance in the background: a fixture is copied while it runs.
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
		"-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)...)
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

// repo is a working tree with sub/a, sub/b and other committed. It is made
// once and copied: Git would take three processes per test.
func repo(t *testing.T) string {
	t.Helper()
	template.once.Do(func() {
		dir, err := os.MkdirTemp("", "worktree-fixture-")
		if err != nil {
			t.Fatal(err)
		}
		template.dir = dir
		put(t, filepath.Join(dir, "sub", "a"), "a\n")
		put(t, filepath.Join(dir, "sub", "b"), "b\n")
		put(t, filepath.Join(dir, "other"), "o\n")
		run(t, dir, "init", "-q", "--template=")
		run(t, dir, "add", ".")
		run(t, dir, "commit", "-qm", "init")
	})
	top, _ := filepath.EvalSymlinks(t.TempDir())
	if err := os.CopyFS(top, os.DirFS(template.dir)); err != nil {
		t.Fatal(err)
	}
	return top
}

var template struct {
	once sync.Once
	dir  string
}

func TestMain(m *testing.M) {
	code := m.Run()
	if template.dir != "" {
		os.RemoveAll(template.dir)
	}
	os.Exit(code)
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
	t.Parallel()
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
	put(t, filepath.Join(sub, "dirty"), "changed again\n")
	if changed, _ := since(t, sub, now); !slices.Equal(changed, []string{"sub/dirty"}) {
		t.Fatalf("got %v", changed)
	}
}

func TestSinceSeesCommitsAndResets(t *testing.T) {
	t.Parallel()
	top := repo(t)
	before, _ := Take(top)
	put(t, filepath.Join(top, "sub", "a"), "committed\n")
	run(t, top, "commit", "-qam", "c")
	changed, after := since(t, top, before)
	if !slices.Equal(changed, []string{"sub/a"}) {
		t.Fatalf("commit: got %v", changed)
	}
	// Committing a change already observed changes no file (#15); a file
	// changed again as it is committed is still seen.
	put(t, filepath.Join(top, "sub", "a"), "observed\n")
	put(t, filepath.Join(top, "sub", "b"), "observed\n")
	dirty, _ := Take(top)
	put(t, filepath.Join(top, "sub", "b"), "changed as committed\n")
	run(t, top, "commit", "-qam", "observed")
	if changed, _ := since(t, top, dirty); !slices.Equal(changed, []string{"sub/b"}) {
		t.Fatalf("commit of observed changes: got %v", changed)
	}
	run(t, top, "reset", "-q", "--hard", "HEAD~1")
	// A commit that no longer exists is compared as an empty tree.
	run(t, top, "reset", "-q", "--hard", "HEAD~1")
	after.Head = "0123456789012345678901234567890123456789"
	if changed, _ := since(t, top, after); len(changed) != 3 {
		t.Fatalf("lost commit: got %v", changed)
	}
}

func TestTakeBeforeTheFirstCommit(t *testing.T) {
	t.Parallel()
	// Review of PR #10, fifth round: the first commit is compared with no
	// commit at all, whatever the repository's object format.
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			top, _ := filepath.EvalSymlinks(t.TempDir())
			run(t, top, "init", "-q", "--template=", "--object-format="+format)
			put(t, filepath.Join(top, "with space"), "x\n")
			s, err := Take(top)
			if err != nil || s.Head != "" || s.Dirty["with space"] == (File{}) {
				t.Fatalf("initial: %+v %v", s, err)
			}
			// Only the file made after the snapshot changed: the other was
			// observed as it is committed.
			put(t, filepath.Join(top, "made later"), "y\n")
			run(t, top, "add", ".")
			run(t, top, "commit", "-qm", "first")
			if changed, _, err := Since(top, s); err != nil || len(changed) != 1 || changed[0] != "made later" {
				t.Fatalf("after the first commit: %v %v", changed, err)
			}
		})
	}
}

// A file in conflict is recorded. The conflict is written into the index
// as a merge leaves it, without merging.
func TestTakeWithAConflict(t *testing.T) {
	t.Parallel()
	top := repo(t)
	put(t, filepath.Join(top, "with space"), "<<<<<<< ours\n")
	cmd := exec.Command("git", "-C", top, "update-index", "--index-info")
	cmd.Stdin = strings.NewReader("100644 " + blobA + " 1\twith space\n100644 " + blobA + " 2\twith space\n100644 " + blobA + " 3\twith space\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if s, err := Take(top); err != nil || s.Dirty["with space"] == (File{}) || s.Head == "" {
		t.Fatalf("conflict not recorded: %+v %v", s, err)
	}
}

// blobA is the blob of sub/a in repo, so it exists in the object store.
const blobA = "78981922613b2afb6025042ff6bd878ac1994e85"

func TestTakeOutsideGit(t *testing.T) {
	t.Parallel()
	if _, err := Take(t.TempDir()); err != ErrNotGit {
		t.Fatalf("got %v", err)
	}
}

// Review of PR #10, P2-1: a dirty file rewritten with the same size and
// times is seen.
func TestSinceSeesARewriteThatKeepsSizeAndTimes(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

// Retake records the tree again at the top a snapshot found, so a turn
// that starts over does not ask Git where the repository starts.
func TestRetakeKeepsTheTopItWasGiven(t *testing.T) {
	t.Parallel()
	top := repo(t)
	before, err := Take(top)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(top, "new"), "n\n")
	again, err := Retake(top, before)
	if err != nil || again.Top != before.Top || again.Dirty["new"] == (File{}) {
		t.Fatalf("Retake: %+v, %v", again, err)
	}
	if s, err := Retake(t.TempDir(), nil); err != ErrNotGit || s != nil {
		t.Fatalf("Retake without a snapshot is not Take: %v", err)
	}
}

// What Since reports is what files hold, not how Git sees them: a commit or
// reset moves HEAD, and so what is dirty, without touching a file (#15).
func TestSinceReportsWhatFilesHoldNotWhatGitSays(t *testing.T) {
	t.Parallel()
	commit := func(top string) { run(t, top, "add", "-A"); run(t, top, "commit", "-qm", "c") }
	cases := []struct {
		name           string
		before, during func(top string)
		want           []string
	}{
		{"an edit", nil, func(top string) { put(t, filepath.Join(top, "sub", "a"), "x\n") }, []string{"sub/a"}},
		{"an edit committed in the same step", nil, func(top string) { put(t, filepath.Join(top, "sub", "a"), "x\n"); commit(top) }, []string{"sub/a"}},
		{"an observed edit committed", func(top string) { put(t, filepath.Join(top, "sub", "a"), "x\n") }, commit, nil},
		{"an observed deletion committed", func(top string) { os.Remove(filepath.Join(top, "sub", "a")) }, commit, nil},
		{"an observed rename committed", func(top string) { os.Rename(filepath.Join(top, "sub", "a"), filepath.Join(top, "sub", "c")) }, commit, nil},
		{"reset --soft", func(top string) { put(t, filepath.Join(top, "sub", "a"), "x\n"); commit(top) },
			func(top string) { run(t, top, "reset", "-q", "--soft", "HEAD~1") }, nil},
		{"reset --mixed", func(top string) { put(t, filepath.Join(top, "sub", "a"), "x\n"); commit(top) },
			func(top string) { run(t, top, "reset", "-q", "--mixed", "HEAD~1") }, nil},
		{"reset --mixed leaving an added file untracked", func(top string) { put(t, filepath.Join(top, "sub", "c"), "c\n"); commit(top) },
			func(top string) { run(t, top, "reset", "-q", "--mixed", "HEAD~1") }, nil},
		{"reset --hard", func(top string) { put(t, filepath.Join(top, "sub", "a"), "x\n"); commit(top) },
			func(top string) { run(t, top, "reset", "-q", "--hard", "HEAD~1") }, []string{"sub/a"}},
		{"rm --cached", nil, func(top string) { run(t, top, "rm", "-q", "--cached", "sub/a") }, nil},
		{"staged, then restored in the working tree", nil, func(top string) {
			put(t, filepath.Join(top, "sub", "a"), "x\n")
			run(t, top, "add", "sub/a")
			put(t, filepath.Join(top, "sub", "a"), "a\n")
		}, nil},
		{"an edit staged", nil, func(top string) { put(t, filepath.Join(top, "sub", "a"), "x\n"); run(t, top, "add", "sub/a") }, []string{"sub/a"}},
		{"a new file staged, then deleted", nil, func(top string) {
			put(t, filepath.Join(top, "sub", "n"), "n\n")
			run(t, top, "add", "sub/n")
			os.Remove(filepath.Join(top, "sub", "n"))
		}, nil},
		{"rm --cached, then changed", nil, func(top string) {
			run(t, top, "rm", "-q", "--cached", "sub/a")
			put(t, filepath.Join(top, "sub", "a"), "x\n")
		}, []string{"sub/a"}},
		{"chmod +x", nil, func(top string) { os.Chmod(filepath.Join(top, "sub", "a"), 0o755) }, []string{"sub/a"}},
		{"a new file", nil, func(top string) { put(t, filepath.Join(top, "sub", "n"), "n\n") }, []string{"sub/n"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			top := repo(t)
			if tc.before != nil {
				tc.before(top)
			}
			before, err := Take(top)
			if err != nil {
				t.Fatal(err)
			}
			tc.during(top)
			if changed, _ := since(t, top, before); !slices.Equal(changed, tc.want) {
				t.Fatalf("got %v, want %v", changed, tc.want)
			}
		})
	}
}
