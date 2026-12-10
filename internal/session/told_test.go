package session

import (
	"os"
	"path/filepath"
	"testing"
)

// Issue #6, review of PR #22: what an agent was told of a decision concerns
// the changes it was told the decision covers, one file and one change of
// it at a time. Telling it for one file's change says nothing of another
// file's, even an older change only found to fall under the decision later,
// nor of a later change of the same file.
func TestWhatWasToldConcernsOneChangeOfOneFile(t *testing.T) {
	for name, c := range map[string]struct {
		tell   func(w *Work)
		change func(tree *Tree)
		agent  string
		hash   string
		rel    string
		want   bool
	}{
		"the change told": {
			tell: func(w *Work) { w.TellOf("r", "", "D-1", "h", []string{"x"}) },
			rel:  "x", hash: "h", want: true,
		},
		"a later change of the same file": {
			tell:   func(w *Work) { w.TellOf("r", "", "D-1", "h", []string{"x"}) },
			change: func(tree *Tree) { tree.Seq++; tree.Changed["x"] = tree.Seq },
			rel:    "x", hash: "h",
		},
		"an older change of another file told after a newer one": {
			tell: func(w *Work) { w.TellOf("r", "", "D-1", "h", []string{"y"}) },
			rel:  "x", hash: "h",
		},
		"another version of the decision": {
			tell: func(w *Work) { w.TellOf("r", "", "D-1", "h", []string{"x"}) },
			rel:  "x", hash: "h2",
		},
		"another agent": {
			tell:  func(w *Work) { w.TellOf("r", "", "D-1", "h", []string{"x"}) },
			agent: EndOfTurn, rel: "x", hash: "h",
		},
		"a version told again for another file keeps the first": {
			tell: func(w *Work) {
				w.TellOf("r", "", "D-1", "h", []string{"x"})
				w.TellOf("r", "", "D-1", "h", []string{"y"})
			},
			rel: "x", hash: "h", want: true,
		},
		"a version beyond the last eight": {
			tell: func(w *Work) {
				w.TellOf("r", "", "D-1", "h", []string{"x"})
				for _, h := range []string{"1", "2", "3", "4", "5", "6", "7", "8"} {
					w.TellOf("r", "", "D-1", h, []string{"x"})
				}
			},
			rel: "x", hash: "h",
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := &Work{Trees: map[string]*Tree{"r": {Seq: 2, Changed: map[string]uint64{"x": 1, "y": 2}}}}
			c.tell(w)
			if c.change != nil {
				c.change(w.Trees["r"])
			}
			if got := w.ToldOf("r", c.agent, "D-1", c.hash, c.rel); got != c.want {
				t.Errorf("ToldOf = %v, want %v", got, c.want)
			}
		})
	}
}

// Review of PR #22, third round: deliveries are numbered in the order they
// happen, across trees, and not by the changes they were about: a decision
// told late of an old change was told after one told early of a new
// change. Telling nothing numbers nothing.
func TestDeliveriesAreNumberedInTheOrderTheyHappen(t *testing.T) {
	w := &Work{Trees: map[string]*Tree{
		"a": {Seq: 1000, Changed: map[string]uint64{"x": 1000}},
		"b": {Seq: 2, Changed: map[string]uint64{"old": 1, "new": 2}},
	}}
	w.TellOf("b", "", "D-new", "h", []string{"new"})
	w.TellOf("a", "", "D-a", "h", []string{"x"})
	w.TellOf("b", "", "D-old", "h", []string{"old"})
	w.TellOf("b", "", "D-none", "h", nil)
	got := []uint64{w.LastTold("b", "", "D-new", "h"), w.LastTold("a", "", "D-a", "h"), w.LastTold("b", "", "D-old", "h")}
	if !(0 < got[0] && got[0] < got[1] && got[1] < got[2]) || w.Delivered != got[2] || w.LastTold("b", "", "D-none", "h") != 0 {
		t.Fatalf("delivery numbers %v, last %d", got, w.Delivered)
	}
}

// A second change of a file is a change of its own: the observation that
// finds it gives the file a higher number, and one that finds nothing
// leaves every number as it was.
func TestEachObservedChangeOfAFileHasItsOwnNumber(t *testing.T) {
	tree := &Tree{}
	tree.change([]string{"a", "b"})
	a1, b1 := tree.Changed["a"], tree.Changed["b"]
	if a1 == 0 || b1 != a1 {
		t.Fatalf("first changes numbered %d and %d", a1, b1)
	}
	tree.change(nil)
	if tree.Changed["a"] != a1 || tree.Changed["b"] != b1 {
		t.Fatalf("an observation that found nothing renumbered: %v", tree.Changed)
	}
	tree.change([]string{"a"})
	if tree.Changed["a"] <= a1 || tree.Changed["b"] != b1 {
		t.Fatalf("second change of a: %v after %d", tree.Changed, a1)
	}
}

// A state kept before changes were numbered, and what was told recorded
// per change, cannot be read: it is started over and the loss is told, as
// for any state that cannot be read, and the changes not settled are lost
// with it.
func TestAStateOfTheFormerFormIsStartedOverAndTold(t *testing.T) {
	for name, c := range map[string]struct {
		tree string
		lost bool
	}{
		"changes without numbers": {`{"met":true,"changed":{"x":true}}`, true},
		"told without changes":    {`{"met":true,"told":{"":{"D-1":["h"]}}}`, true},
		"the current form":        {`{"met":true,"seq":1,"changed":{"x":1},"told":{"":{"D-1":[{"hash":"h","changes":{"x":1},"at":7}]}}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := stateDir(t)
			os.WriteFile(filepath.Join(dir, "s1.json"), []byte(`{"context":{"decisions":{}},"work":{"trees":{"/r":`+c.tree+`}}}`), 0o644)
			var told bool
			var at uint64
			notes, err := Update(t.Context(), "s1", false, Event{}, func(s *State) error {
				told, at = s.Work.ToldOf("/r", "", "D-1", "h", "x"), s.Work.LastTold("/r", "", "D-1", "h")
				return nil
			})
			if err != nil || notes.Lost != c.lost || told == c.lost || (at == 7) == c.lost {
				t.Fatalf("err %v, read back: told %v at %d", err, told, at)
			}
		})
	}
}
