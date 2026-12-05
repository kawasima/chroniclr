package session

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/kawasima/chroniclr/internal/corpus"
)

func stateDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	t.Setenv("CHRONICLR_STATE_DIR", d)
	return d
}

func load(t *testing.T, sid string) *State {
	t.Helper()
	var got *State
	if err := Update(sid, true, func(s *State) error { got = s; return nil }); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestExplainedIsTiedToContent(t *testing.T) {
	stateDir(t)
	Update("s1", true, func(s *State) error {
		s.Receive("D-1", "h1")
		s.Notify("D-1", "h1") // must not lower what was received
		return nil
	})
	s := load(t, "s1")
	if !s.Explained("D-1", "h1") || s.Explained("D-1", "h2") {
		t.Fatal("explained state does not follow the content hash")
	}
	Update("s1", true, func(s *State) error { s.NextEpoch(); return nil })
	if s := load(t, "s1"); s.Notified("D-1", "h1") || s.Epoch != 1 {
		t.Fatal("epoch reset did not forget deliveries")
	}
	if s := load(t, "s2"); len(s.Decisions) != 0 {
		t.Fatal("sessions share state")
	}
}

func diag(size int, violations ...string) corpus.Diagnostic {
	subjects := make([]string, size)
	for i := range subjects {
		subjects[i] = fmt.Sprint("D-", i)
	}
	return corpus.Diagnostic{Severity: corpus.SeverityError, Subjects: subjects, Violations: violations}
}

// Review P1-2 (second round): a new problem in a corpus is told even after
// another one was, and a grown one is told again.
func TestTellIsPerProblemNotPerCorpus(t *testing.T) {
	s := &State{Decisions: map[string]Seen{}}
	if got := s.Tell("/r", []corpus.Diagnostic{diag(2, "competing-answers Q1")}); len(got) != 1 {
		t.Fatal("first problem not told")
	}
	if got := s.Tell("/r", []corpus.Diagnostic{diag(2, "competing-answers Q1")}); len(got) != 0 {
		t.Fatal("problem told twice")
	}
	if got := s.Tell("/r", []corpus.Diagnostic{diag(2, "competing-answers Q1"), diag(1, "unreadable x h")}); len(got) != 1 {
		t.Fatalf("new problem in the same corpus: %v", got)
	}
	if got := s.Tell("/r", []corpus.Diagnostic{diag(3, "competing-answers Q1")}); len(got) != 1 {
		t.Fatal("grown problem not told again")
	}
	if got := s.Tell("/worktree", []corpus.Diagnostic{diag(3, "competing-answers Q1")}); len(got) != 1 {
		t.Fatal("the same problem in another checkout was not told")
	}
	s.NextEpoch()
	if got := s.Tell("/r", []corpus.Diagnostic{diag(1, "unreadable x h")}); len(got) != 1 {
		t.Fatal("problem not told again after a context reset")
	}
}

// Review P2-5 (second round): pruning never takes a session's lock from
// under a hook that uses it, and spares a session that becomes active while
// it waits.
func TestPruneRemovesOnlyIdleSessionsUnderTheirLock(t *testing.T) {
	dir := stateDir(t)
	for _, sid := range []string{"idle", "busy"} {
		Update(sid, true, func(s *State) error { return nil })
		old := time.Now().Add(-48 * time.Hour)
		os.Chtimes(filepath.Join(dir, sid+".json"), old, old)
		// Taking a lock does not touch its file, so a long-lived
		// session's lock file looks old.
		os.Chtimes(filepath.Join(dir, sid+".lock"), old, old)
	}
	entered := make(chan struct{})
	done := make(chan struct{})
	go func() {
		Update("busy", true, func(s *State) error {
			close(entered)
			time.Sleep(100 * time.Millisecond) // Prune runs meanwhile
			s.Turn.Edited = true
			return nil
		})
		close(done)
	}()
	<-entered
	Prune(24 * time.Hour)
	<-done
	if _, err := os.Stat(filepath.Join(dir, "idle.json")); err == nil {
		t.Error("idle session kept")
	}
	if !load(t, "busy").Turn.Edited {
		t.Error("an active session was pruned")
	}
	if _, err := os.Stat(filepath.Join(dir, "busy.lock")); err != nil {
		t.Error("the lock file of an active session was removed")
	}
}

func TestUpdateWithoutCreateLeavesUnknownSessionsAlone(t *testing.T) {
	dir := stateDir(t)
	called := false
	if err := Update("s1", false, func(*State) error { called = true; return nil }); err != nil || called {
		t.Fatalf("called=%v err=%v", called, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("files created: %v", entries)
	}
}

func TestConcurrentUpdatesAreNotLost(t *testing.T) {
	stateDir(t)
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := Update("s1", true, func(s *State) error {
				s.Notify(fmt.Sprintf("D-%d", i), "h")
				return nil
			}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := len(load(t, "s1").Decisions); n != 40 {
		t.Fatalf("lost updates: %d of 40", n)
	}
}

func TestRejectsUnsafeSessionID(t *testing.T) {
	dir := stateDir(t)
	if err := Update("../evil", true, func(*State) error { return nil }); err == nil {
		t.Fatal("accepted path traversal in session id")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "evil.json")); err == nil {
		t.Fatal("wrote outside the state directory")
	}
}
