package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/filelock"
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
	if err := Update(t.Context(), sid, true, func(s *State) error { got = s; return nil }); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestExplainedIsTiedToContent(t *testing.T) {
	stateDir(t)
	Update(t.Context(), "s1", true, func(s *State) error {
		s.Receive("D-1", "h1")
		s.Notify("D-1", "h1") // must not lower what was received
		return nil
	})
	s := load(t, "s1")
	if !s.Explained("D-1", "h1") || s.Explained("D-1", "h2") {
		t.Fatal("explained state does not follow the content hash")
	}
	Update(t.Context(), "s1", true, func(s *State) error { s.NextEpoch(""); return nil })
	if s := load(t, "s1"); s.Notified("D-1", "h1") || s.Epoch != 1 {
		t.Fatal("epoch reset did not forget deliveries")
	}
	if s := load(t, "s2"); len(s.Decisions) != 0 {
		t.Fatal("sessions share state")
	}
}

// Review P1-2 (second round): a new problem in a corpus is told even after
// another one was, and a grown one is told again.
// Being told is about content: a problem is told once per corpus and
// context, a different one is told even if it is no larger, and one that
// was fixed and came back is told again.
func TestProblemsAreToldByContent(t *testing.T) {
	s := &State{Decisions: map[string]Seen{}}
	tell := func(root string, ds ...corpus.Diagnostic) int {
		s.Forget(root, ds)
		got := s.Unshown(root, ds)
		for _, d := range got {
			s.Reached(root, d, Shown)
		}
		return len(got)
	}
	ab := corpus.Diagnostic{Code: "competing-answers", Subjects: []string{"D1", "D2"}, Violations: []string{"competing-answers Q1"}, Message: "D1, D2 compete"}
	ac := corpus.Diagnostic{Code: "competing-answers", Subjects: []string{"D1", "D3"}, Violations: []string{"competing-answers Q1"}, Message: "D1, D3 compete"}
	steps := []struct {
		root string
		ds   []corpus.Diagnostic
		want int
	}{
		{"/r", []corpus.Diagnostic{ab}, 1},
		{"/r", []corpus.Diagnostic{ab}, 0},        // told once
		{"/r", []corpus.Diagnostic{ac}, 1},        // other decisions, same size
		{"/worktree", []corpus.Diagnostic{ac}, 1}, // another checkout
		{"/r", nil, 0},                     // fixed
		{"/r", []corpus.Diagnostic{ac}, 1}, // and back
	}
	for i, st := range steps {
		if got := tell(st.root, st.ds...); got != st.want {
			t.Fatalf("step %d: told %d, want %d", i, got, st.want)
		}
	}
	if got := s.Unshown("/r", []corpus.Diagnostic{ab}); len(got) != 1 {
		t.Fatal("Unshown marked something")
	}
	s.NextEpoch("")
	if got := s.Unshown("/r", []corpus.Diagnostic{ac}); len(got) != 1 {
		t.Fatal("problem not told again after a context reset")
	}
}

// Review 4: being counted in a list cut short is not being shown, and
// neither lowers the other.
func TestCountedIsNotShown(t *testing.T) {
	s := &State{Decisions: map[string]Seen{}}
	s.Count("D-1", "h1")
	if !s.Known("D-1", "h1") || s.Notified("D-1", "h1") || s.Known("D-1", "h2") {
		t.Fatal("counted decision")
	}
	s.Notify("D-1", "h1")
	s.Count("D-1", "h1")
	if !s.Notified("D-1", "h1") {
		t.Fatal("counting lowered a shown decision")
	}
	d := corpus.Diagnostic{Code: "unreadable", Message: "x"}
	s.Reached("/r", d, Counted)
	if len(s.Unknown("/r", []corpus.Diagnostic{d})) != 0 || len(s.Unshown("/r", []corpus.Diagnostic{d})) != 1 {
		t.Fatal("counted problem")
	}
	s.Reached("/r", d, Shown)
	s.Reached("/r", d, Counted)
	if len(s.Unshown("/r", []corpus.Diagnostic{d})) != 0 {
		t.Fatal("counting lowered a shown problem")
	}
}

// Review P2-5 (second round): pruning never takes a session's lock from
// under a hook that uses it, and spares a session that became active since
// it found it idle.
func TestPruneRemovesOnlyIdleSessionsUnderTheirLock(t *testing.T) {
	dir := stateDir(t)
	for _, sid := range []string{"idle", "zbusy"} {
		Update(t.Context(), sid, true, func(s *State) error { return nil })
		old := time.Now().Add(-48 * time.Hour)
		os.Chtimes(filepath.Join(dir, sid+".json"), old, old)
		// Taking a lock does not touch its file, so a long-lived
		// session's lock file looks old.
		os.Chtimes(filepath.Join(dir, sid+".lock"), old, old)
	}
	entered, locking, pruned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	pruneLocking = func(sid string) {
		if sid == "zbusy" {
			close(locking)
		}
	}
	defer func() { pruneLocking = func(string) {} }()
	go func() {
		<-entered
		Prune(24 * time.Hour)
		close(pruned)
	}()
	Update(t.Context(), "zbusy", true, func(s *State) error {
		close(entered)
		<-locking // Prune found the session idle and waits for its lock
		s.Turn.Edited = true
		return nil
	})
	<-pruned
	if _, err := os.Stat(filepath.Join(dir, "idle.json")); err == nil {
		t.Error("idle session kept")
	}
	if !load(t, "zbusy").Turn.Edited {
		t.Error("an active session was pruned")
	}
	if _, err := os.Stat(filepath.Join(dir, "zbusy.lock")); err != nil {
		t.Error("the lock file of an active session was removed")
	}
}

func TestUpdateWithoutCreateLeavesUnknownSessionsAlone(t *testing.T) {
	dir := stateDir(t)
	called := false
	if err := Update(t.Context(), "s1", false, func(*State) error { called = true; return nil }); err != nil || called {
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
			if err := Update(t.Context(), "s1", true, func(s *State) error {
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
	if err := Update(t.Context(), "../evil", true, func(*State) error { return nil }); err == nil {
		t.Fatal("accepted path traversal in session id")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "evil.json")); err == nil {
		t.Fatal("wrote outside the state directory")
	}
}

// Review of PR #10, second round: reading one version of a decision does
// not make the agent forget another, as two working trees of one
// repository can hold.
func TestReadingOneVersionKeepsAnother(t *testing.T) {
	s := &State{Context: Context{Decisions: map[string]Seen{}}}
	s.Receive("D-1", "h1")
	s.Receive("D-1", "h2")
	if !s.Explained("D-1", "h1") || !s.Explained("D-1", "h2") || !s.ExplainedByAnyone("", "D-1", "h1") || s.ReadBefore("D-1", "h1") {
		t.Fatalf("%+v", s.Decisions["D-1"])
	}
	if !s.ReadBefore("D-1", "h3") {
		t.Fatal("a version not read is not told as changed since read")
	}
}

// Review of PR #10, third and fourth rounds: what an agent that has ended
// read and was told counts for a tree until its changes are settled, and
// only for that tree: settling one tree keeps what concerns another.
func TestSettlingATreeDropsOnlyWhatConcernsIt(t *testing.T) {
	s := &State{Work: Work{Trees: map[string]*Tree{
		"a": {Met: true, Changed: map[string]uint64{"x": 1}},
		"b": {Met: true, Changed: map[string]uint64{"y": 1}},
	}}}
	s.Agent("sub").Receive("D-1", "h")
	s.Work.TellOf("a", "", "D-2", "h", []string{"x"})
	s.Work.TellOf("b", "", "D-2", "h", []string{"y"})
	s.EndAgent("sub")
	if !s.ExplainedByAnyone("a", "D-1", "h") {
		t.Fatal("what an ended agent read before settling did not count")
	}
	s.Work.Settle("a")
	if s.ExplainedByAnyone("a", "D-1", "h") || s.Work.ToldOf("a", "", "D-2", "h", "x") || len(s.Work.Changed("a")) != 0 {
		t.Fatal("what concerned the settled tree still counts")
	}
	if !s.ExplainedByAnyone("b", "D-1", "h") || !s.Work.ToldOf("b", "", "D-2", "h", "y") || len(s.Work.Changed("b")) != 1 {
		t.Fatal("settling one tree dropped what concerns another")
	}
}

// What a subagent held when it ended counts for the changes of a tree it
// met after reading, and of one settled between its reading and its end:
// its changes there were made while it held what it read.
func TestWhatAnEndedAgentHeldCountsWheneverTheTreeWasMet(t *testing.T) {
	s := &State{Work: Work{Trees: map[string]*Tree{"settled": {Met: true}}}}
	s.Agent("sub").Receive("D-1", "h")
	s.Work.Trees["late"] = &Tree{Met: true}
	s.Work.Settle("settled")
	s.EndAgent("sub")
	for _, root := range []string{"late", "settled"} {
		if !s.ExplainedByAnyone(root, "D-1", "h") {
			t.Errorf("%s: what the subagent held does not count", root)
		}
	}
}

// Review of PR #10, fourth round: a new turn records every tree again,
// with or without changes, since work in it may still be going on; a tree
// that is not recorded is not observed and keeps its changes.
func TestANewTurnKeepsEveryTree(t *testing.T) {
	clean := t.TempDir() // outside Git: recorded with nothing to compare
	w := Work{Trees: map[string]*Tree{clean: {Met: true}}}
	w.Restart(t.Context())
	if tree := w.Trees[clean]; tree == nil || !tree.Met {
		t.Fatal("a tree without changes stopped being watched")
	}
	w.Trees["kept"] = &Tree{Changed: map[string]uint64{"x": 1}} // as left by a failed record
	if err := w.Observe(t.Context(), "kept"); err != ErrNotMet || len(w.Changed("kept")) != 1 {
		t.Fatalf("observed %v, changes %v", err, w.Changed("kept"))
	}
}

// A state that cannot be read is started over and saved, and the update
// says so once, so that the loss is told rather than hidden.
func TestAnUnreadableStateIsStartedOverAndTold(t *testing.T) {
	dir := stateDir(t)
	os.WriteFile(filepath.Join(dir, "s1.json"), []byte("{"), 0o644)
	called := false
	if err := Update(t.Context(), "s1", false, func(*State) error { called = true; return nil }); !errors.Is(err, ErrLost) || !called {
		t.Fatalf("called=%v err=%v", called, err)
	}
	if err := Update(t.Context(), "s1", false, func(*State) error { return nil }); err != nil {
		t.Fatalf("told again: %v", err)
	}
}

// A relative state directory would name another directory in each
// directory a hook runs in.
func TestARelativeStateDirectoryIsRefused(t *testing.T) {
	t.Setenv("CHRONICLR_STATE_DIR", "state")
	if d, err := Dir(); err == nil {
		t.Fatalf("got %q", d)
	}
}

// Different diagnostics have different fingerprints, whatever their
// fields hold: a separator inside a field does not end it.
func TestFingerprintKeepsFieldsApart(t *testing.T) {
	t.Parallel()
	a := corpus.Diagnostic{Code: "c", Subjects: []string{"a\x00"}}
	b := corpus.Diagnostic{Code: "c", Subjects: []string{"a", ""}}
	c := corpus.Diagnostic{Code: "c", Subjects: []string{"a"}, Violations: []string{""}}
	if Fingerprint(a) == Fingerprint(b) || Fingerprint(b) == Fingerprint(c) {
		t.Fatal("two diagnostics have one fingerprint")
	}
}

// Review of dc76458 on PR #27: what happens to a context is applied by the
// next update that saves the state, whichever hook makes it: a reset
// forgets what the context received, and a subagent's end forgets its
// context, what it held counting only for the trees not settled since it
// ended. An event is applied once.
func TestAnEventOfAContextIsAppliedByTheNextUpdate(t *testing.T) {
	for _, c := range []struct {
		name string
		// record records the event, before or after the tree is settled.
		record      func(sid string) error
		settledThen bool
		main, sub   bool // whose reading counts after
		ended       bool // whether the tree holds the subagent's reading
	}{
		{"reset of the main agent", func(sid string) error { return Reset(sid, "") }, false, false, true, false},
		{"reset of a subagent", func(sid string) error { return Reset(sid, "a1") }, false, true, false, false},
		{"end, tree not settled since", func(sid string) error { return End(sid, "a1") }, false, true, false, true},
		{"end, tree settled since", func(sid string) error { return End(sid, "a1") }, true, true, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := stateDir(t)
			if err := Update(t.Context(), "s", true, func(s *State) error {
				s.Work.Trees = map[string]*Tree{"/r": {}}
				s.Receive("D-1", "h")
				s.Agent("a1").Receive("D-1", "h")
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := c.record("s"); err != nil {
				t.Fatal(err)
			}
			if c.settledThen {
				// The tree is settled after the event, by an update that
				// does not apply it, as one whose events were listed first.
				raw, _ := os.ReadFile(filepath.Join(dir, "s.json"))
				var s State
				json.Unmarshal(raw, &s)
				s.Work.Settle("/r")
				raw, _ = json.Marshal(&s)
				os.WriteFile(filepath.Join(dir, "s.json"), raw, 0o644)
			}
			s := load(t, "s")
			_, sub := s.Agents["a1"]
			if s.Explained("D-1", "h") != c.main || sub != c.sub || (s.Work.Trees["/r"].Ended["D-1"] != nil) != c.ended {
				t.Fatalf("main %v, subagent %v, ended %v", s.Explained("D-1", "h"), sub, s.Work.Trees["/r"].Ended)
			}
			if events, _ := filepath.Glob(filepath.Join(dir, "s"+eventInfix+"*")); len(events) != 0 {
				t.Fatalf("events left: %v", events)
			}
		})
	}
}

// Pruning waits for no lock: a session whose lock another holds is left
// as it is, at once.
func TestPruningWaitsForNoLock(t *testing.T) {
	dir := stateDir(t)
	Update(t.Context(), "old", true, func(s *State) error { return nil })
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(filepath.Join(dir, "old.json"), old, old)
	release, err := filelock.Lock(t.Context(), filepath.Join(dir, "old.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	began := time.Now()
	Prune(24 * time.Hour)
	if d := time.Since(began); d > time.Second {
		t.Fatalf("took %s", d)
	}
	if _, err := os.Stat(filepath.Join(dir, "old.json")); err != nil {
		t.Fatal("a session whose lock is held was pruned")
	}
}
