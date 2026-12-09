//go:build unix

package fsread

import (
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
