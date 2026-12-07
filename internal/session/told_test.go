package session

import (
	"errors"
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

// A second change of a file is a change of its own: the observation that
// finds it gives the file a higher number, and one that finds nothing
// leaves every number as it was.
func TestEachObservedChangeOfAFileHasItsOwnNumber(t *testing.T) {
	root := gitTree(t, "a", "b")
	w := &Work{}
	w.Meet(root)
	numbers := func() (uint64, uint64) {
		t.Helper()
		if err := w.Observe(root); err != nil {
			t.Fatal(err)
		}
		return w.Trees[root].Changed["a"], w.Trees[root].Changed["b"]
	}
	os.WriteFile(filepath.Join(root, "a"), []byte("one\n"), 0o644)
	os.WriteFile(filepath.Join(root, "b"), []byte("one\n"), 0o644)
	a1, b1 := numbers()
	if a1 == 0 || b1 != a1 {
		t.Fatalf("first changes numbered %d and %d", a1, b1)
	}
	if a, b := numbers(); a != a1 || b != b1 {
		t.Fatalf("an observation that found nothing renumbered: %d %d", a, b)
	}
	os.WriteFile(filepath.Join(root, "a"), []byte("second\n"), 0o644)
	if a, b := numbers(); a <= a1 || b != b1 {
		t.Fatalf("second change of a numbered %d after %d, b %d after %d", a, a1, b, b1)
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
		"the current form":        {`{"met":true,"seq":1,"changed":{"x":1},"told":{"":{"D-1":[{"hash":"h","changes":{"x":1}}]}}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := stateDir(t)
			os.WriteFile(filepath.Join(dir, "s1.json"), []byte(`{"context":{"decisions":{}},"work":{"trees":{"/r":`+c.tree+`}}}`), 0o644)
			var kept int
			err := Update("s1", false, func(s *State) error { kept = len(s.Work.Trees); return nil })
			if errors.Is(err, ErrLost) != c.lost || (kept == 0) != c.lost {
				t.Fatalf("err %v, trees kept %d", err, kept)
			}
		})
	}
}
