package corpus

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
)

// Patterns and paths are compared in NFC, whichever form each is written
// in; case and compatibility forms are not folded.
func TestMatchScopeIsCanonicallyEquivalent(t *testing.T) {
	t.Parallel()
	const nfc, nfd = "café", "café"
	cases := []struct {
		include, exclude, rel string
		want                  bool
	}{
		{nfc + "/**", "", nfd + "/a.go", true},
		{nfd + "/**", "", nfc + "/a.go", true},
		{"**", nfd + "/**", nfc + "/a.go", false},
		{"caf?/**", "", nfd + "/a.go", true},
		{nfc + "/x/**", "", nfd + "/", true},      // a directory that cannot be listed
		{"**", nfc + "/**", nfd + "/x/", false},   // all of it excluded
		{"src/ast/**", "", "src/AST/a.go", false}, // case is the file system's to fold
		{"src/A/**", "", "src/Ａ/a.go", false},     // a fullwidth A is another letter
	}
	for _, c := range cases {
		s := decision.Scope{Include: []string{c.include}}
		if c.exclude != "" {
			s.Exclude = []string{c.exclude}
		}
		if _, got := MatchScope(s, c.rel); got != c.want {
			t.Errorf("include %q exclude %q, %q: %v, want %v", c.include, c.exclude, c.rel, got, c.want)
		}
	}
	// What matched is the pattern as the record writes it.
	if p, _ := MatchScope(decision.Scope{Include: []string{nfd + "/**"}}, nfc+"/a.go"); p != nfd+"/**" {
		t.Errorf("matched by %q, want the pattern as written", p)
	}
}

// insensitive skips the test unless the directory dir opens name under
// another spelling, and returns that path. CI sets CHRONICLR_CASEFOLD where
// the temporary directory folds case and normalization, and a skip there
// would hide what it runs for.
func insensitive(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if _, err := os.Lstat(p); err != nil {
		if os.Getenv("CHRONICLR_CASEFOLD") != "" {
			t.Fatalf("%s does not open %s: %v", dir, name, err)
		}
		t.Skipf("%s does not open %s: %v", dir, name, err)
	}
	return p
}

// A name that reaches a file stored under another one is the stored name,
// found in the directory, on any file system that ignores the difference.
func TestRelPathsFindTheStoredNameOfANormalizedName(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, "src"), 0o755)
	os.WriteFile(filepath.Join(root, "src", "café.go"), nil, 0o644)
	p := insensitive(t, filepath.Join(root, "src"), "café.go")
	if got := relPaths(t, root, p); !slices.Contains(got, "src/café.go") {
		t.Errorf("got %v, want the stored name among them", got)
	}
}

// Hard links are one file under two names: the name written is the entry
// when the directory holds it, and another spelling of it names neither.
func TestRelPathsDoNotGuessAmongHardLinks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	a := filepath.Join(root, "a.txt")
	os.WriteFile(a, nil, 0o644)
	if err := os.Link(a, filepath.Join(root, "b.txt")); err != nil {
		t.Skip(err)
	}
	if got := relPaths(t, root, a); !slices.Equal(got, []string{"a.txt"}) {
		t.Errorf("got %v, want only a.txt", got)
	}
	p := insensitive(t, root, "A.txt")
	if _, err := new(Names).RelPaths(root, p); !errors.Is(err, errManyNames) {
		t.Errorf("RelPaths(A.txt) = %v, want it to say the stored name is not known", err)
	}
}

// A directory that can be searched but not listed leaves the stored names
// in it unknown, which is not the same as there being none.
func TestRelPathsReportADirectoryThatCannotBeListed(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a directory from being listed")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "src")
	os.Mkdir(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "a.go"), nil, 0o644)
	os.Chmod(dir, 0o311)
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	if _, err := new(Names).RelPaths(root, filepath.Join(dir, "a.go")); err == nil {
		t.Error("no error")
	}
	// A file to be created there is not known by its stored name either,
	// but nothing is: it keeps the name written.
	if got := relPaths(t, root, filepath.Join(dir, "new.go")); !slices.Contains(got, "src/new.go") {
		t.Errorf("got %v", got)
	}
}

// A link whose target is not there yet is followed to where writing through
// it creates the file: the target's scopes hold the file, whether the link
// is the file or a directory on the way, its target relative or absolute.
func TestRelPathsFollowALinkToAFileNotYetCreated(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	outside := t.TempDir()
	os.MkdirAll(filepath.Join(root, "src", "ast"), 0o755)
	link := func(target, name string) string {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.Symlink(target, p); err != nil {
			t.Skip(err)
		}
		return p
	}
	cases := []struct {
		path string
		want []string
	}{
		{link(filepath.Join("src", "ast", "New.java"), "alias.java"), []string{"alias.java", "src/ast/New.java"}},
		{filepath.Join(link(filepath.Join(root, "src", "gen"), "gen"), "A.java"), []string{"gen/A.java", "src/gen/A.java"}},
		{link(filepath.Join(outside, "x.go"), "out.go"), []string{"out.go"}},
	}
	for _, c := range cases {
		if got := relPaths(t, root, c.path); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.path, got, c.want)
		}
	}
	loop := link("loop", "loop")
	if _, err := new(Names).RelPaths(root, filepath.Join(loop, "a.go")); err == nil {
		t.Error("a loop of links: no error")
	}
}

// Case folding and links compose: a path written in another case through a
// link has four spellings, written and resolved, each as written and as
// stored.
func TestRelPathsComposeCaseAndLinks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "src", "ast"), 0o755)
	os.WriteFile(filepath.Join(root, "src", "ast", "Node.java"), nil, 0o644)
	if err := os.Symlink("src", filepath.Join(root, "compat")); err != nil {
		t.Skip(err)
	}
	p := insensitive(t, root, filepath.Join("COMPAT", "AST", "Node.java"))
	got := relPaths(t, root, p)
	// Windows resolves links to the stored names, so there the path
	// resolved as written is the one stored.
	all := []string{"COMPAT/AST/Node.java", "compat/ast/Node.java", "src/AST/Node.java", "src/ast/Node.java"}
	for _, r := range got {
		if !slices.Contains(all, r) {
			t.Errorf("%s is no spelling of the file", r)
		}
	}
	for _, r := range []string{"COMPAT/AST/Node.java", "compat/ast/Node.java", "src/ast/Node.java"} {
		if !slices.Contains(got, r) {
			t.Errorf("got %v, want %s among them", got, r)
		}
	}
}

// Two spellings of one directory are one canonical spelling.
func TestCanonicalIsOneSpellingOfADirectory(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "Repo")
	os.Mkdir(dir, 0o755)
	other := insensitive(t, filepath.Dir(dir), "rEPO")
	a, err1 := new(Names).Canonical(dir)
	b, err2 := new(Names).Canonical(other)
	if err1 != nil || err2 != nil || a != b || filepath.Base(a) != "Repo" {
		t.Errorf("Canonical: %q %v, %q %v", a, err1, b, err2)
	}
}

// Where case and normalization tell names apart, the names are files of
// their own: each is its own spelling, while scopes, compared in NFC, hold
// both names that differ only in normalization.
func TestNamesAFileSystemTellsApartStayApart(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	names := []string{"a.go", "A.go", "café.go", "café.go"}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(root, n), []byte(n), 0o644); err != nil {
			t.Skip(err)
		}
	}
	for _, n := range names {
		if b, _ := os.ReadFile(filepath.Join(root, n)); string(b) != n {
			t.Skip("the file system folds these names together")
		}
	}
	for _, n := range names {
		if got := relPaths(t, root, filepath.Join(root, n)); !slices.Equal(got, []string{n}) {
			t.Errorf("%q: got %q", n, got)
		}
	}
	s := decision.Scope{Include: []string{"café.go"}}
	for _, n := range names[2:] {
		if _, ok := MatchScope(s, n); !ok {
			t.Errorf("%q is not in the scope of its NFC name", n)
		}
	}
}

// A path is in every repository it reaches: through a link from one into
// another it is in both, under its spellings in each. A file not created
// yet, under directories not created yet, and a path through a file, which
// names nothing, are in the repository above them.
func TestPlacesAreEveryRepositoryAPathReaches(t *testing.T) {
	t.Parallel()
	var roots [2]string
	for i := range roots {
		r, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		os.Mkdir(filepath.Join(r, DirName), 0o755)
		roots[i] = r
	}
	a, b := roots[0], roots[1]
	os.Mkdir(filepath.Join(b, "src"), 0o755)
	os.WriteFile(filepath.Join(a, "file"), nil, 0o644)
	if err := os.Symlink(filepath.Join(b, "src"), filepath.Join(a, "vendor")); err != nil {
		t.Skip(err)
	}
	cases := []struct {
		path string
		want []Place
	}{
		{filepath.Join(a, "vendor", "x.go"), []Place{{a, []string{"vendor/x.go"}}, {b, []string{"src/x.go"}}}},
		{filepath.Join(a, "new", "dir", "x.go"), []Place{{a, []string{"new/dir/x.go"}}}},
		{filepath.Join(a, "file", "x.go"), []Place{{a, []string{"file/x.go"}}}},
		{filepath.Join(t.TempDir(), "x.go"), nil},
	}
	for _, c := range cases {
		got, err := new(Names).Places(c.path)
		if err != nil || !slices.EqualFunc(got, c.want, func(p, q Place) bool { return p.Root == q.Root && slices.Equal(p.Rels, q.Rels) }) {
			t.Errorf("%s: got %v %v, want %v", c.path, got, err, c.want)
		}
	}
}
