package worktree

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// examined returns a snapshot of a directory holding the file f with
// content, with nothing else but what meddle does before each reading.
func examined(t *testing.T, content string, meddle func(path string, attempt int)) (*Snapshot, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &Snapshot{Top: dir}
	s.meddle = func(rel string, attempt int) { meddle(path, attempt) }
	return s, path
}

// Review of PR #27: what was read while the file changed is not taken for
// what the path holds; the path is examined again, and is not known when
// it changes each time.
func TestAFileChangedWhileReadIsExaminedAgain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		meddle func(t *testing.T, path string, attempt int)
		want   string // the content identified, "" for none
	}{
		{"left alone", func(*testing.T, string, int) {}, "one"},
		{"written once", func(t *testing.T, path string, attempt int) {
			if attempt == 0 {
				os.WriteFile(path, []byte("three"), 0o644)
			}
		}, "three"},
		{"replaced once", func(t *testing.T, path string, attempt int) {
			if attempt == 0 {
				tmp := path + ".new"
				os.WriteFile(tmp, []byte("four"), 0o644)
				if err := os.Rename(tmp, path); err != nil {
					t.Fatal(err)
				}
			}
		}, "four"},
		// Each write changes the size: one within the step of the file
		// system's times that leaves it may leave the metadata as they
		// were, which tells nothing.
		{"written each time", func(t *testing.T, path string, attempt int) {
			os.WriteFile(path, []byte(strings.Repeat("x", 10+attempt)), 0o644)
		}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, path := examined(t, "one", func(path string, attempt int) { c.meddle(t, path, attempt) })
			f, sum, err := s.identify("f", true)
			if c.want == "" {
				if !errors.Is(err, errChanging) {
					t.Fatalf("identified %v %s, %v", f, sum, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			s.meddle = nil
			if want, wsum, _ := s.identify("f", true); f != want || sum != wsum {
				t.Fatalf("identified %v %s, holds %v %s", f, sum, want, wsum)
			}
			if data, _ := os.ReadFile(path); string(data) != c.want {
				t.Fatalf("holds %q", data)
			}
		})
	}
}

// Review of PR #27: a file renamed and its name linked to it while it is
// read is identified as the link its path holds.
func TestAFileReplacedByALinkToItIsTheLink(t *testing.T) {
	t.Parallel()
	s, path := examined(t, "one", func(path string, attempt int) {
		if attempt == 0 {
			os.Rename(path, path+".moved")
			os.Symlink(filepath.Base(path)+".moved", path)
		}
	})
	f, sum, err := s.identify("f", true)
	if fi, lerr := os.Lstat(path); lerr != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Skipf("no link here: %v", lerr)
	}
	if err != nil {
		t.Fatal(err)
	}
	s.meddle = nil
	if want, wsum, _ := s.identify("f", true); f != want || sum != wsum {
		t.Fatalf("identified %v %s, the link is %v %s", f, sum, want, wsum)
	}
}

// What describe tells is of the file it examined: once another file is
// renamed over its path, the path holds another file, though Windows would
// read a FileInfo's identity from the path only when asked.
func TestADescriptionKeepsTheIdentityOfTheFileExamined(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path, other := filepath.Join(dir, "f"), filepath.Join(dir, "o")
	put(t, path, "f")
	put(t, other, "o")
	then, _, _, err := describe(path, mustStat(t, path))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, path); err != nil {
		t.Fatal(err)
	}
	now, _, _, err := describe(path, mustStat(t, path))
	if err != nil || os.SameFile(then, now) {
		t.Fatalf("the file renamed over it is the one examined: %v", err)
	}
}
