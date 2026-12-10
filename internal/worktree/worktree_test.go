package worktree

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/kawasima/chroniclr/internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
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

// nest puts at dir, in a tree made by repo, a repository with sub/a, sub/b
// and other committed, copied as repo makes one.
func nest(t *testing.T, dir string) {
	t.Helper()
	if err := os.CopyFS(dir, os.DirFS(template.dir)); err != nil {
		t.Fatal(err)
	}
}

// module makes a tree by repo with a submodule at mod: a repository there
// whose commit the index holds. What makes it one to Chroniclr is the
// index's entry, so Git's submodule commands, which take a process for
// each step they make, are not needed.
func module(t *testing.T) (top, mod string) {
	t.Helper()
	top = repo(t)
	mod = filepath.Join(top, "mod")
	nest(t, mod)
	run(t, top, "add", "mod")
	run(t, top, "commit", "-qm", "add mod")
	return top, mod
}

func TestMain(m *testing.M) {
	done := testenv.Git()
	code := m.Run()
	done()
	if template.dir != "" {
		os.RemoveAll(template.dir)
	}
	os.Exit(code)
}

func since(t *testing.T, dir string, before *Snapshot) ([]string, *Snapshot) {
	t.Helper()
	changed, now, err := Since(t.Context(), dir, before)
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
	before, err := Take(t.Context(), sub, nil)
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
	want := []string{"a", "b", "new"} // relative to the directory
	if !slices.Equal(changed, want) {
		t.Fatalf("got %v, want %v", changed, want)
	}
	// A file dirty before the turn that changes again is seen; one that
	// stays as it was is not.
	put(t, filepath.Join(sub, "dirty"), "changed again\n")
	if changed, _ := since(t, sub, now); !slices.Equal(changed, []string{"dirty"}) {
		t.Fatalf("got %v", changed)
	}
}

// A commit Git no longer holds, as after a reset and a garbage
// collection, is compared as none: every file differs.
// Review of PR #19: a commit that is gone is not a commit holding nothing.
// What the files clean then held is not known, so every file is reported.
func TestSinceReportsTheWholeTreeWhenItsCommitIsGone(t *testing.T) {
	t.Parallel()
	top := repo(t)
	before, err := Take(t.Context(), top, nil)
	if err != nil {
		t.Fatal(err)
	}
	before.Head = strings.Repeat("0", len(before.Head))
	if changed, _ := since(t, top, before); !slices.Equal(changed, []string{"./"}) {
		t.Fatalf("got %v", changed)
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
			s, err := Take(t.Context(), top, nil)
			if err != nil || s.Head != "" || s.Dirty["with space"] == (File{}) {
				t.Fatalf("initial: %+v %v", s, err)
			}
			// Only the file made after the snapshot changed: the other was
			// observed as it is committed.
			put(t, filepath.Join(top, "made later"), "y\n")
			run(t, top, "add", ".")
			run(t, top, "commit", "-qm", "first")
			changed, s, err := Since(t.Context(), top, s)
			if err != nil || len(changed) != 1 || changed[0] != "made later" {
				t.Fatalf("after the first commit: %v %v", changed, err)
			}
			// The throwaway index is made in the repository's object format.
			run(t, top, "rm", "-q", "--cached", "made later")
			put(t, filepath.Join(top, "made later"), "z\n")
			if changed, _, err := Since(t.Context(), top, s); err != nil || len(changed) != 1 || changed[0] != "made later" {
				t.Fatalf("compared with the commit: %v %v", changed, err)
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
	if s, err := Take(t.Context(), top, nil); err != nil || s.Dirty["with space"] == (File{}) || s.Head == "" {
		t.Fatalf("conflict not recorded: %+v %v", s, err)
	}
}

// blobA is the blob of sub/a in repo, so it exists in the object store.
const blobA = "78981922613b2afb6025042ff6bd878ac1994e85"

func TestTakeOutsideGit(t *testing.T) {
	t.Parallel()
	if _, err := Take(t.Context(), t.TempDir(), nil); err != ErrNotGit {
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
	before, _ := Take(t.Context(), top, nil)
	put(t, path, "two\n")
	os.Chtimes(path, fi.ModTime(), fi.ModTime())
	if changed, _ := since(t, top, before); !slices.Equal(changed, []string{"sub/a"}) {
		t.Fatalf("got %v", changed)
	}
}

// changedAt returns when rel in s last changed, as the file system says,
// and skips where it keeps no change time.
func changedAt(t *testing.T, s *Snapshot, rel string) time.Time {
	t.Helper()
	path := filepath.Join(s.Top, filepath.FromSlash(rel))
	_, m, changed, err := describe(path, mustStat(t, path))
	if err != nil || m == "" {
		t.Skipf("no change time on this file system: %v", err)
	}
	return changed
}

// identified identifies rel in s as a snapshot would that began when it
// last changed, its change time not settled, or once it had settled,
// whenever the test runs.
func identified(t *testing.T, s *Snapshot, rel string, settledThen bool) File {
	t.Helper()
	s.start = changedAt(t, s, rel)
	if settledThen {
		s.start = s.start.Add(settled + time.Second)
	}
	f, err := s.file(rel)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// A file system keeps times in steps, so a file written again within the
// step of its last write may keep its metadata: a file whose change time
// had not settled when a snapshot began is compared by what it holds,
// whether it has settled at the next snapshot or not; one gone by then is
// gone, and one that cannot be read then is not known.
func TestAFileWrittenWithinTheStepOfItsTimeIsComparedByWhatItHolds(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		then       func(File) File
		settledNow bool
		gone       bool
		unreadable bool
		changed    bool
		unknown    bool
	}{
		{"same, not settled now", nil, false, false, false, false, false},
		{"same, settled now", nil, true, false, false, false, false},
		{"other, not settled now", other, false, false, false, true, false},
		{"other, settled now", other, true, false, false, true, false},
		{"settled then", func(f File) File { return File{Meta: f.Meta} }, false, false, false, false, false},
		{"gone since", nil, true, true, false, true, false},
		// Hashed then, as a file read before its permissions changed;
		// unchanged since, it cannot be read now, so what it holds is not
		// known, which is a change as far as is known.
		{"cannot be read now", other, true, false, true, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			top := repo(t)
			path := filepath.Join(top, "n")
			put(t, path, "n1\n")
			then, err := Take(t.Context(), top, nil)
			if err != nil {
				t.Fatal(err)
			}
			f := identified(t, then, "n", false)
			if c.then != nil {
				f = c.then(f)
			}
			then.Dirty = map[string]File{"n": f}
			if c.unreadable {
				if runtime.GOOS == "windows" || os.Geteuid() == 0 {
					t.Skip("permissions do not keep a file from being read here")
				}
				os.Chmod(path, 0)
				t.Cleanup(func() { os.Chmod(path, 0o644) })
			}
			now, err := take(t.Context(), top, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			now.Dirty["n"] = identified(t, now, "n", c.settledNow)
			if c.gone {
				os.Remove(path)
			}
			changed, err := compared(now, then)
			if err != nil || (now.Unknown["n"] != "") != c.unknown || len(now.Unknown) > 1 {
				t.Fatalf("unknown %v: %v", now.Unknown, err)
			}
			if changed["n"] != c.changed {
				t.Fatalf("changed %v", changed)
			}
		})
	}
}

// other is f with the hash of other content.
func other(f File) File { return File{Meta: f.Meta, Sum: strings.Repeat("0", 64)} }

// A file whose change time settled before the snapshot began is not read:
// a large untracked file costs nothing to record.
func TestAFileWhoseTimeSettledIsNotRead(t *testing.T) {
	t.Parallel()
	top := repo(t)
	put(t, filepath.Join(top, "n"), "n\n")
	s, err := Take(t.Context(), top, nil)
	if err != nil {
		t.Fatal(err)
	}
	changed := changedAt(t, s, "n")
	for _, c := range []struct {
		start time.Time
		read  bool
	}{
		{changed, true},
		{changed.Add(time.Second), true},
		{changed.Add(settled - time.Nanosecond), true},
		{changed.Add(settled), true},
		{changed.Add(settled + time.Nanosecond), false},
		{changed.Add(time.Hour), false},
	} {
		s.start = c.start
		f, err := s.file("n")
		if err != nil || (f.Sum != "") != c.read {
			t.Fatalf("began %v after the change: %+v %v", c.start.Sub(changed), f, err)
		}
	}
}

// A file's metadata tell what it holds only once its change time has
// settled and no hash of it is asked for: a file that cannot be read is
// known then, by its metadata, and not known otherwise.
func TestAFileThatCannotBeReadIsKnownOnlyByMetadataThatTellWhatItHolds(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a file from being read here")
	}
	top := repo(t)
	path := filepath.Join(top, "unreadable")
	put(t, path, "x")
	os.Chmod(path, 0)
	defer os.Chmod(path, 0o644)
	s := &Snapshot{Top: top}
	changed := changedAt(t, s, "unreadable")
	for _, c := range []struct{ settled, hashed, known bool }{
		{false, false, false},
		{true, false, true},
		{true, true, false},
	} {
		s.start = changed
		if c.settled {
			s.start = changed.Add(settled + time.Second)
		}
		f, _, err := s.identify("unreadable", c.hashed)
		if (err == nil) != c.known || c.known && (f.Meta == "" || f.Sum != "") {
			t.Fatalf("%+v: %+v %v", c, f, err)
		}
	}
}

// A file written just before an observation that could not read it is not
// known there, and is reported as changed once it can be read.
func TestAFileNotKnownForWantOfReadingIsChangedOnceRead(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a file from being read here")
	}
	top := repo(t)
	path := filepath.Join(top, "unreadable")
	put(t, path, "x")
	os.Chmod(path, 0)
	// The observation begins when the file was last changed, whenever the
	// test gets there: its time has not settled.
	ctx := context.WithValue(t.Context(), beganKey{}, changedAt(t, &Snapshot{Top: top}, "unreadable"))
	then, err := Take(ctx, top, nil)
	var inc *Incomplete
	if !errors.As(err, &inc) || inc.Unknown["unreadable"] == "" {
		t.Fatalf("a file not read was known: %v", err)
	}
	os.Chmod(path, 0o644)
	now, err := take(t.Context(), top, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := compared(now, then); err != nil || !changed["unreadable"] {
		t.Fatalf("%v %v", changed, err)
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
	if _, err := Take(t.Context(), t.TempDir(), nil); err != ErrNotGit {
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

// What Since reports is what files hold, not how Git sees them: a commit,
// a reset or an index operation moves HEAD or the index, and so what is
// dirty, without touching a file (#15). Every case also checks that
// observing leaves the Git directory and the index as they were.
func TestSinceReportsWhatFilesHoldNotWhatGitSays(t *testing.T) {
	t.Parallel()
	type step = func(t *testing.T, top string)
	at := func(top string, rel ...string) string { return filepath.Join(append([]string{top}, rel...)...) }
	edit := func(rel, text string) step {
		return func(t *testing.T, top string) {
			p := at(top, filepath.FromSlash(rel))
			os.MkdirAll(filepath.Dir(p), 0o755)
			if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
				if strings.Contains(rel, ":") {
					t.Skipf("the file system refuses %q: %v", rel, err)
				}
				t.Fatal(err)
			}
		}
	}
	git := func(args ...string) step { return func(t *testing.T, top string) { run(t, top, args...) } }
	commit := func(t *testing.T, top string) { run(t, top, "add", "-A"); run(t, top, "commit", "-qm", "c") }
	steps := func(ss ...step) step {
		return func(t *testing.T, top string) {
			for _, s := range ss {
				s(t, top)
			}
		}
	}
	must := func(err error) step {
		return func(t *testing.T, _ string) {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	remove := func(rel string) step { return func(t *testing.T, top string) { must(os.Remove(at(top, rel)))(t, top) } }
	symlink := func(target, rel string) step {
		return func(t *testing.T, top string) {
			if !gitBool(top, "core.symlinks", true) {
				t.Skip("Git keeps symbolic links as files here")
			}
			os.Remove(at(top, rel))
			if err := os.Symlink(target, at(top, rel)); err != nil {
				t.Skipf("no symbolic links here: %v", err)
			}
		}
	}
	// Each setting of how Git spares itself the work of looking is set
	// first, so that the case's own Git commands, standing for the
	// person's, keep the index and the caches by it; observing them takes
	// none of it (gitcmd). The stat data Git records for sub/a is set
	// by old, a time long past, so that Git takes none of what it records
	// as written in the moment it was recorded, which it would compare.
	old := func(t *testing.T, top string) {
		then := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
		must(os.Chtimes(at(top, "sub", "a"), then, then))(t, top)
		run(t, top, "update-index", "--refresh")
	}
	unix := func(why string) step {
		return func(t *testing.T, _ string) {
			if runtime.GOOS == "windows" {
				t.Skip(why)
			}
		}
	}
	// rewrite writes sub/a, of the same size, and puts its time back, in
	// place or as a new file renamed over it.
	rewrite := func(inPlace bool) step {
		return func(t *testing.T, top string) {
			p := at(top, "sub", "a")
			if !inPlace {
				p += ".new"
			}
			then := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
			must(os.WriteFile(p, []byte("x\n"), 0o644))(t, top)
			must(os.Chtimes(p, then, then))(t, top)
			if !inPlace {
				must(os.Rename(p, at(top, "sub", "a")))(t, top)
			}
		}
	}
	// aSecondLater waits until the clock is past the second Git recorded
	// the file's change time in, which it compares to the second.
	aSecondLater := func(*testing.T, string) {
		time.Sleep(time.Until(time.Now().Truncate(time.Second).Add(time.Second)))
	}
	// apart skips a case where the file system takes a and b for one name.
	apart := func(a, b string) step {
		return func(t *testing.T, top string) {
			x, err1 := os.Stat(at(top, a))
			y, err2 := os.Stat(at(top, b))
			if err1 == nil && err2 == nil && os.SameFile(x, y) {
				t.Skipf("the file system takes %s for %s", b, a)
			}
		}
	}
	// monitor is a file system monitor that says nothing changed, and
	// that it ran, in the Git directory.
	monitor := func(t *testing.T, top string) {
		hook := filepath.Join(t.TempDir(), "monitor")
		put(t, hook, "#!/bin/sh\necho monitor >> .git/hooks-ran\nprintf 'token\\0'\n")
		must(os.Chmod(hook, 0o755))(t, top)
		run(t, top, "config", "core.fsmonitor", filepath.ToSlash(hook))
	}
	cases := []struct {
		name           string
		config         []string // git config key value, set first
		before, during step
		want           []string
	}{
		{name: "an edit", during: edit("sub/a", "x\n"), want: []string{"sub/a"}},
		{name: "an edit committed in the same step", during: steps(edit("sub/a", "x\n"), commit), want: []string{"sub/a"}},
		{name: "an observed edit committed", before: edit("sub/a", "x\n"), during: commit},
		{name: "an observed edit changed again as it is committed", before: edit("sub/a", "x\n"), during: steps(edit("sub/a", "y\n"), commit), want: []string{"sub/a"}},
		{name: "an observed deletion committed", before: remove("sub/a"), during: commit},
		{name: "an observed rename committed", before: func(t *testing.T, top string) { must(os.Rename(at(top, "sub", "a"), at(top, "sub", "c")))(t, top) }, during: commit},
		{name: "reset --soft", before: steps(edit("sub/a", "x\n"), commit), during: git("reset", "-q", "--soft", "HEAD~1")},
		{name: "reset --mixed", before: steps(edit("sub/a", "x\n"), commit), during: git("reset", "-q", "--mixed", "HEAD~1")},
		{name: "reset --mixed leaving an added file untracked", before: steps(edit("sub/c", "c\n"), commit), during: git("reset", "-q", "--mixed", "HEAD~1")},
		{name: "reset --hard", before: steps(edit("sub/a", "x\n"), commit), during: git("reset", "-q", "--hard", "HEAD~1"), want: []string{"sub/a"}},
		{name: "rm --cached", during: git("rm", "-q", "--cached", "sub/a")},
		{name: "rm --cached, then changed", during: steps(git("rm", "-q", "--cached", "sub/a"), edit("sub/a", "x\n")), want: []string{"sub/a"}},
		{name: "staged, then restored in the working tree", during: steps(edit("sub/a", "x\n"), git("add", "sub/a"), edit("sub/a", "a\n"))},
		{name: "an edit staged", during: steps(edit("sub/a", "x\n"), git("add", "sub/a")), want: []string{"sub/a"}},
		{name: "a new file staged, then deleted", during: steps(edit("sub/n", "n\n"), git("add", "sub/n"), remove("sub/n"))},
		{name: "a new file", during: edit("sub/n", "n\n"), want: []string{"sub/n"}},
		{name: "chmod +x", during: func(t *testing.T, top string) { must(os.Chmod(at(top, "sub", "a"), 0o755))(t, top) }, want: modeChange(t, "sub/a")},
		// Git compares by the repository's filters: line endings a clean
		// filter removes are no difference.
		{name: "line endings a filter removes", config: []string{"filter.lf.clean", "tr -d '\\r'"},
			before: steps(edit(".gitattributes", "sub/a filter=lf\n"), commit),
			during: steps(git("rm", "-q", "--cached", "sub/a"), edit("sub/a", "a\r\n"))},
		{name: "a symbolic link changed", before: steps(symlink("a", "sub/l"), commit), during: symlink("b", "sub/l"), want: []string{"sub/l"}},
		// Review of PR #18: links compared with the earlier HEAD.
		{name: "rm --cached of a symbolic link", before: steps(symlink("a", "sub/l"), commit), during: git("rm", "-q", "--cached", "sub/l")},
		{name: "rm --cached of a symbolic link, then retargeted", before: steps(symlink("a", "sub/l"), commit),
			during: steps(git("rm", "-q", "--cached", "sub/l"), symlink("b", "sub/l")), want: []string{"sub/l"}},
		// Review of PR #18: paths are files, not patterns; one that Git
		// would read as a pattern must not hide another file's change.
		{name: "files named like pathspecs", before: steps(edit(":(glob)g", "g\n"), edit(":x", "x\n"), commit),
			during: steps(git("--literal-pathspecs", "rm", "-q", "--cached", "--", "sub/a", ":(glob)g", ":x"), remove("sub/a")), want: []string{"sub/a"}},
		// Review of PR #26: settings of how Git spares itself the work of
		// looking, each kept by the person's Git and taken by none of the
		// observation's.
		{name: "an edit a file system monitor says nothing of", before: steps(old, monitor, git("status")), during: edit("sub/a", "x\n"), want: []string{"sub/a"}},
		{name: "rm --cached, then changed, where Git marks what it adds unchanged", config: []string{"core.ignoreStat", "true"},
			during: steps(git("rm", "-q", "--cached", "sub/a"), edit("sub/a", "x\n")), want: []string{"sub/a"}},
		{name: "rewritten in place with its time put back, where Git trusts no change time", config: []string{"core.trustctime", "false"},
			before: steps(unix("Git for Windows takes another time for the change time"), old, aSecondLater), during: rewrite(true), want: []string{"sub/a"}},
		{name: "replaced with its time put back, where Git compares the least stat data", config: []string{"core.checkStat", "minimal"},
			before: steps(unix("Git for Windows records no inode"), old), during: rewrite(false), want: []string{"sub/a"}},
		{name: "rm --cached, then changed, where Git splits the index", config: []string{"core.splitIndex", "true"},
			during: steps(git("rm", "-q", "--cached", "sub/a"), edit("sub/a", "x\n")), want: []string{"sub/a"}},
		// Review of PR #26: settings by which Git takes two names for one
		// file. Which names are one is the file system's to say.
		{name: "a new file named as one the index holds but in another case, where Git takes the two for one", config: []string{"core.ignoreCase", "true"},
			during: steps(apart("sub/a", "sub/A"), edit("sub/A", "n\n")), want: []string{"sub/A"}},
		{name: "a new file named in decomposed form, where Git composes the names it reads", config: []string{"core.precomposeUnicode", "true"},
			during: edit("sub/e\u0301", "n\n"), want: []string{"sub/e\u0301"}},
	}
	// Review of PR #19: Git takes a file the index marks as assumed
	// unchanged or to be skipped to hold what the index does, so the status
	// says nothing true of it. Marked before, marked as it changes or not
	// marked, a change is what the file holds, its absence included.
	for _, mark := range []string{"", "--assume-unchanged", "--skip-worktree"} {
		marked, label := step(func(*testing.T, string) {}), "not marked"
		if mark != "" {
			marked, label = git("update-index", mark, "sub/a"), "marked "+mark
		}
		nothing := step(func(*testing.T, string) {})
		for _, c := range []struct {
			name           string
			before, during step
			want           []string
		}{
			{"changed", marked, edit("sub/a", "x\n"), []string{"sub/a"}},
			{"removed", marked, remove("sub/a"), []string{"sub/a"}},
			{"left as it was", marked, nothing, nil},
			{"marked as it is changed", nil, steps(marked, edit("sub/a", "x\n")), []string{"sub/a"}},
			{"marked as it is removed", nil, steps(marked, remove("sub/a")), []string{"sub/a"}},
			{"a change staged, then marked and put back", nil, steps(edit("sub/a", "x\n"), git("add", "sub/a"), marked, edit("sub/a", "a\n")), nil},
			{"not there, then put back as HEAD has it", steps(marked, remove("sub/a")), edit("sub/a", "a\n"), []string{"sub/a"}},
			{"not there, and left so", steps(marked, remove("sub/a")), nothing, nil},
			{"its directory replaced by a file", marked, func(t *testing.T, top string) {
				os.RemoveAll(at(top, "sub"))
				put(t, at(top, "sub"), "a file\n")
			}, []string{"sub", "sub/a", "sub/b"}},
			// Review of PR #19: Git follows no link in the tree, so the
			// files under a directory moved out and linked back are gone,
			// though the operating system reaches them unchanged.
			{"changed, then its directory moved out and linked back", steps(edit("sub/a", "x\n"), marked), func(t *testing.T, top string) {
				if runtime.GOOS == "windows" {
					t.Skip("links need a privilege on Windows")
				}
				out := filepath.Join(t.TempDir(), "sub")
				if err := os.Rename(at(top, "sub"), out); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(out, at(top, "sub")); err != nil {
					t.Fatal(err)
				}
			}, []string{"sub", "sub/a", "sub/b"}},
			{"the mark taken off", marked, git("update-index", strings.Replace(mark, "--", "--no-", 1), "sub/a"), nil},
		} {
			if mark == "" && c.name == "the mark taken off" {
				continue
			}
			cases = append(cases, struct {
				name           string
				config         []string
				before, during step
				want           []string
			}{name: label + ", " + c.name, before: c.before, during: c.during, want: c.want})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			top := repo(t)
			if tc.config != nil {
				run(t, top, "config", tc.config[0], tc.config[1])
			}
			if tc.before != nil {
				tc.before(t, top)
			}
			// Observing changes nothing in the Git directory: a hook or a
			// monitor run by the observation would add to it (testenv).
			unchanged := func(observe func()) {
				t.Helper()
				gitDir := gitState(t, top)
				observe()
				if after := gitState(t, top); after != gitDir {
					t.Fatalf("observing changed the Git directory: %s", lineDiff(gitDir, after))
				}
			}
			var before *Snapshot
			unchanged(func() {
				var err error
				if before, err = Take(t.Context(), top, nil); err != nil {
					t.Fatal(err)
				}
			})
			tc.during(t, top)
			unchanged(func() {
				if changed, _ := since(t, top, before); !slices.Equal(changed, tc.want) {
					t.Fatalf("got %v, want %v", changed, tc.want)
				}
			})
		})
	}
}

// modeChange is what Since reports when the mode of rel changes: nothing
// where Git does not track the executable bit (core.fileMode false, as on
// Windows).
func modeChange(t *testing.T, rel string) []string {
	if !gitBool(repo(t), "core.fileMode", true) {
		return nil
	}
	return []string{rel}
}

// gitBool is the boolean setting key of the repository at top, or def
// where it is not set.
func gitBool(top, key string, def bool) bool {
	out, err := exec.Command("git", "-C", top, "config", "--type=bool", key).Output()
	if err != nil {
		return def
	}
	return strings.TrimSpace(string(out)) == "true"
}

// gitState lists the files of the Git directory with what they hold and
// their modification times. The times of a shared index and of objects are
// left out: Git freshens a shared index whenever it reads a split index,
// status included, and an object whenever it stores one again, so that
// they do not expire. An object written or changed still shows, by its
// name or what it holds.
func gitState(t *testing.T, top string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(filepath.Join(top, ".git"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s %x", path, sha256.Sum256(data))
		if !strings.HasPrefix(d.Name(), "sharedindex.") && !strings.Contains(filepath.ToSlash(path), "/.git/objects/") {
			fmt.Fprintf(&b, " %s", fi.ModTime())
		}
		b.WriteString("\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// lineDiff names the lines only one of a and b has.
func lineDiff(a, b string) string {
	as, bs := strings.Split(a, "\n"), strings.Split(b, "\n")
	var out []string
	for _, l := range as {
		if !slices.Contains(bs, l) {
			out = append(out, "- "+l)
		}
	}
	for _, l := range bs {
		if !slices.Contains(as, l) {
			out = append(out, "+ "+l)
		}
	}
	return strings.Join(out, "\n")
}

// Only files under the directory observed are reported, whichever way they
// are compared.
func TestSinceComparesOnlyUnderTheDirectory(t *testing.T) {
	t.Parallel()
	top := repo(t)
	sub := filepath.Join(top, "sub")
	before, err := Take(t.Context(), sub, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"sub/a", "other"} {
		run(t, top, "rm", "-q", "--cached", rel)
		put(t, filepath.Join(top, filepath.FromSlash(rel)), "x\n")
	}
	if changed, _ := since(t, sub, before); !slices.Equal(changed, []string{"a"}) {
		t.Fatalf("got %v", changed)
	}
}

// A file is compared with the one the commit holds under its name, however
// Git spells the name: a commit holding a name in NFD, as one made
// elsewhere does, is found on macOS too, where Git turns arguments to NFC.
func TestDifferFromFindsWhatTheCommitHolds(t *testing.T) {
	t.Parallel()
	top, _ := filepath.EvalSymlinks(t.TempDir())
	nfd := "cafe\u0301"
	put(t, filepath.Join(top, nfd, "a"), "a\n")
	put(t, filepath.Join(top, nfd, "b"), "b\n")
	run(t, top, "init", "-q", "--template=")
	run(t, top, "-c", "core.precomposeunicode=false", "add", ".")
	run(t, top, "commit", "-qm", "init")
	s, err := Take(t.Context(), top, nil)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(top, nfd, "b"), "changed\n")
	s.ctx = t.Context()
	differ, err := s.differFrom(s.Head, []string{nfd + "/a", nfd + "/b"})
	if err != nil || !slices.Equal(differ, []string{nfd + "/b"}) {
		t.Fatalf("got %q %v, want only b", differ, err)
	}
}

// A commit Git says is gone is no commit; Git failing to say is an error,
// not the commit being gone.
func TestHeldTellsAGoneCommitFromAFailure(t *testing.T) {
	t.Parallel()
	top := repo(t)
	s, err := Take(t.Context(), top, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.held(s.Head); !errors.Is(err, errObserved) {
		t.Fatalf("a snapshot taken ran Git: %v", err)
	}
	s.ctx = t.Context()
	if got, ok, err := s.held(s.Head); got != s.Head || !ok || err != nil {
		t.Fatalf("held: %q %v %v", got, ok, err)
	}
	if got, ok, err := s.held(""); got != "" || !ok || err != nil {
		t.Fatalf("no commit: %q %v %v", got, ok, err)
	}
	if _, ok, err := s.held(strings.Repeat("0", len(s.Head))); ok || err != nil {
		t.Fatalf("gone: %v %v", ok, err)
	}
	broken := &Snapshot{Top: t.TempDir(), ctx: t.Context()}
	if _, _, err := broken.held(s.Head); err == nil {
		t.Fatal("a repository Git cannot read was taken to hold no commit")
	}
	// Review of PR #26: a commit the repository lacks is gone even where a
	// remote it may fetch from has it; asking does not fetch it.
	first := s.Head
	put(t, filepath.Join(top, "other"), "o2\n")
	run(t, top, "commit", "-qam", "2")
	run(t, top, "config", "uploadpack.allowFilter", "true")
	url := filepath.ToSlash(top)
	if !strings.HasPrefix(url, "/") {
		url = "/" + url
	}
	clone := filepath.Join(t.TempDir(), "clone")
	run(t, top, "clone", "-q", "--depth=1", "--filter=blob:none", "file://"+url, clone)
	gitDir := gitState(t, clone)
	if _, ok, err := (&Snapshot{Top: clone, ctx: t.Context()}).held(first); ok || err != nil {
		t.Fatalf("a commit only the remote holds: %v %v", ok, err)
	}
	if after := gitState(t, clone); after != gitDir {
		t.Fatalf("asking changed the Git directory: %s", lineDiff(gitDir, after))
	}
}

// Git variables of the environment Chroniclr runs in, as a Git hook or a
// shell passes them on, change nothing: not the repository or index read,
// not settings, not how paths are read, and not what Git prints when a
// commit is gone. It sets the environment, so it runs alone.
func TestSinceIgnoresTheGitEnvironmentItRunsIn(t *testing.T) {
	top, other := repo(t), repo(t)
	before, err := Take(t.Context(), top, nil)
	if err != nil {
		t.Fatal(err)
	}
	// sub/a is settled by comparing with HEAD, sub/b by the status.
	run(t, top, "rm", "-q", "--cached", "sub/a")
	put(t, filepath.Join(top, "sub", "a"), "x\n")
	put(t, filepath.Join(top, "sub", "b"), "x\n")
	for k, v := range map[string]string{
		"GIT_DIR":               filepath.Join(other, ".git"),
		"GIT_WORK_TREE":         other,
		"GIT_INDEX_FILE":        filepath.Join(other, ".git", "index"),
		"GIT_CONFIG_PARAMETERS": "'core.ignorestat'='true'",
		"GIT_GLOB_PATHSPECS":    "1",
		"GIT_ICASE_PATHSPECS":   "1",
		"GIT_NOGLOB_PATHSPECS":  "1",
		"GIT_TRACE":             "1",
	} {
		t.Setenv(k, v)
	}
	if changed, _ := since(t, top, before); !slices.Equal(changed, []string{"sub/a", "sub/b"}) {
		t.Fatalf("got %v", changed)
	}
	before.ctx = t.Context()
	if _, ok, err := before.held(strings.Repeat("0", len(before.Head))); ok || err != nil {
		t.Fatalf("gone: %v %v", ok, err)
	}
}

// A repository nested in the working tree, a submodule or one Git does not
// track, holds files of the tree too: what changes in it is a change, named
// from the top of the outer tree.
func TestChangesInNestedRepositoriesAreSeen(t *testing.T) {
	t.Parallel()
	top, mod := module(t)
	nest(t, filepath.Join(top, "inner"))
	before, err := Take(t.Context(), top, nil)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(mod, "sub", "a"), "changed\n")
	put(t, filepath.Join(top, "inner", "other"), "changed\n")
	nest(t, filepath.Join(top, "late"))
	changed, now := since(t, top, before)
	if want := []string{"inner/other", "late/other", "late/sub/a", "late/sub/b", "mod/sub/a"}; !slices.Equal(changed, want) {
		t.Fatalf("got %v, want %v", changed, want)
	}
	// A commit in the submodule changes nothing that it holds.
	run(t, mod, "commit", "-qam", "edit")
	if changed, _ := since(t, top, now); len(changed) != 0 {
		t.Fatalf("a commit in the submodule, got %v", changed)
	}
	// A nested repository removed takes its files with it, which can no
	// longer be listed: its directory is named.
	os.RemoveAll(filepath.Join(top, "late"))
	if changed, _ := since(t, top, now); !slices.Equal(changed, []string{"late/"}) {
		t.Fatalf("a removed repository, got %v", changed)
	}
}

// Settings of how Git shows its output, such as paths relative to the
// directory it runs in or a trace on stderr, change nothing.
func TestSettingsOfGitOutputChangeNothing(t *testing.T) {
	t.Parallel()
	top := repo(t)
	for _, kv := range [][2]string{{"diff.relative", "true"}, {"status.relativePaths", "true"},
		{"trace2.normalTarget", "2"}, {"trace2.perfTarget", "2"}, {"trace2.eventTarget", "2"}} {
		run(t, top, "config", kv[0], kv[1])
	}
	sub := filepath.Join(top, "sub")
	before, err := Take(t.Context(), sub, nil)
	if err != nil {
		t.Fatal(err)
	}
	// HEAD moves, so the commits in between are compared.
	put(t, filepath.Join(sub, "a"), "committed\n")
	run(t, top, "commit", "-qam", "edit")
	put(t, filepath.Join(sub, "b"), "dirty\n")
	if changed, _ := since(t, sub, before); !slices.Equal(changed, []string{"a", "b"}) {
		t.Fatalf("got %v", changed)
	}
}

// What Git could not read is not known: a directory it may not open fails
// the observation, and so does a repository it refuses, which is not the
// same as no repository.
func TestWhatGitCannotReadIsAnError(t *testing.T) {
	t.Parallel()
	top := repo(t)
	run(t, top, "config", "core.repositoryformatversion", "1")
	run(t, top, "config", "extensions.chroniclrTest", "x")
	if _, err := Take(t.Context(), top, nil); err == nil || errors.Is(err, ErrNotGit) {
		t.Errorf("a repository Git refuses: %v", err)
	}
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return // permissions do not stop this user
	}
	top = repo(t)
	put(t, filepath.Join(top, "locked", "f"), "x")
	os.Chmod(filepath.Join(top, "locked"), 0)
	defer os.Chmod(filepath.Join(top, "locked"), 0o755)
	if _, err := Take(t.Context(), top, nil); err == nil {
		t.Error("a directory Git could not open was observed")
	}
}

// A submodule is a repository of its own whether or not the outer tree
// shows it: its files change when it is committed in and recorded, checked
// out at another commit, taken away or checked out again, all while both
// repositories are clean.
func TestSubmodulesAreSeenWhenClean(t *testing.T) {
	t.Parallel()
	top, mod := module(t)
	before, err := Take(t.Context(), top, nil)
	if err != nil {
		t.Fatal(err)
	}
	step := func(what string, want ...string) {
		t.Helper()
		changed, now, err := Since(t.Context(), top, before)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if !slices.Equal(changed, want) {
			t.Fatalf("%s: got %v, want %v", what, changed, want)
		}
		before = now
	}
	// checkout puts the submodule back as the index has it, as git
	// submodule update --init would.
	checked := t.TempDir()
	os.CopyFS(checked, os.DirFS(mod))
	checkout := func() {
		t.Helper()
		os.RemoveAll(mod)
		if err := os.CopyFS(mod, os.DirFS(checked)); err != nil {
			t.Fatal(err)
		}
	}
	all := []string{"mod/other", "mod/sub/a", "mod/sub/b"}
	put(t, filepath.Join(mod, "sub", "a"), "changed\n")
	run(t, mod, "commit", "-qam", "edit")
	run(t, top, "commit", "-qam", "record mod")
	step("committed in both", "mod/sub/a")
	run(t, top, "reset", "-q", "--hard", "HEAD~1")
	run(t, mod, "checkout", "-q", "HEAD~1")
	step("checked out at the earlier commit", "mod/sub/a")
	// Review of PR #19: Git does not look into a submodule's directory
	// that is not a repository.
	os.RemoveAll(mod)
	os.Mkdir(mod, 0o755)
	step("taken away, as deinit does", "mod/")
	put(t, filepath.Join(mod, "new"), "new\n")
	step("a file put in its directory", "mod/new")
	os.Remove(filepath.Join(mod, "new"))
	checkout()
	step("checked out again", append([]string{"mod/new"}, all...)...)
	os.RemoveAll(filepath.Join(mod, ".git"))
	step("its .git taken away, its files kept", append([]string{"mod/"}, all...)...)
	// A path holds a file at one moment and a repository at another: each
	// is seen, whatever Git records for the path and when. Review of PR
	// #19: a submodule marked and replaced by a file is both changes.
	checkout()
	step("checked out once more", all...)
	run(t, top, "update-index", "--assume-unchanged", "mod")
	os.RemoveAll(mod)
	put(t, mod, "a file\n")
	step("marked, then replaced by a file", "mod", "mod/")
	os.Remove(mod)
	run(t, top, "update-index", "--no-assume-unchanged", "mod")
	checkout()
	step("checked out after that", append([]string{"mod"}, all...)...)
	os.RemoveAll(mod)
	put(t, mod, "a file\n")
	step("replaced by a file", "mod", "mod/")
	run(t, top, "rm", "-q", "--cached", "mod")
	run(t, top, "add", "mod")
	step("the file staged")
	run(t, top, "commit", "-qm", "mod is a file")
	step("the file committed")
	os.Remove(mod)
	checkout()
	step("replaced by a repository", append([]string{"mod"}, all...)...)
	run(t, top, "rm", "-q", "--cached", "mod")
	run(t, top, "add", "mod")
	run(t, top, "commit", "-qm", "mod is a repository")
	step("the repository committed")
	run(t, top, "reset", "-q", "HEAD~1")
	step("the commit undone, the repository kept")
}

// Review of PR #19: a nested repository replaced by another holds no
// commit the earlier one was at, so what its files held is not known; its
// directory stands for them, the files only the earlier one held too.
func TestSinceReportsANestedRepositoryWhoseCommitIsGone(t *testing.T) {
	t.Parallel()
	top := repo(t)
	mod := filepath.Join(top, "mod")
	put(t, filepath.Join(mod, "old"), "old\n")
	run(t, mod, "init", "-q", "--template=")
	run(t, mod, "add", ".")
	run(t, mod, "commit", "-qm", "old")
	before, err := Take(t.Context(), top, nil)
	if err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(mod)
	put(t, filepath.Join(mod, "new"), "new\n")
	run(t, mod, "init", "-q", "--template=")
	run(t, mod, "add", ".")
	run(t, mod, "commit", "-qm", "new")
	if changed, _ := since(t, top, before); !slices.Contains(changed, "mod/") {
		t.Fatalf("got %v", changed)
	}
}

// Where the status found no file, Git names nothing of what is there
// instead: a repository put in the place of a tracked file holds files of
// the tree all the same.
func TestSinceLooksWhereTheStatusFoundNoFile(t *testing.T) {
	t.Parallel()
	top := repo(t)
	put(t, filepath.Join(top, "r"), "a file\n")
	run(t, top, "add", "r")
	run(t, top, "commit", "-qm", "r")
	before, err := Take(t.Context(), top, nil)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(top, "r"))
	put(t, filepath.Join(top, "r", "f"), "f\n")
	run(t, filepath.Join(top, "r"), "init", "-q", "--template=")
	if changed, _ := since(t, top, before); !slices.Equal(changed, []string{"r", "r/f"}) {
		t.Fatalf("got %v", changed)
	}
}

// Review of PR #19: which files of a directory put in place of a tracked
// file are files of the tree is Git's to say, by what it ignores.
func TestSinceTakesNothingGitIgnoresInADirectoryPutInPlaceOfAFile(t *testing.T) {
	t.Parallel()
	top := repo(t)
	put(t, filepath.Join(top, ".git", "info", "exclude"), "other/\n")
	before, err := Take(t.Context(), top, nil)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(top, "other"))
	put(t, filepath.Join(top, "other", "cache"), "c\n")
	if changed, _ := since(t, top, before); !slices.Equal(changed, []string{"other"}) {
		t.Fatalf("got %v", changed)
	}
}

// compared is what comparing now, taken and not yet over, with before
// finds, as Since compares them.
func compared(now, before *Snapshot) (map[string]bool, error) {
	c, err := now.gather(before)
	if err != nil {
		return nil, err
	}
	return compare(c), nil
}
