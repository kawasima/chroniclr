// Package corpustest writes records for tests. It checks a record as
// corpus.Create does, but writes it plainly: a test needs the file, not
// the durability Create pays for with a sync on every record.
package corpustest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
)

// Write writes rec as the record id in the corpus at root.
func Write(t testing.TB, root, id string, rec corpus.Record) {
	t.Helper()
	k, ok := decision.ParseID(id)
	if !ok {
		t.Fatalf("invalid id %q", id)
	}
	data, err := corpus.EncodeYAML(rec)
	if err != nil {
		t.Fatal(err)
	}
	g, err := corpus.ParseYAML(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := corpus.DecodeRecord(k, g, newRecord(k)); err != nil {
		t.Fatalf("%s: %v", id, err)
	}
	dir := filepath.Join(root, corpus.DirName, corpus.KindDir(k))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func newRecord(k decision.Kind) corpus.Record {
	switch k {
	case decision.KindQuestion:
		return &decision.Question{}
	case decision.KindWithdrawal:
		return &decision.Withdrawal{}
	case decision.KindAnnotation:
		return &decision.Annotation{}
	case decision.KindReframing:
		return &decision.Reframing{}
	}
	return &decision.Decision{}
}
