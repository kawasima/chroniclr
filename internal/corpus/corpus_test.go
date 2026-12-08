package corpus

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
)

var rec = decision.Recorded{At: "2026-12-05T00:00:00Z", By: "human"}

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
		ID: id, Statement: "statement of " + id, Rationale: "because", RecordedForce: decision.ForcePrecedent,
		Scope:          decision.Scope{Include: include},
		ReconsiderWhen: []decision.Reconsideration{{Text: "when it no longer helps"}},
		Recorded:       rec,
	}
}

// mustCreate writes r as a fixture. It checks r as Create does but skips
// Create's sync, which no test of a fixture needs; Create has tests of its own.
func mustCreate(t *testing.T, root string, r Record) {
	t.Helper()
	g, err := ToGeneric(r)
	if err != nil {
		t.Fatal(err)
	}
	id := g.(map[string]any)["id"].(string)
	k, ok := decision.ParseID(id)
	if !ok {
		t.Fatalf("invalid id %q", id)
	}
	data, err := EncodeYAML(r)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseYAML(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := DecodeRecord(k, back, newRecord(k)); err != nil {
		t.Fatalf("%s: %v", id, err)
	}
	dir := filepath.Join(root, DirName, KindDir(k))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func codes(ds []Diagnostic) []string {
	var out []string
	for _, d := range ds {
		out = append(out, d.Code)
	}
	return out
}

func TestCreateNeverOverwrites(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	first := sampleDecision("D-7K3F9Q2M8X4C", "a/**")
	path, err := Create(root, first.ID, first)
	if err != nil {
		t.Fatal(err)
	}
	// A record gets the permissions any new file of the repository gets.
	plain := filepath.Join(t.TempDir(), "plain")
	os.WriteFile(plain, nil, 0o666)
	if got, want := stat(t, path).Mode().Perm(), stat(t, plain).Mode().Perm(); got != want {
		t.Errorf("record created %v, a new file %v", got, want)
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

func stat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

func TestCreateRefusesWhatLoadWouldReject(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	noReason := sampleDecision("D-0000000000A1", "src/**")
	noReason.ReconsiderWhen = nil
	binding := sampleDecision("D-0000000000B2", "src/**")
	binding.RecordedForce = decision.ForceRequired // without a question
	for _, d := range []*decision.Decision{noReason, binding} {
		if _, err := Create(root, d.ID, d); err == nil {
			t.Errorf("%s written", d.ID)
		}
	}
	if c := Load(root); len(c.Decisions)+len(c.Diagnostics) != 0 {
		t.Fatalf("files were left: %v %v", c.Decisions, c.Diagnostics)
	}
}

func TestLoadIsIndependentOfCreationOrder(t *testing.T) {
	t.Parallel()
	ids := []string{"D-0000000000A1", "D-0000000000B2", "D-0000000000C3"}
	load := func(order []int) *Corpus {
		root := newRoot(t)
		for _, i := range order {
			d := sampleDecision(ids[i], "src/**")
			if i == 0 {
				d.Relations = []decision.Relation{{Type: "conflicts_with", Target: ids[1]}}
			}
			mustCreate(t, root, d)
		}
		c := Load(root)
		c.Root = ""
		for i := range c.Diagnostics {
			c.Diagnostics[i].Path = filepath.Base(c.Diagnostics[i].Path)
		}
		return c
	}
	a, b := load([]int{0, 1, 2}), load([]int{2, 0, 1})
	if !reflect.DeepEqual(a, b) {
		t.Fatal("corpus depends on creation order")
	}
}

func TestLoadKeepsGoingPastBrokenFiles(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	good := sampleDecision("D-0000000000A1", "src/**")
	mustCreate(t, root, good)
	dir := filepath.Join(root, DirName, "decisions")
	os.WriteFile(filepath.Join(dir, "D-0000000000B2.yaml"), []byte("id: [unclosed\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "D-0000000000C3.yaml"), []byte("id: D-0000000000A1\nstatement: x\n"), 0o644)
	c := Load(root)
	if _, ok := c.Decisions[good.ID]; !ok || len(c.Decisions) != 1 {
		t.Fatalf("good decision not loaded alone: %v", c.Decisions)
	}
	if got := codes(c.Errors()); !slices.Equal(got, []string{"unreadable", "unreadable"}) {
		t.Fatalf("expected 2 unreadable files, got %v", c.Diagnostics)
	}
}

func TestAFileWhereRecordsBelongIsAnUnreadableKind(t *testing.T) {
	t.Parallel()
	// Windows reports a file read as a directory as missing, which read as
	// a corpus with no records of that kind. The kind is unknown instead,
	// as a file that cannot be read is, and the rest loads.
	root := newRoot(t)
	os.WriteFile(filepath.Join(root, DirName, "withdrawals"), []byte("x"), 0o644)
	c := Load(root)
	if u := c.Unreadable(decision.KindWithdrawal); len(u) != 1 || !strings.Contains(u[0].Message, ".chroniclr/withdrawals could not be read") {
		t.Errorf("unreadable withdrawals: %+v", u)
	}
	// Any ID may be among decisions that could not be listed.
	root = newRoot(t)
	os.WriteFile(filepath.Join(root, DirName, "decisions"), []byte("x"), 0o644)
	c = Load(root)
	if _, err := c.Lookup("D-00"); err == nil || !strings.Contains(err.Error(), "may exist but could not be read") {
		t.Errorf("Lookup among unlisted decisions: %v", err)
	}
}

func TestMatchScope(t *testing.T) {
	t.Parallel()
	s := decision.Scope{Include: []string{"src/**"}, Exclude: []string{"src/internal/**"}}
	cases := map[string]bool{
		"src/a.go": true, "src/x/y/z.go": true, "src/internal/a.go": false, "test/a.go": false, "srcx/a.go": false,
	}
	for rel, want := range cases {
		if _, got := MatchScope(s, rel); got != want {
			t.Errorf("MatchScope(%q) = %v, want %v", rel, got, want)
		}
	}
	// The spellings of one file are one file: an exclusion that matches
	// any of them, such as the file's name as stored on a case-insensitive
	// file system, leaves it out.
	if _, got := MatchScope(s, "src/INTERNAL/a.go", "src/internal/a.go"); got {
		t.Error("excluded by one spelling, included by another")
	}
	// An escaped character of the syntax is that character.
	if _, got := MatchScope(decision.Scope{Include: []string{`app/\[id\]/page.tsx`}}, "app/[id]/page.tsx"); !got {
		t.Error("an escaped bracket does not name itself")
	}
}

// relPaths is RelPaths, failing the test on an error.
func relPaths(t *testing.T, root, path string) []string {
	t.Helper()
	rels, err := new(Names).RelPaths(root, path)
	if err != nil {
		t.Fatalf("RelPaths(%s): %v", path, err)
	}
	return rels
}

func TestRelPathsKeepsWrittenAndResolvedForms(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	os.MkdirAll(filepath.Join(root, "src"), 0o755)
	if got := relPaths(t, root, filepath.Join(root, "src", "new.go")); !slices.Contains(got, "src/new.go") {
		t.Fatalf("got %v", got)
	}
	if got := relPaths(t, root, filepath.Join(filepath.Dir(root), "elsewhere.go")); len(got) != 0 {
		t.Fatalf("path outside root accepted: %v", got)
	}
	outside := t.TempDir()
	// A path outside the repository that resolves into it.
	in := filepath.Join(outside, "in")
	if err := os.Symlink(filepath.Join(root, "src"), in); err != nil {
		t.Skip(err)
	}
	if got := relPaths(t, root, filepath.Join(in, "a.go")); !slices.Contains(got, "src/a.go") {
		t.Fatalf("symlink into the repository: got %v", got)
	}
	// A repository path that is a symlink to a file outside it.
	os.WriteFile(filepath.Join(outside, "real.go"), nil, 0o644)
	os.Symlink(filepath.Join(outside, "real.go"), filepath.Join(root, "src", "link.go"))
	if got := relPaths(t, root, filepath.Join(root, "src", "link.go")); !slices.Contains(got, "src/link.go") {
		t.Fatalf("symlink out of the repository: got %v", got)
	}
}

func TestFindRoot(t *testing.T) {
	t.Parallel()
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
	// A .chroniclr that is there but is no directory is a corpus whose
	// records cannot be read, not a directory without one.
	broken := t.TempDir()
	os.WriteFile(filepath.Join(broken, DirName), nil, 0o644)
	if got, err := FindRoot(broken); err != nil || !SameDir(got, broken) {
		t.Fatalf("FindRoot = %q, %v", got, err)
	}
	if c := Load(broken); len(c.Errors()) == 0 {
		t.Fatal("a corpus whose directory is a file loads without a problem")
	}
}

func TestLookupRejectsEmptyAndBarePrefixes(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	mustCreate(t, root, sampleDecision("D-0000000000A1", "src/**"))
	c := Load(root)
	for _, ref := range []string{"", " ", "D-", "D", "d-0"} {
		if _, err := c.Lookup(ref); err == nil {
			t.Errorf("Lookup(%q) resolved", ref)
		}
	}
	if d, err := c.Lookup("d-00"); err != nil || d.ID != "D-0000000000A1" {
		t.Errorf("Lookup(d-00) = %v, %v", d, err)
	}
}

func hasDiagnostic(ds []Diagnostic, code, text string) bool {
	for _, d := range ds {
		if d.Code == code && strings.Contains(d.Message, text) {
			return true
		}
	}
	return false
}

// On a case-insensitive file system a path spelled in another case opens
// the same file; it must fall under the same scopes.
func TestRelPathsSeeTheStoredCase(t *testing.T) {
	t.Parallel()
	root := newRoot(t)
	os.MkdirAll(filepath.Join(root, "src", "ast"), 0o755)
	os.WriteFile(filepath.Join(root, "src", "ast", "X.java"), nil, 0o644)
	other := insensitive(t, root, filepath.Join("SRC", "Ast", "X.java"))
	// The root spelled otherwise meets it at the directory it is: the
	// directory above the root, which is where the file system folds case
	// when only part of it does.
	for _, p := range []string{other, filepath.Join(root, "SRC", "Ast", "New.java"), filepath.Join(filepath.Dir(filepath.Dir(root)), strings.ToUpper(filepath.Base(filepath.Dir(root))), filepath.Base(root), "src", "ast", "X.java")} {
		rels := relPaths(t, root, p)
		want := "src/ast/" + filepath.Base(p)
		if !slices.Contains(rels, want) {
			t.Errorf("%s: %v, want %s among them", p, rels, want)
		}
	}
}
