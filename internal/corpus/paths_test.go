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
	if _, err := RelPaths(root, p); !errors.Is(err, errManyNames) {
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
	if _, err := RelPaths(root, filepath.Join(dir, "a.go")); err == nil {
		t.Error("no error")
	}
	// A file to be created there is not known by its stored name either,
	// but nothing is: it keeps the name written.
	if got := relPaths(t, root, filepath.Join(dir, "new.go")); !slices.Contains(got, "src/new.go") {
		t.Errorf("got %v", got)
	}
}
