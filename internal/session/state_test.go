package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/filelock"
	"github.com/kawasima/chroniclr/internal/worktree"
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
	if _, err := Update(t.Context(), sid, true, Event{}, func(s *State) error { got = s; return nil }); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestExplainedIsTiedToContent(t *testing.T) {
	stateDir(t)
	Update(t.Context(), "s1", true, Event{}, func(s *State) error {
		s.Receive("D-1", "h1")
		s.Notify("D-1", "h1") // must not lower what was received
		return nil
	})
	s := load(t, "s1")
	if !s.Explained("D-1", "h1") || s.Explained("D-1", "h2") {
		t.Fatal("explained state does not follow the content hash")
	}
	Update(t.Context(), "s1", true, Event{}, func(s *State) error { s.NextEpoch(""); return nil })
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
		Update(t.Context(), sid, true, Event{}, func(s *State) error { return nil })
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
	Update(t.Context(), "zbusy", true, Event{}, func(s *State) error {
		close(entered)
		<-locking // Prune found the session idle and waits for its lock
		s.Turn.Mark("/r", time.Now())
		return nil
	})
	<-pruned
	if _, err := os.Stat(filepath.Join(dir, "idle.json")); err == nil {
		t.Error("idle session kept")
	}
	if s := load(t, "zbusy"); !s.Turn.Edited() {
		t.Error("an active session was pruned")
	}
	if _, err := os.Stat(filepath.Join(dir, "zbusy.lock")); err != nil {
		t.Error("the lock file of an active session was removed")
	}
}

func TestUpdateWithoutCreateLeavesUnknownSessionsAlone(t *testing.T) {
	dir := stateDir(t)
	called := false
	if _, err := Update(t.Context(), "s1", false, Event{}, func(*State) error { called = true; return nil }); err != nil || called {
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
			if _, err := Update(t.Context(), "s1", true, Event{}, func(s *State) error {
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
	if _, err := Update(t.Context(), "../evil", true, Event{}, func(*State) error { return nil }); err == nil {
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
	if notes, err := Update(t.Context(), "s1", false, Event{}, func(*State) error { called = true; return nil }); err != nil || !notes.Lost || !called {
		t.Fatalf("called=%v notes=%v err=%v", called, notes, err)
	}
	if notes, err := Update(t.Context(), "s1", false, Event{}, func(*State) error { return nil }); err != nil || notes.Lost {
		t.Fatalf("told again: %v %v", notes, err)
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

// at is n seconds into a day the tests take events from.
func at(n int) time.Time { return time.Date(2026, 1, 1, 0, 0, n, 0, time.UTC) }

var receipt = []Receipt{{Decision: "D-1", Hash: "h"}}

// Events applied in the order they happened leave a state that every
// order an update can apply them in leaves too, with any of them applied
// again after: one agent's events in the order they happened, an event
// that could not be read in that order with every other, and the rest
// in any order (Event). The states are compared whole.
func TestEventsLeaveOneStateInEveryOrderTheyCanBeApplied(t *testing.T) {
	// A tree is kept under its path resolved (State.Root), which an event
	// names as a hook found it.
	r, err := corpus.Resolve(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tree := func(s *State) { s.Work.Trees = map[string]*Tree{r: {}} }
	held := func(s *State) { tree(s); s.Agent("a1").Receive("D-1", "h") }
	observed := func(since time.Time) func(*State) {
		return func(s *State) {
			s.Work.Trees = map[string]*Tree{r: {Met: true, Since: since, Last: &worktree.Snapshot{}}}
		}
	}
	a1 := func(e Event) Event { e.Agent = "a1"; return e }
	read := func(s *State) bool { return s.ExplainedByAnyone(r, "D-1", "h") }
	for _, c := range []struct {
		name   string
		setup  func(*State)
		events []Event
		holds  func(*State) bool
	}{
		{"a receipt before a reset is forgotten", tree,
			[]Event{{At: at(1), Received: receipt}, {At: at(2), Reset: true}},
			func(s *State) bool { return !read(s) }},
		{"a receipt after a reset counts", tree,
			[]Event{{At: at(1), Reset: true}, {At: at(2), Received: receipt}},
			read},
		{"a reset applied twice in either order forgets once", tree,
			[]Event{{At: at(1), Reset: true}, {At: at(2), Received: receipt}, {At: at(3), Reset: true}, {At: at(4), Received: receipt}},
			read},
		{"a reset of a subagent forgets its context alone",
			func(s *State) { s.Receive("D-1", "h"); s.Agent("a1").Receive("D-1", "h") },
			[]Event{a1(Event{At: at(1), Reset: true})},
			func(s *State) bool { return s.Explained("D-1", "h") && !s.Agent("a1").Explained("D-1", "h") }},
		{"a reset of one agent and a receipt of another", tree,
			[]Event{a1(Event{At: at(1), Received: receipt}), {At: at(2), Reset: true}},
			read},
		{"what an agent received before it ended counts", tree,
			[]Event{a1(Event{At: at(1), Received: receipt}), a1(Event{At: at(2), End: true})},
			func(s *State) bool { return s.Agents["a1"] == nil && s.Work.Trees[r].Ended["D-1"].Has("h") }},
		{"what an agent forgot before it ended does not count", held,
			[]Event{a1(Event{At: at(1), Reset: true}), a1(Event{At: at(2), End: true})},
			func(s *State) bool { return !read(s) }},
		{"a receipt, a reset and an end", tree,
			[]Event{a1(Event{At: at(1), Received: receipt}), a1(Event{At: at(2), Reset: true}), a1(Event{At: at(3), End: true})},
			func(s *State) bool { return !read(s) }},
		{"an end counts for a tree not settled since", held,
			[]Event{a1(Event{At: at(2), End: true})},
			read},
		{"an end counts not for a tree settled since",
			func(s *State) { held(s); s.Work.Trees[r].Settled = at(3) },
			[]Event{a1(Event{At: at(2), End: true})},
			func(s *State) bool { return s.Work.Trees[r].Ended == nil }},
		{"what an agent that ended held is forgotten with what could not be read", held,
			[]Event{a1(Event{At: at(1), End: true}), {At: at(2), unread: true}},
			func(s *State) bool { return !read(s) }},
		{"what could not be read forgets what an agent held before it ended", held,
			[]Event{{At: at(1), unread: true}, a1(Event{At: at(2), End: true})},
			func(s *State) bool { return !read(s) }},
		{"a receipt after what could not be read counts", tree,
			[]Event{{At: at(1), unread: true}, {At: at(2), Received: receipt}},
			read},
		{"an edit before a turn belongs to the turn before", nil,
			[]Event{{At: at(1), Edited: []string{r}}, {At: at(2), Turn: true}},
			func(s *State) bool { return !s.Turn.Edited() && len(s.Turn.Roots()) == 0 }},
		{"a subagent's edit in a turn counts", nil,
			[]Event{{At: at(1), Turn: true}, a1(Event{At: at(2), Edited: []string{r}})},
			func(s *State) bool { return s.Turn.Edited() && slices.Equal(s.Turn.Roots(), []string{r}) }},
		{"a subagent's edit before a turn belongs to the turn before", nil,
			[]Event{a1(Event{At: at(1), Edited: []string{r}}), {At: at(2), Turn: true}},
			func(s *State) bool { return !s.Turn.Edited() }},
		{"a turn is not taken to have asked as the turn before did",
			func(s *State) { s.Turn.Ask(at(1)) },
			[]Event{{At: at(2), Turn: true}},
			func(s *State) bool { return !s.Turn.Asked() }},
		{"an earlier turn applied again does not undo a later one",
			func(s *State) { s.Turn.Ask(at(3)) },
			[]Event{{At: at(1), Turn: true}, {At: at(2), Turn: true}},
			func(s *State) bool { return s.Turn.Asked() && s.Turn.Started.Equal(at(2)) }},
		{"a tree not recorded before the agent acted has a gap", nil,
			[]Event{{At: at(1), Unmet: []string{r}, Why: "w"}},
			func(s *State) bool { return s.Work.Trees[r].Gap == "w" }},
		{"a tree recorded only since has a gap", observed(at(2)),
			[]Event{{At: at(1), Unmet: []string{r}, Why: "w"}},
			func(s *State) bool { return s.Work.Trees[r].Gap == "w" }},
		{"a tree observed from before has none", observed(at(0)),
			[]Event{{At: at(1), Unmet: []string{r}, Why: "w"}, a1(Event{At: at(2), Unmet: []string{r}, Why: "w"})},
			func(s *State) bool { return s.Work.Trees[r].Gap == "" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			state := func(order, again []Event) []byte {
				s := &State{Context: Context{Decisions: map[string]Seen{}}}
				if c.setup != nil {
					c.setup(s)
				}
				for _, e := range slices.Concat(order, again) {
					s.apply(e)
				}
				raw, err := json.Marshal(s)
				if err != nil {
					t.Fatal(err)
				}
				return raw
			}
			s := &State{}
			if err := json.Unmarshal(state(c.events, nil), s); err != nil {
				t.Fatal(err)
			}
			if !c.holds(s) {
				t.Fatal("does not hold in the order they happened")
			}
			want := state(c.events, nil)
			for _, order := range orders(c.events) {
				if !applicable(order) {
					continue
				}
				for _, again := range slices.Concat([][]Event{nil, c.events}, singles(c.events)) {
					if got := state(order, again); !bytes.Equal(got, want) {
						t.Fatalf("applied in order %v, then %v:\n%s\nwant\n%s", order, again, got, want)
					}
				}
			}
		})
	}
}

// An update applies the events it finds in the order they happened,
// whatever order their files are listed in.
func TestAnUpdateAppliesEventsInTheOrderTheyHappened(t *testing.T) {
	dir := stateDir(t)
	r, err := corpus.Resolve(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	Update(t.Context(), "s", true, Event{}, func(s *State) error {
		s.Work.Trees = map[string]*Tree{r: {}}
		s.Agent("a1").Receive("D-1", "h")
		return nil
	})
	now := time.Now()
	for name, e := range map[string]Event{
		"0": {At: now.Add(2 * time.Millisecond), Agent: "a1", End: true},
		"1": {At: now.Add(time.Millisecond), Agent: "a1", Reset: true},
	} {
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		if err := filelock.WriteAtomic(filepath.Join(dir, "s"+eventInfix+name), raw); err != nil {
			t.Fatal(err)
		}
	}
	if load(t, "s").ExplainedByAnyone(r, "D-1", "h") {
		t.Fatal("what the subagent forgot before it ended counts")
	}
}

// applicable is whether an update can apply events in this order: one
// agent's in the order they happened, and one that could not be read in
// that order with every other (Event).
func applicable(order []Event) bool {
	for i, a := range order {
		for _, b := range order[i+1:] {
			if (a.Agent == b.Agent || a.unread || b.unread) && b.At.Before(a.At) {
				return false
			}
		}
	}
	return true
}

// singles returns each event alone.
func singles(es []Event) [][]Event {
	var out [][]Event
	for _, e := range es {
		out = append(out, []Event{e})
	}
	return out
}

// orders returns every order of es.
func orders(es []Event) [][]Event {
	if len(es) <= 1 {
		return [][]Event{es}
	}
	var out [][]Event
	for i, e := range es {
		rest := slices.Concat(es[:i], es[i+1:])
		for _, o := range orders(rest) {
			out = append(out, append([]Event{e}, o...))
		}
	}
	return out
}

// An update removes the events it applied in the order they happened and
// stops at the first it cannot remove, so that an event left is never
// one a later event it lacks would undo: with the state gone too, as
// after a prune cut short, a receipt left does not outlive a reset.
func TestAnEventLeftBehindKeepsEveryLaterOne(t *testing.T) {
	dir := stateDir(t)
	now := time.Now()
	write := func(name string, e Event) string {
		path := filepath.Join(dir, "s"+eventInfix+name)
		raw, _ := json.Marshal(e)
		if err := filelock.WriteAtomic(path, raw); err != nil {
			t.Fatal(err)
		}
		return path
	}
	// Named so that the reset is listed first.
	received := write("1", Event{At: now.Add(-2 * time.Millisecond), Received: receipt})
	write("0", Event{At: now.Add(-time.Millisecond), Reset: true})
	removeFile = func(path string) error {
		if path == received {
			return errors.New("stuck")
		}
		return os.Remove(path)
	}
	defer func() { removeFile = os.Remove }()
	if load(t, "s").Explained("D-1", "h") {
		t.Fatal("a receipt before a reset counts")
	}
	if left, _ := events(dir, "s", false); len(left) != 2 {
		t.Fatalf("%d events left, want both", len(left))
	}
	os.Remove(filepath.Join(dir, "s.json"))
	if load(t, "s").Explained("D-1", "h") {
		t.Fatal("a receipt left behind outlived its reset")
	}
	removeFile = os.Remove
	load(t, "s")
	if left, _ := events(dir, "s", false); len(left) != 0 {
		t.Fatalf("%d events left, want none", len(left))
	}
}

// An unreadable event applied again, as when its file could not be
// removed, gives no tree a gap once that tree was settled: only the first
// time it raises the floor does.
func TestAnUnreadableEventAppliedAgainGivesNoGapAgain(t *testing.T) {
	s := &State{Context: Context{Decisions: map[string]Seen{}}}
	s.Work.Trees = map[string]*Tree{"/r": {}}
	e := Event{At: at(1), unread: true}
	s.apply(e)
	if s.Work.Trees["/r"].Gap == "" {
		t.Fatal("no gap")
	}
	s.Work.Trees["/r"].Gap = "" // told and settled
	s.apply(e)
	if g := s.Work.Trees["/r"].Gap; g != "" {
		t.Fatalf("gap again: %q", g)
	}
}

// An update applies the events recorded for its session, and removes
// them once it saved the state.
func TestAnUpdateAppliesTheRecordedEventsAndRemovesThem(t *testing.T) {
	dir := stateDir(t)
	Update(t.Context(), "s", true, Event{Received: receipt}, func(*State) error { return nil })
	if !load(t, "s").Explained("D-1", "h") {
		t.Fatal("the hook's own receipt was not applied")
	}
	if err := record(dir, "s", Event{At: time.Now(), Reset: true}); err != nil {
		t.Fatal(err)
	}
	if load(t, "s").Explained("D-1", "h") {
		t.Fatal("a recorded reset was not applied")
	}
	if events, _ := filepath.Glob(filepath.Join(dir, "s"+eventInfix+"*")); len(events) != 0 {
		t.Fatalf("events left: %v", events)
	}
}

// Review of d20281b on PR #27 (F13): a file that does not hold an event
// is not taken for one that changed nothing. What it could have said is
// applied as the most it could mean, once, and the update says so.
func TestAnEventThatCannotBeReadIsAppliedAsTheMostItCouldMean(t *testing.T) {
	now := time.Now().Format(time.RFC3339Nano)
	for name, raw := range map[string]string{
		"not JSON":              "{",
		"no fact":               `{"at":"` + now + `"}`,
		"no time":               `{"reset":true}`,
		"an unknown field":      `{"at":"` + now + `","reset":true,"kind":"x"}`,
		"the end of no agent":   `{"at":"` + now + `","end":true}`,
		"an agent that is not":  `{"at":"` + now + `","agent":"a/b","reset":true}`,
		"a receipt of nothing":  `{"at":"` + now + `","received":[{"decision":"","hash":"h"}]}`,
		"a relative tree":       `{"at":"` + now + `","edited":["r"]}`,
		"an unmet tree, no why": `{"at":"` + now + `","unmet":["/r"]}`,
		"two values":            `{"at":"` + now + `","reset":true}{}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := stateDir(t)
			Update(t.Context(), "s", true, Event{}, func(s *State) error {
				s.Work.Trees = map[string]*Tree{"/r": {}}
				s.Receive("D-1", "h")
				s.Agent("a1").Receive("D-1", "h")
				s.Turn.Ask(time.Now().Add(-time.Hour))
				return nil
			})
			os.WriteFile(filepath.Join(dir, "s"+eventInfix+"x"), []byte(raw), 0o644)
			var s *State
			notes, err := Update(t.Context(), "s", false, Event{}, func(st *State) error { s = st; return nil })
			if err != nil || !notes.Unread {
				t.Fatalf("notes %v, err %v", notes, err)
			}
			if s.ExplainedByAnyone("/r", "D-1", "h") || !s.Turn.Edited() || s.Turn.Asked() || s.Work.Trees["/r"].Gap == "" {
				t.Fatalf("not the most it could mean: %+v", s)
			}
			if events, _ := filepath.Glob(filepath.Join(dir, "s"+eventInfix+"*")); len(events) != 0 {
				t.Fatalf("events left: %v", events)
			}
		})
	}
	// Applied again, as when its file could not be removed, it forgets
	// nothing received since.
	s := &State{Context: Context{Decisions: map[string]Seen{}}}
	s.forgetAll(at(1), "w")
	s.receive("", receipt[0], at(2))
	s.forgetAll(at(1), "w")
	if !s.Explained("D-1", "h") {
		t.Fatal("applied again, it forgot what was received since")
	}
	// One applied after a later one keeps what the later forgot
	// forgotten, in a context it found as in one made after.
	s = &State{Context: Context{Decisions: map[string]Seen{}}}
	s.forgetAll(at(3), "w")
	s.forgetAll(at(1), "w")
	s.receive("a1", receipt[0], at(2))
	if s.ExplainedByAnyone("/r", "D-1", "h") {
		t.Fatal("a receipt from before a later loss counts")
	}
}

// Review of the design: a subagent's end is recorded when the session has
// events but no state yet, so that a receipt recorded before it does not
// bring its context back once a state is made.
func TestAnEventIsRecordedWhileTheSessionHasEventsOnly(t *testing.T) {
	dir := stateDir(t)
	if err := record(dir, "s", Event{At: time.Now(), Agent: "a1", Received: receipt}); err != nil {
		t.Fatal(err)
	}
	if _, err := Update(t.Context(), "s", false, Event{Agent: "a1", End: true}, func(*State) error { t.Fatal("ran without a state"); return nil }); err != nil {
		t.Fatal(err)
	}
	if s := load(t, "s"); s.Agents["a1"] != nil {
		t.Fatal("the receipt brought an ended subagent back")
	}
}

// Review of the design: a state started over keeps no receipt an event
// left from before, since the resets that undid it may be gone.
func TestAStateStartedOverCountsNoEarlierReceipt(t *testing.T) {
	dir := stateDir(t)
	os.WriteFile(filepath.Join(dir, "s.json"), []byte("{"), 0o644)
	record(dir, "s", Event{At: time.Now().Add(-time.Minute), Received: receipt})
	var s *State
	notes, err := Update(t.Context(), "s", false, Event{}, func(st *State) error { s = st; return nil })
	if err != nil || !notes.Lost || s.Explained("D-1", "h") {
		t.Fatalf("notes %v, err %v, explained %v", notes, err, s.Explained("D-1", "h"))
	}
}

// Review of d20281b on PR #27 (F12): pruning removes a session as a
// whole, its events with its state, and leaves whole a session one of
// whose files is recent or whose lock is held; an event recorded while it
// prunes stays.
// A prune that cannot remove a file of a session stops there: its state
// first, then its events in the order they happened, so that what is
// left is never an event without one that came after it.
func TestPruneLeavesTheLatestOfASessionItCannotRemoveWhole(t *testing.T) {
	dir := stateDir(t)
	old := func(n int) time.Time { return time.Now().Add(-48*time.Hour + time.Duration(n)*time.Minute) }
	// A directory that holds a file cannot be removed as a file is.
	stuck := func(path string, at time.Time) {
		if err := os.MkdirAll(filepath.Join(path, "x"), 0o755); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(path, at, at)
	}
	event := func(sid, name string, at time.Time) {
		path := filepath.Join(dir, sid+eventInfix+name)
		raw, _ := json.Marshal(Event{At: at, Reset: true})
		os.WriteFile(path, raw, 0o644)
		os.Chtimes(path, at, at)
	}
	stuck(filepath.Join(dir, "state.json"), old(0))
	event("state", "a", old(1))
	event("events", "c", old(1))
	stuck(filepath.Join(dir, "events"+eventInfix+"b"), old(2))
	event("events", "a", old(3))
	Prune(24 * time.Hour)
	for _, c := range []struct {
		name string
		left bool
	}{
		{"state.json", true}, {"state" + eventInfix + "a", true},
		{"events" + eventInfix + "c", false}, {"events" + eventInfix + "b", true}, {"events" + eventInfix + "a", true},
	} {
		if _, err := os.Lstat(filepath.Join(dir, c.name)); (err == nil) != c.left {
			t.Errorf("%s left: %v, want %v", c.name, err == nil, c.left)
		}
	}
}

func TestPruneRemovesASessionAsAWhole(t *testing.T) {
	dir := stateDir(t)
	old := time.Now().Add(-48 * time.Hour)
	make := func(sid string, state bool, recent bool) {
		if state {
			Update(t.Context(), sid, true, Event{}, func(*State) error { return nil })
			os.Chtimes(filepath.Join(dir, sid+".json"), old, old)
		}
		path := filepath.Join(dir, sid+eventInfix+"1")
		os.WriteFile(path, []byte("{}"), 0o644)
		if !recent {
			os.Chtimes(path, old, old)
		}
	}
	make("idle", true, false)
	make("orphan", false, false)
	make("resumed", true, true)
	make("held", true, false)
	make("racing", true, false)
	// A lock file left alone, as where it could not be removed while held.
	os.WriteFile(filepath.Join(dir, "alone.lock"), nil, 0o644)
	release, err := filelock.Lock(t.Context(), filepath.Join(dir, "held.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	pruneLocking = func(sid string) {
		if sid == "racing" {
			record(dir, sid, Event{At: time.Now(), Reset: true})
		}
	}
	defer func() { pruneLocking = func(string) {} }()
	Prune(24 * time.Hour)
	left := func(sid string) int {
		files, _ := filepath.Glob(filepath.Join(dir, sid+".*"))
		return len(files)
	}
	for sid, want := range map[string]int{"idle": 0, "orphan": 0, "resumed": 3, "held": 3, "racing": 2, "alone": 0} {
		if n := left(sid); n != want {
			files, _ := filepath.Glob(filepath.Join(dir, sid+".*"))
			t.Errorf("%s: %d files left, want %d: %v", sid, n, want, files)
		}
	}
}

// Pruning waits for no lock: a session whose lock another holds is left
// as it is, at once.
func TestPruningWaitsForNoLock(t *testing.T) {
	dir := stateDir(t)
	Update(t.Context(), "old", true, Event{}, func(s *State) error { return nil })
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
