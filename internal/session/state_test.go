package session

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
)

func root(t *testing.T) string {
	t.Helper()
	r := t.TempDir()
	os.Mkdir(filepath.Join(r, corpus.DirName), 0o755)
	return r
}

func load(t *testing.T, r, sid string) *State {
	t.Helper()
	var got *State
	if err := Update(r, sid, func(s *State) error { got = s; return nil }); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestMarkAndEpoch(t *testing.T) {
	r := root(t)
	Update(r, "s1", func(s *State) error {
		s.Mark("D-1", "h1", Explained)
		s.Mark("D-1", "h1", Notified) // must not downgrade
		return nil
	})
	s := load(t, r, "s1")
	if !s.Explained("D-1", "h1") {
		t.Fatal("explained was lost or downgraded")
	}
	if s.Explained("D-1", "h2") {
		t.Fatal("explained carried over to new content")
	}
	Update(r, "s1", func(s *State) error { s.NextEpoch(); return nil })
	if s := load(t, r, "s1"); s.Notified("D-1", "h1") || s.Epoch != 1 {
		t.Fatal("epoch reset did not forget deliveries")
	}
	if s := load(t, r, "s2"); len(s.Decisions) != 0 {
		t.Fatal("sessions share state")
	}
}

func TestConcurrentUpdatesAreNotLost(t *testing.T) {
	r := root(t)
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := Update(r, "s1", func(s *State) error {
				s.Mark(fmt.Sprintf("D-%d", i), "h", Notified)
				return nil
			}); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := len(load(t, r, "s1").Decisions); n != 40 {
		t.Fatalf("lost updates: %d of 40", n)
	}
}

func TestRejectsUnsafeSessionID(t *testing.T) {
	if err := Update(root(t), "../evil", func(*State) error { return nil }); err == nil {
		t.Fatal("accepted path traversal in session id")
	}
}

func TestExclusiveLockSerializes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.lock")
	var mu sync.Mutex
	inside, maxInside := 0, 0
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock, err := lockExclusive(path)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			inside++
			maxInside = max(maxInside, inside)
			mu.Unlock()
			mu.Lock()
			inside--
			mu.Unlock()
			unlock()
		}()
	}
	wg.Wait()
	if maxInside != 1 {
		t.Fatalf("%d holders at once", maxInside)
	}
}
