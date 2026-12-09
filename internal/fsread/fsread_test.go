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
