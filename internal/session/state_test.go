package session

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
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

func TestExplainedNeedsEveryPageOfTheSameContent(t *testing.T) {
	stateDir(t)
	Update("s1", true, func(s *State) error {
		s.Receive("D-1", "h1", 1, 2)
		s.Notify("D-1", "h1") // must not lower what was received
		return nil
	})
	s := load(t, "s1")
	if s.Explained("D-1", "h1") {
		t.Fatal("explained after one of two pages")
	}
	if got := s.MissingPages("D-1", "h1"); len(got) != 1 || got[0] != 2 {
		t.Fatalf("missing pages %v", got)
	}
	Update("s1", true, func(s *State) error { s.Receive("D-1", "h2", 2, 2); return nil })
	if load(t, "s1").Explained("D-1", "h2") {
		t.Fatal("pages of different content were combined")
	}
	Update("s1", true, func(s *State) error { s.Receive("D-1", "h2", 1, 2); return nil })
	if !load(t, "s1").Explained("D-1", "h2") {
		t.Fatal("not explained after both pages")
	}
	Update("s1", true, func(s *State) error { s.NextEpoch(); return nil })
	if s := load(t, "s1"); s.Notified("D-1", "h2") || s.Epoch != 1 {
		t.Fatal("epoch reset did not forget deliveries")
	}
	if s := load(t, "s2"); len(s.Decisions) != 0 {
		t.Fatal("sessions share state")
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
