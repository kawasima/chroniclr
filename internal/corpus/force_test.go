package corpus

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The force a decision binds with is derived (Corpus.Force); the stored
// field is only the force it was recorded with. A read of the stored field
// anywhere else would decide by a force that leaves out raises, so each
// place that may read it is listed here with why, and any other fails.
func TestTheRecordedForceIsReadOnlyWhereItIsMeant(t *testing.T) {
	allowed := map[string]int{
		"internal/decision/decision.go": 1, // the field
		"internal/corpus/projection.go": 2, // Force and RaisedBy derive from it
		"internal/cli/lifecycle.go":     2, // a successor's own force, against its predecessors' derived ones
		"internal/render/markdown.go":   1, // "raised from" in the force line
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
