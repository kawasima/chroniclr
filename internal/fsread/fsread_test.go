package fsread

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Each way of reading reads what it reads there and refuses another
// kind, another file than the one examined, and, for Open, a link.
func TestEachReadReadsOnlyWhatItReadsThere(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file, other, sub, link := filepath.Join(dir, "f"), filepath.Join(dir, "o"), filepath.Join(dir, "d"), filepath.Join(dir, "l")
	os.WriteFile(file, []byte("f"), 0o644)
	os.WriteFile(other, []byte("o"), 0o644)
	os.Mkdir(sub, 0o755)
	linked := os.Symlink(file, link) == nil
	examined, _ := os.Lstat(file)
	otherInfo, _ := os.Lstat(other)

	if f, err := Open(file, examined); err != nil {
		t.Errorf("the file examined: %v", err)
	} else {
		f.Close()
	}
	if _, err := Open(file, otherInfo); !errors.Is(err, ErrReplaced) {
		t.Errorf("another file than the one examined: %v", err)
	}
	if _, err := Open(sub, nil); err == nil {
		t.Errorf("a directory opened as a file")
	}
	if data, err := File(file); err != nil || string(data) != "f" {
		t.Errorf("File: %q %v", data, err)
	}
	if _, err := File(sub); err == nil {
		t.Errorf("a directory read as a file")
	}
	if entries, err := Dir(dir); err != nil || len(entries) < 3 || entries[0].Name() != "d" {
		t.Errorf("Dir: %v %v", entries, err)
	}
	if _, err := Dir(file); err == nil {
		t.Errorf("a file read as a directory")
	}
	if linked {
		at, _ := os.Lstat(link)
		if _, err := Open(link, at); err == nil {
			t.Errorf("a link opened as the file examined")
		}
		if data, err := File(link); err != nil || string(data) != "f" {
			t.Errorf("File through a link: %q %v", data, err)
		}
	}
}

// A file examined and then replaced by a link to it, under another name,
// is not opened as the file examined: the path holds a link now.
func TestAFileReplacedByALinkToItIsNotTheFileExamined(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file, moved := filepath.Join(dir, "f"), filepath.Join(dir, "m")
	os.WriteFile(file, []byte("f"), 0o644)
	examined, err := os.Lstat(file)
	if err != nil {
		t.Fatal(err)
	}
	os.SameFile(examined, examined) // the identity is read now, on Windows too
	if err := os.Rename(file, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, file); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	if f, err := Open(file, examined); !errors.Is(err, ErrReplaced) {
		if err == nil {
			f.Close()
		}
		t.Fatalf("a link to the file examined: %v", err)
	}
}

// FileAtMost reads a file of up to its limit whole, and refuses a larger
// one; File reads a file of any size whole.
func TestFileAtMostReadsNoMoreThanItsLimit(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "f")
	os.WriteFile(file, []byte("0123456789"), 0o644)
	for _, c := range []struct {
		limit int64
		want  string
		err   error
	}{{-1, "0123456789", nil}, {10, "0123456789", nil}, {9, "", ErrTooLarge}, {0, "", ErrTooLarge}} {
		got, err := read(file, c.limit)
		if string(got) != c.want || !errors.Is(err, c.err) {
			t.Errorf("limit %d: read %q, %v; want %q, %v", c.limit, got, err, c.want, c.err)
		}
	}
}

// A file read reads no more than its limit and one byte more, however
// much more it holds than it said and however the buffer grows.
func TestFillReadsNoMoreThanItsLimit(t *testing.T) {
	t.Parallel()
	for _, said := range []int64{0, 10, 1000} {
		r := &endless{}
		if _, err := fill(r, said, 100, "f"); !errors.Is(err, ErrTooLarge) || r.read > 101 {
			t.Errorf("said %d: %v after reading %d bytes", said, err, r.read)
		}
	}
}

// endless gives as many bytes as each read asks.
type endless struct{ read int }

func (r *endless) Read(p []byte) (int, error) {
	r.read += len(p)
	return len(p), nil
}
