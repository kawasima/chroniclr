package query

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
)

// Matches come stronger force first, then by ID: the hook requires reading
// them in this order (render.MaxRequired).
func TestResolveOrdersByForceThenID(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, corpus.DirName), 0o755)
	// IDs run against force order, so sorting by ID alone fails.
	for _, d := range []struct {
		id, question string
		force        decision.Force
	}{
		{"D-0000000000A1", "", decision.ForcePrecedent},
		{"D-0000000000A2", "", decision.ForcePrecedent},
		{"D-0000000000B1", "Q-0000000000Q1", decision.ForcePreferred},
		{"D-0000000000C1", "Q-0000000000Q2", decision.ForceRequired},
	} {
		if d.question != "" {
			mustCreate(t, root, d.question, &decision.Question{ID: d.question, Text: "q", Recorded: rec})
		}
		r := newDecision(d.id, "s")
		r.Question, r.Force = d.question, d.force
		mustCreate(t, root, r.ID, r)
	}
	c, err := corpus.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range Resolve(c, "src/a.go").Matches {
		got = append(got, m.Decision.ID)
	}
	want := []string{"D-0000000000C1", "D-0000000000B1", "D-0000000000A1", "D-0000000000A2"}
	if !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
}
