//go:build unix

package session

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kawasima/chroniclr/internal/testenv"
	"golang.org/x/sys/unix"
)

// Design review of PR #27: Git waiting on a FIFO where it reads a file of
// rules ends with the hook's time for work. The tree observed before keeps
// what was found, the one that ran out of time keeps its last observation
// and why it failed, and the state is saved though the time is over.
func TestATreeGitWaitsOnFailsWhenTheTimeIsOver(t *testing.T) {
	t.Parallel()
	waits, works := gitTree(t, "a"), gitTree(t, "b")
	sid := testenv.SessionID(t, "")
	hook(t, func(w *Work) {
		w.Meet(t.Context(), waits)
		w.Meet(t.Context(), works)
	})
	if err := unix.Mkfifo(filepath.Join(waits, ".gitignore"), 0o644); err != nil {
		t.Skipf("no FIFO here: %v", err)
	}
	os.WriteFile(filepath.Join(works, "b"), []byte("b2\n"), 0o644)
	var last *Tree
	began := time.Now()
	_, err := Update(t.Context(), sid, false, Event{}, func(s *State) error {
		last = &Tree{Last: s.Work.Trees[waits].Last}
		// The tree that works is observed in time, the other is not.
		if err := s.Work.Observe(t.Context(), works); err != nil {
			t.Error(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		if err := s.Work.Observe(ctx, waits); err == nil {
			t.Error("observed a tree Git waits in")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(began); d > 5*time.Second {
		t.Fatalf("took %s", d)
	}
	w := hook(t, func(*Work) {})
	if tree := w.Trees[waits]; !strings.Contains(tree.Failed, context.DeadlineExceeded.Error()) || tree.Last == nil || tree.Last.Head != last.Last.Head || len(tree.Changed) > 0 {
		t.Errorf("the tree that ran out of time: %+v", tree)
	}
	if tree := w.Trees[works]; tree.Failed != "" || tree.Changed["b"] == 0 {
		t.Errorf("the tree observed in time: %+v", tree)
	}
}
