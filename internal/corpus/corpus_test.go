package corpus

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
)

func newRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, DirName), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func sampleDecision(id string, include ...string) *decision.Decision {
	return &decision.Decision{
		ID: id, Statement: "statement of " + id, Force: decision.ForcePrecedent,
		Scope:    decision.Scope{Include: include},
		Recorded: decision.Recorded{At: "2026-12-05T00:00:00Z", By: "human"},
	}
}

func TestCreateNeverOverwrites(t *testing.T) {
	root := newRoot(t)
	first := sampleDecision("D-7K3F9Q2M8X4C", "a/**")
	path, err := Create(root, first.ID, first)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	second := sampleDecision("D-7K3F9Q2M8X4C", "b/**")
	if _, err := Create(root, second.ID, second); !errors.Is(err, ErrExists) {
		t.Fatalf("expected ErrExists, got %v", err)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("existing record was modified")
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatalf("temporary files left behind: %v", entries)
	}
}

func TestLoadIsIndependentOfCreationOrder(t *testing.T) {
	ids := []string{"D-0000000000A1", "D-0000000000B2", "D-0000000000C3"}
	load := func(order []int) *Corpus {
		root := newRoot(t)
		for _, i := range order {
			if _, err := Create(root, ids[i], sampleDecision(ids[i], "src/**")); err != nil {
				t.Fatal(err)
			}
		}
		c, err := Load(root)
		if err != nil {
			t.Fatal(err)
		}
		c.Root = ""
		return c
	}
	a, b := load([]int{0, 1, 2}), load([]int{2, 0, 1})
	if !reflect.DeepEqual(a, b) {
		t.Fatal("corpus depends on creation order")
	}
}

func TestLoadKeepsGoingPastBrokenFiles(t *testing.T) {
	root := newRoot(t)
	good := sampleDecision("D-0000000000A1", "src/**")
	if _, err := Create(root, good.ID, good); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, DirName, "decisions")
	os.WriteFile(filepath.Join(dir, "D-0000000000B2.yaml"), []byte("id: [unclosed\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "D-0000000000C3.yaml"), []byte("id: D-0000000000A1\nstatement: x\n"), 0o644)
	c, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Decisions[good.ID]; !ok || len(c.Decisions) != 1 {
		t.Fatalf("good decision not loaded alone: %v", c.Decisions)
	}
	if len(c.Problems) != 2 {
		t.Fatalf("expected 2 problems, got %v", c.Problems)
	}
}

func TestMatchScope(t *testing.T) {
	s := decision.Scope{Include: []string{"src/**"}, Exclude: []string{"src/internal/**"}}
	cases := map[string]bool{
		"src/a.go": true, "src/x/y/z.go": true, "src/internal/a.go": false, "test/a.go": false, "srcx/a.go": false,
	}
	for rel, want := range cases {
		if _, got := MatchScope(s, rel); got != want {
			t.Errorf("MatchScope(%q) = %v, want %v", rel, got, want)
		}
	}
}

func TestRelPath(t *testing.T) {
	root := newRoot(t)
	os.MkdirAll(filepath.Join(root, "src"), 0o755)
	if rel, ok := RelPath(root, filepath.Join(root, "src", "new.go")); !ok || rel != "src/new.go" {
		t.Fatalf("got %q %v", rel, ok)
	}
	if _, ok := RelPath(root, filepath.Join(filepath.Dir(root), "elsewhere.go")); ok {
		t.Fatal("path outside root accepted")
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Join(root, "src"), link); err != nil {
		t.Skip(err)
	}
	if rel, ok := RelPath(root, filepath.Join(link, "a.go")); !ok || rel != "src/a.go" {
		t.Fatalf("symlinked path: got %q %v", rel, ok)
	}
}

func TestFindRoot(t *testing.T) {
	root := newRoot(t)
	deep := filepath.Join(root, "a", "b")
	os.MkdirAll(deep, 0o755)
	got, err := FindRoot(deep)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(root)
	gotR, _ := filepath.EvalSymlinks(got)
	if gotR != want {
		t.Fatalf("FindRoot = %s, want %s", got, root)
	}
	if _, err := FindRoot(t.TempDir()); !errors.Is(err, ErrNoCorpus) {
		t.Fatalf("expected ErrNoCorpus, got %v", err)
	}
}

func TestValidateFindsDanglingReferencesAndCycles(t *testing.T) {
	root := newRoot(t)
	a := sampleDecision("D-0000000000A1", "src/**")
	b := sampleDecision("D-0000000000B2", "src/**")
	a.Relations = []decision.Relation{{Type: "based_on", Target: b.ID}}
	b.Relations = []decision.Relation{{Type: "refines", Target: a.ID}}
	b.Question = "Q-0000000000Q1"
	Create(root, a.ID, a)
	Create(root, b.ID, b)
	c, _ := Load(root)
	var msgs []string
	for _, p := range c.Validate() {
		msgs = append(msgs, p.Err.Error())
	}
	joined := strings.Join(msgs, "\n")
	for _, want := range []string{"question Q-0000000000Q1 does not exist", "cycle"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
}
