//go:build unix

package worktree

import (
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Review of PR #27: a FIFO put in place of a file while it is read neither
// makes the reading wait nor is taken for the file.
func TestAFileReplacedByAFIFOIsTheFIFO(t *testing.T) {
	t.Parallel()
	s, path := examined(t, "one", func(path string, attempt int) {
		if attempt == 0 {
			os.Remove(path)
			unix.Mkfifo(path, 0o644)
		}
	})
	done := make(chan error, 1)
	var f File
	go func() {
		var err error
		f, _, err = s.identify("f", true)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading waits on a FIFO")
	}
	if fi, _ := os.Lstat(path); fi == nil || fi.Mode()&os.ModeNamedPipe == 0 {
		t.Skip("no FIFO here")
	}
	s.meddle = nil
	if want, _, _ := s.identify("f", true); f != want {
		t.Fatalf("identified %v, the FIFO is %v", f, want)
	}
}
