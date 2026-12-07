package corpus

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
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
// another, to a directory of it or to its root, it is in both, under its
// spellings in each; through a link to a directory in no repository, it is
// in the one holding the link. A file not created
// yet, under directories not created yet, is in the repository above it; a
// path through a file, which the system refuses, is in it as written, with
// an error.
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
	os.Symlink(b, filepath.Join(a, "whole"))
	ext, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.Symlink(ext, filepath.Join(a, "ext"))
	cases := []struct {
		path    string
		want    []Place
		refused bool
	}{
		{filepath.Join(a, "vendor", "x.go"), []Place{{a, []string{"vendor/x.go"}}, {b, []string{"src/x.go"}}}, false},
		{filepath.Join(a, "whole", "src", "x.go"), []Place{{a, []string{"whole/src/x.go"}}, {b, []string{"src/x.go"}}}, false},
		{filepath.Join(a, "ext", "x.go"), []Place{{a, []string{"ext/x.go"}}}, false},
		{filepath.Join(a, "new", "dir", "x.go"), []Place{{a, []string{"new/dir/x.go"}}}, false},
		{filepath.Join(a, "file", "x.go"), []Place{{a, []string{"file/x.go"}}}, true},
		{filepath.Join(t.TempDir(), "x.go"), nil, false},
	}
	for _, c := range cases {
		got, err := new(Names).Places(c.path)
		if (err != nil) != c.refused || !slices.EqualFunc(got, c.want, func(p, q Place) bool { return p.Root == q.Root && slices.Equal(p.Rels, q.Rels) }) {
			t.Errorf("%s: got %v %v, want %v", c.path, got, err, c.want)
		}
	}
}

// The spellings found for a file not yet created are those of the file
// that writing through the path creates, whatever links and .. it goes
// through: each reaches that file, and the name the file system lists it
// under is one of them. A path the system refuses, as one through a file,
// is an error. The file system, not the string, says where a path leads.
// The paths are the reviewed cases and random ones over links whose
// targets climb with .. from where they lead, and over files.
func TestSpellingsReachTheFileWritingCreates(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "src", "deep"), 0o755)
	os.WriteFile(filepath.Join(root, "plain.txt"), nil, 0o644)
	links := map[string]string{
		"jump":        "src/deep",
		"alias.java":  "jump/../New.java",
		"abs.java":    root + "/jump/../Abs.java",
		"chain.java":  "alias2.java",
		"alias2.java": "jump/../../Chain.java",
		"up":          "src/deep/..",
		"flink":       "plain.txt",
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Skip(err)
		}
	}
	paths := []string{"alias.java", "abs.java", "chain.java", "jump/../Written.java", "up/deep/../W2.java", "jump/./../../W3.java",
		"plain.txt/../F1.java", "flink/../F2.java", "plain.txt/F3.java"}
	words := []string{"jump", "up", "src", "deep", "..", ".", "jump/..", "up/..", "plain.txt", "flink"}
	rnd := rand.New(rand.NewPCG(1, 2))
	for i := range 300 {
		var p []string
		for range 1 + rnd.IntN(4) {
			p = append(p, words[rnd.IntN(len(words))])
		}
		paths = append(paths, strings.Join(append(p, fmt.Sprintf("R%d.java", i)), "/"))
	}
	created, refused := 0, 0
	for _, rel := range paths {
		path := root + string(filepath.Separator) + filepath.FromSlash(rel)
		rels, err := new(Names).RelPaths(root, path)
		before := files(root)
		if werr := os.WriteFile(path, nil, 0o644); werr != nil {
			// Windows reports a missing directory as ENOTDIR too, so only
			// elsewhere does it say that the path goes through a file.
			if runtime.GOOS != "windows" && errors.Is(werr, syscall.ENOTDIR) {
				refused++
				if err == nil {
					t.Errorf("%s: the system refuses it (%v), but it was spelled %q", rel, werr, rels)
				}
			}
			continue // nothing can be created there
		}
		created++
		if err != nil {
			t.Errorf("%s: %v", rel, err)
		}
		file, _ := os.Stat(path)
		for _, r := range rels {
			fi, serr := os.Stat(filepath.Join(root, filepath.FromSlash(r)))
			if serr != nil || !os.SameFile(fi, file) {
				t.Errorf("%s: spelling %s does not reach the file created", rel, r)
			}
		}
		for _, f := range files(root) {
			if slices.Contains(before, f) {
				continue
			}
			listed, _ := filepath.Rel(root, f)
			if !slices.Contains(rels, filepath.ToSlash(listed)) {
				t.Errorf("%s: created as %s, not among its spellings %q", rel, listed, rels)
			}
		}
	}
	if created < len(paths)/4 || runtime.GOOS != "windows" && refused == 0 {
		t.Errorf("of %d paths, %d could be written and %d were refused", len(paths), created, refused)
	}
}

// files lists the regular files under root, following no link.
func files(root string) []string {
	var out []string
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// A path goes only through directories, as the system takes it: a .. after
// a directory, or a link to one, leaves the directory reached; after a
// file, a link to one, a name that is not there, or a directory that
// cannot be searched, the path names nothing. Windows takes .. by the name
// before it, and is left out.
func TestAPathGoesOnlyThroughDirectories(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows takes .. by the name before it")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "dir", "sub"), 0o755)
	os.WriteFile(filepath.Join(root, "file"), nil, 0o644)
	os.Symlink(filepath.Join(root, "dir", "sub"), filepath.Join(root, "dlink"))
	os.Symlink(filepath.Join(root, "file"), filepath.Join(root, "flink"))
	os.Mkdir(filepath.Join(root, "blocked"), 0o755)
	if os.Geteuid() != 0 {
		// A directory that cannot be searched cannot be left by .. either.
		os.Chmod(filepath.Join(root, "blocked"), 0)
		t.Cleanup(func() { os.Chmod(filepath.Join(root, "blocked"), 0o755) })
	}
	for p, want := range map[string]string{
		"blocked/../target": map[bool]string{true: filepath.Join(root, "target")}[os.Geteuid() == 0],
		"dir/../target":     filepath.Join(root, "target"),
		"dlink/../target":   filepath.Join(root, "dir", "target"),
		"file/../target":    "",
		"flink/../target":   "",
		"missing/../target": "",
	} {
		got, err := resolve(root + "/" + p)
		if (err == nil) != (want != "") || err == nil && got != want {
			t.Errorf("%s: got %q, %v; want %q", p, got, err, want)
		}
	}
}

// A name Git reports is spelled following no link: a directory of the
// tree that a link replaced is not looked into, since the file behind the
// link is not the one Git names, even where the file system folds case.
func TestGitNamesAreNotSpelledThroughALink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ext := t.TempDir()
	os.WriteFile(filepath.Join(ext, "old.java"), nil, 0o644)
	if err := os.Symlink(ext, filepath.Join(root, "src")); err != nil {
		t.Skip(err)
	}
	if _, err := os.Lstat(filepath.Join(ext, "OLD.java")); err != nil && os.Getenv("CHRONICLR_CASEFOLD") != "" {
		t.Fatal(err)
	}
	if got, err := new(Names).Stored(root, "src/OLD.java"); err != nil || got != "src/OLD.java" {
		t.Errorf("got %q, %v; want src/OLD.java", got, err)
	}
}

// A path is in the corpus holding each link it goes through, however many
// repositories they lead through, and in the corpus of the directory it
// reached when it cannot be resolved further: what was found before a
// failure holds. A directory that cannot be searched may hold a corpus,
// which IsRoot takes it to, so that loading reports its records as
// unreadable rather than taking the one above for the nearest.
func TestPlacesAreEveryRepositoryOnTheWay(t *testing.T) {
	t.Parallel()
	var roots [3]string
	for i := range roots {
		r, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Join(r, DirName), 0o755)
		os.MkdirAll(filepath.Join(r, "src", "blocked"), 0o755)
		roots[i] = r
	}
	a, b, c := roots[0], roots[1], roots[2]
	if err := os.Symlink(b, filepath.Join(a, "vendor")); err != nil {
		t.Skip(err)
	}
	os.Symlink(c, filepath.Join(b, "shared"))
	got, err := new(Names).Places(filepath.Join(a, "vendor", "shared", "src", "x.go"))
	want := []Place{{a, []string{"vendor/shared/src/x.go"}}, {b, []string{"shared/src/x.go"}}, {c, []string{"src/x.go"}}}
	if err != nil || !slices.EqualFunc(got, want, func(p, q Place) bool { return p.Root == q.Root && slices.Equal(p.Rels, q.Rels) }) {
		t.Errorf("through two links: got %v %v, want %v", got, err, want)
	}
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return // permissions do not keep a directory from being searched
	}
	blocked := filepath.Join(b, "src", "blocked")
	os.Chmod(blocked, 0)
	t.Cleanup(func() { os.Chmod(blocked, 0o755) })
	got, err = new(Names).Places(filepath.Join(a, "vendor", "src", "blocked", "x.go"))
	roots2 := func(ps []Place) (out []string) {
		for _, p := range ps {
			out = append(out, p.Root)
		}
		return out
	}
	if err == nil || !slices.Equal(roots2(got), []string{a, blocked}) {
		t.Errorf("past a link, unresolved: got %v %v, want places in %s and %s, with an error", got, err, a, blocked)
	}
}

// The corpus of a working directory is the one the system finds going up
// from where the directory is, whatever names lead there: the oracle asks
// the system itself, which takes each .. after the directory reached, for
// the nearest of dir, dir/.., dir/../.. that holds .chroniclr. The
// directories are reached through links into the same repository, into
// another one, to a root and out of every repository.
func TestTheCorpusOfADirectoryIsFoundWhereItIs(t *testing.T) {
	t.Parallel()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dirs := []string{"a", "a/x", "a/x/y", "b", "b/x", "b/x/y", "out", "out/x"}
	for _, d := range dirs {
		os.MkdirAll(filepath.Join(base, d), 0o755)
	}
	os.Mkdir(filepath.Join(base, "a", DirName), 0o755)
	os.Mkdir(filepath.Join(base, "b", DirName), 0o755)
	links := map[string]string{"a/x/l1": "../../b/x", "a/l2": "../b", "b/x/l3": "../../a/x/y", "out/l4": "../a/x", "a/x/y/l5": "../../../out/x"}
	for l, target := range links {
		if err := os.Symlink(filepath.FromSlash(target), filepath.Join(base, filepath.FromSlash(l))); err != nil {
			t.Skip(err)
		}
	}
	names := []string{"x", "y", "l1", "l2", "l3", "l4", "l5", ".."}
	rnd := rand.New(rand.NewPCG(3, 4))
	for range 300 {
		p := filepath.Join(base, []string{"a", "b", "out"}[rnd.IntN(3)])
		for range 1 + rnd.IntN(5) {
			p += string(filepath.Separator) + names[rnd.IntN(len(names))]
		}
		here, err := os.Stat(p)
		if err != nil || !here.IsDir() {
			continue
		}
		// Paths are joined by hand: filepath.Join cleans, taking .. by
		// the name before it.
		sep := string(filepath.Separator)
		var want os.FileInfo
		above := mustStatDir(t, filepath.Dir(base))
		for up := p; ; up += sep + ".." {
			at, err := os.Stat(up)
			if err != nil || os.SameFile(at, above) {
				break
			}
			if _, err := os.Lstat(up + sep + DirName); err == nil {
				want = at
				break
			}
		}
		got, err := FindRoot(p)
		switch {
		case want == nil:
			if !errors.Is(err, ErrNoCorpus) && strings.HasPrefix(got, base+sep) {
				t.Errorf("%s: got %s %v, want none", p, got, err)
			}
		case err != nil:
			t.Errorf("%s: %v", p, err)
		default:
			if fi, serr := os.Stat(got); serr != nil || !os.SameFile(fi, want) {
				t.Errorf("%s: got %s, which is not the directory the system finds", p, got)
			}
		}
	}
}

func mustStatDir(t *testing.T, p string) os.FileInfo {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

// Where a directory cannot be resolved, where it is is not known: finding
// its repository fails rather than take one above it.
func TestARepositoryIsNotFoundFromADirectoryThatCannotBeResolved(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("permissions do not keep a directory from being searched")
	}
	root, _ := filepath.EvalSymlinks(t.TempDir())
	os.MkdirAll(filepath.Join(root, DirName), 0o755)
	inner := filepath.Join(root, "a", "b")
	os.MkdirAll(filepath.Join(inner, DirName), 0o755)
	a := filepath.Join(root, "a")
	os.Chmod(a, 0o600)
	t.Cleanup(func() { os.Chmod(a, 0o755) })
	if got, err := FindRoot(inner); err == nil {
		t.Errorf("got %s and no error", got)
	}
}
