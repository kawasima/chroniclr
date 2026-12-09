//go:build unix

package fsread

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Review of PR #27: a FIFO put where a file or a directory was examined
// is refused at once, by every way of reading, where opening it to read
// would wait for a writer.
func TestAFIFOIsRefusedWithoutWaiting(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "p")
	os.WriteFile(path, []byte("f"), 0o644)
	examined, _ := os.Lstat(path)
	os.Remove(path)
	if err := unix.Mkfifo(path, 0o644); err != nil {
		t.Skipf("no FIFO here: %v", err)
	}
	for name, read := range map[string]func() error{
		"Open": func() error { f, err := Open(path, examined); f.Close(); return err },
		"File": func() error { _, err := File(path); return err },
		"Dir":  func() error { _, err := Dir(path); return err },
	} {
		done := make(chan error, 1)
		go func() { done <- read() }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s read a FIFO", name)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s waits on a FIFO", name)
		}
	}
}

// Review of PR #27: a link put where a file was examined is not that
// file, even when it leads to it, as after renaming the file and linking
// its old name to it.
func TestALinkToTheFileExaminedIsRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path, moved := filepath.Join(dir, "p"), filepath.Join(dir, "q")
	os.WriteFile(path, []byte("f"), 0o644)
	examined, _ := os.Lstat(path)
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, path); err != nil {
		t.Skipf("no link here: %v", err)
	}
	if f, err := Open(path, examined); !errors.Is(err, ErrReplaced) {
		if err == nil {
			f.Close()
		}
		t.Fatalf("a link to the file examined was opened as the file: %v", err)
	}
	if f, err := Open(moved, examined); err != nil {
		t.Errorf("the file under its new name: %v", err)
	} else {
		f.Close()
	}
}
