package filelock

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A state file held open for a moment by another reader is still replaced.
func TestRenameWaitsForAFileHeldOpen(t *testing.T) {
	dir := t.TempDir()
	to := filepath.Join(dir, "state.json")
	from := filepath.Join(dir, "new")
	os.WriteFile(to, []byte("old"), 0o644)
	os.WriteFile(from, []byte("new"), 0o644)
	f, err := os.Open(to)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(from, to); err == nil {
		f.Close()
		t.Skip("this system replaces a file held open for reading")
	} else if !held(err) {
		t.Fatalf("not seen as held: %v", err)
	}
	time.AfterFunc(20*time.Millisecond, func() { f.Close() })
	if err := rename(from, to); err != nil {
		t.Fatal(err)
	}
}
