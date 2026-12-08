package corpus

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
)

// The force a decision binds with is derived (Corpus.Force); the stored
// field is only the force it was recorded with. A read of the stored field
// anywhere else would decide by a force that leaves out raises, so each
// place that may read it is listed here with why, and any other fails.
func TestTheRecordedForceIsReadOnlyWhereItIsMeant(t *testing.T) {
	allowed := map[string]int{
		"internal/decision/decision.go": 1, // the field
		"internal/corpus/projection.go": 1, // Force derives from it
		"internal/cli/lifecycle.go":     2, // a successor's own force, against its predecessors' derived ones
		"tests/bench/main.go":           1, // builds records
	}
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && strings.HasPrefix(d.Name(), ".") && p != root {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if got := strings.Count(string(b), "RecordedForce"); got != allowed[rel] {
			t.Errorf("%s names RecordedForce %d time(s), want %d: ask Corpus.Force for the force a decision binds with", rel, got, allowed[rel])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A query that answers from Status is complete only while every kind of
// record Status is derived from could be read. statusKinds says which; this
// holds it to the derivation: a corpus with a record of every kind bearing
// on a decision loses each kind in turn, and a kind whose loss changes a
// Status must be in the list.
func TestStatusKindsAreWhatStatusIsDerivedFrom(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	mustCreate(t, root, question("Q-0000000000Q1"))
	mustCreate(t, root, question("Q-0000000000Q2"))
	a := sampleDecision("D-0000000000A1", "src/**")
	a.Question = "Q-0000000000Q1"
	mustCreate(t, root, a)
	mustCreate(t, root, raise("A-0000000000R1", "D-0000000000A1", decision.ForcePreferred))
	mustCreate(t, root, sampleDecision("D-0000000000B1", "src/**"))
	mustCreate(t, root, successor("D-0000000000B2", "D-0000000000B1"))
	mustCreate(t, root, sampleDecision("D-0000000000W1", "src/**"))
	mustCreate(t, root, &decision.Withdrawal{ID: "W-0000000000W1", Decision: "D-0000000000W1", Reason: "r", Recorded: rec})
	mustCreate(t, root, reframing("R-0000000000R1", "Q-0000000000Q1", "Q-0000000000Q2", "broader"))
	statuses := func(c *Corpus) map[string]Status {
		out := map[string]Status{}
		for id := range c.Decisions {
			out[id] = c.Status(id)
		}
		return out
	}
	whole := statuses(Load(root))
	for k, dir := range kindDirs {
		t.Run(dir, func(t *testing.T) {
			t.Parallel()
			lost := t.TempDir()
			if err := os.CopyFS(lost, os.DirFS(root)); err != nil {
				t.Fatal(err)
			}
			os.RemoveAll(filepath.Join(lost, DirName, dir))
			c := Load(lost)
			changed := false
			for id, st := range whole {
				changed = changed || !reflect.DeepEqual(c.Status(id), st)
			}
			if changed && !slices.Contains(statusKinds, k) {
				t.Errorf("losing the %s changes a decision's Status, but statusKinds leaves them out", dir)
			}
		})
	}
}
