package boundary

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// every stands for every name of a package.
var every = []string{"*"}

// packages are the packages files of Chroniclr import, each with its names
// that open a file, read a directory or start a process, whatever name
// the package is imported under: every one, some, or none. A package not
// here fails the test, so that one imported is looked at before it is
// used. Methods of what was opened are not among them, nor functions
// taking an fs.FS: opening it, or making it (os.DirFS), was.
var packages = map[string][]string{
	"os":                               {"Open", "OpenFile", "OpenInRoot", "OpenRoot", "ReadFile", "ReadDir", "DirFS", "CopyFS", "Create", "CreateTemp", "WriteFile", "StartProcess"},
	"os/exec":                          every,
	"io/ioutil":                        every,
	"path/filepath":                    {"Walk", "WalkDir", "Glob"},
	"syscall":                          {"Open", "Openat", "Creat", "Exec", "ForkExec", "StartProcess", "CreateFile", "CreateProcess", "CreateProcessAsUser"},
	"golang.org/x/sys/unix":            {"Open", "Openat", "Openat2", "Creat", "Exec"},
	"golang.org/x/sys/windows":         {"Open", "CreateFile", "CreateProcess", "CreateProcessAsUser", "ShellExecute"},
	"github.com/bmatcuk/doublestar/v4": {"FilepathGlob"},
	"bufio":                            nil,
	"bytes":                            nil,
	"cmp":                              nil,
	"context":                          nil,
	"crypto/rand":                      nil,
	"crypto/sha256":                    nil,
	"embed":                            nil,
	"encoding/binary":                  nil,
	"encoding/hex":                     nil,
	"encoding/json":                    nil,
	"errors":                           nil,
	"flag":                             nil,
	"fmt":                              nil,
	"go.yaml.in/yaml/v4":               nil,
	"golang.org/x/text/unicode/norm":   nil,
	"hash/crc32":                       nil,
	"io":                               nil,
	"io/fs":                            nil,
	"maps":                             nil,
	"math/big":                         nil,
	"net/url":                          nil,
	"path":                             nil,
	"reflect":                          nil,
	"regexp":                           nil,
	"runtime":                          nil,
	"runtime/debug":                    nil,
	"slices":                           nil,
	"sort":                             nil,
	"strconv":                          nil,
	"strings":                          nil,
	"sync":                             nil,
	"sync/atomic":                      nil,
	"testing":                          nil,
	"time":                             nil,
	"unicode":                          nil,
	"unicode/utf8":                     nil,
	"unsafe":                           nil,
}

// module is the path of Chroniclr's own packages, which the test reads
// rather than lists.
const module = "github.com/kawasima/chroniclr"

// allowed are the functions, by file relative to the module's root and
// name, a method's after its receiver's type, that may use them, and why
// each may. A use outside any function is under the file's name alone.
var allowed = map[string]string{
	"internal/fsread/open_unix.go:open":             "opens a path of the tree without waiting",
	"internal/fsread/open_windows.go:open":          "opens a path of the tree, the link at it itself",
	"internal/fsread/open_windows.go:itself":        "opens a path of the tree, the reparse point at it itself",
	"internal/fsread/open_other.go:open":            "opens a path of the tree where no FIFO stands",
	"internal/worktree/meta_windows.go:describe":    "opens a path of the tree for its attributes alone, where no FIFO stands",
	"internal/gitcmd/gitcmd.go:Command":             "runs Git, bounded by its context",
	"internal/gitcmd/group_unix.go:group":           "puts Git in a process group of its own",
	"internal/gitcmd/group_other.go:group":          "leaves Git's process as it is",
	"internal/source/exec.go:Exec":                  "runs an adapter, bounded by its timeout",
	"internal/source/external.go:FindExternal":      "looks for an adapter's program on PATH, which runs nothing",
	"internal/filelock/filelock.go:acquire":         "opens and creates lock files in Chroniclr's own directories",
	"internal/filelock/filelock.go:write":           "creates a temporary file beside the file it replaces",
	"internal/session/state.go:Prune":               "lists the sessions' states, in Chroniclr's own directory",
	"internal/session/state.go:read":                "reads the session's state, in Chroniclr's own directory",
	"internal/session/state.go:events":              "reads the events of the session's contexts, in Chroniclr's own directory",
	"internal/sourcecache/cache.go:Store.Snapshots": "lists the cache of sources, in Chroniclr's own directory",
	"internal/sourcecache/cache.go:readJSON":        "reads the cache of sources, in Chroniclr's own directory",
	"internal/source/policy.go:LoadPolicy":          "reads the user's imports.yaml, in Chroniclr's own directory",
	"internal/claudecode/hooks.go:releaseNotice":    "reads the manifest of the plugin Claude Code loaded",
	"internal/corpus/create.go:Create":              "creates a new file in the corpus, which opens nothing already there",
	"internal/worktree/stored.go:copyIndex":         "copies the index into a temporary directory of its own",
	"internal/cli/commands.go:runInit":              "writes, never in a hook, into the directory it has just made",
	"internal/cli/commands.go:runRender":            "writes, never in a hook, the file the person names",
	"internal/corpustest/corpustest.go:Write":       "makes the corpora of tests",
	"internal/testenv/testenv.go:Git":               "makes the settings of tests",
}

// Design review of PR #27: no file of Chroniclr opens a file or starts a
// process itself, but in the functions allowed: a path of the working
// tree read elsewhere could wait on a FIFO, and a program started
// elsewhere would not be bounded. What the test holds is the direct use of
// the names listed, in every package imported, not what a function does
// with a file once open.
func TestOnlyTheBoundedPlacesOpenFilesOrStartProcesses(t *testing.T) {
	root := filepath.Join("..", "..")
	used := map[string]bool{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		r, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(r)
		if d.IsDir() {
			top, _, _ := strings.Cut(rel, "/")
			if rel != "." && (top != "internal" && top != "cmd" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, p := range unlisted(f) {
			t.Errorf("%s imports %s, which packages does not list: list the names in it that open files or start processes", rel, p)
		}
		for _, u := range uses(f, packages) {
			where := rel
			if u.fn != "" {
				where += ":" + u.fn
			}
			if _, ok := allowed[where]; ok {
				used[where] = true
				continue
			}
			t.Errorf("%s: %s in %s", fset.Position(u.pos), u.name, where)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, where := range slices.Sorted(maps.Keys(allowed)) {
		if !used[where] {
			t.Errorf("%s is allowed to open files or start processes and does not: take it off the list", where)
		}
	}
}

// cachedReaders are the functions that name corpus.LoadCached, called or
// passed as the loader of a command, by file and name as allowed is, and
// why each may: what it finds is the session's or the user's, and nobody
// else relies on it. validate and every write name corpus.Load, since
// others rely on what they find and build information does not record
// every input of a build. Each is where a command or a hook chooses how it
// loads, so a function not listed reaches the cache only through one that
// is.
var cachedReaders = map[string]string{
	"internal/claudecode/hooks.go:handler.corpus": "loads for the hooks, whose findings are the session's",
	"internal/cli/commands.go:runResolve":         "tells which decisions cover a path",
	"internal/cli/commands.go:runExplain":         "shows a decision",
	"internal/cli/commands.go:runChallenge":       "shows what a decision rests on",
	"internal/cli/commands.go:runRender":          "renders the corpus for reading",
	"internal/cli/sources.go:runSourcesPending":   "observes sources into the user's own source cache",
	"internal/cli/sources.go:runSourcesRead":      "reads a source",
}

// Only the functions listed name the loader of the record cache.
func TestOnlyTheListedFunctionsNameTheCachedLoader(t *testing.T) {
	root := filepath.Join("..", "..")
	cached := map[string][]string{module + "/internal/corpus": {"LoadCached"}}
	used := map[string]bool{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		r, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(r)
		if d.IsDir() {
			top, _, _ := strings.Cut(rel, "/")
			if rel != "." && (top != "internal" && top != "cmd" && top != "scripts" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		found := uses(f, cached)
		if strings.HasPrefix(rel, "internal/corpus/") {
			// Inside the package LoadCached is named bare.
			found = append(found, named(f, "LoadCached")...)
		}
		for _, u := range found {
			where := rel + ":" + u.fn
			if _, ok := cachedReaders[where]; ok {
				used[where] = true
				continue
			}
			t.Errorf("%s: %s in %s, which cachedReaders does not list", fset.Position(u.pos), u.name, where)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, where := range slices.Sorted(maps.Keys(cachedReaders)) {
		if !used[where] {
			t.Errorf("%s is listed as loading from the record cache and does not: take it off the list", where)
		}
	}
}

// named returns every use in f of the name of f's own package, called or
// not, as uses does for another package's, with the function it is in.
func named(f *ast.File, name string) []use {
	var out []use
	for _, decl := range f.Decls {
		fn := ""
		if d, ok := decl.(*ast.FuncDecl); ok {
			fn = d.Name.Name
			if d.Recv != nil && len(d.Recv.List) > 0 {
				fn = receiver(d.Recv.List[0].Type) + "." + fn
			}
		}
		var visit func(ast.Node) bool
		visit = func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncDecl:
				// Its name declares the function; only its body uses names.
				if x.Body != nil {
					ast.Inspect(x.Body, visit)
				}
				return false
			case *ast.SelectorExpr:
				// What is selected from something is not the package's name.
				ast.Inspect(x.X, visit)
				return false
			case *ast.Ident:
				if x.Name == name {
					out = append(out, use{x.Pos(), name, fn})
				}
			}
			return true
		}
		ast.Inspect(decl, visit)
	}
	return out
}

// unlisted returns the packages f imports that packages does not list, but
// Chroniclr's own.
func unlisted(f *ast.File) []string {
	var out []string
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if _, ok := packages[p]; !ok && p != module && !strings.HasPrefix(p, module+"/") {
			out = append(out, p)
		}
	}
	return out
}

// use is a use of a name of packages that opens, in the function fn.
type use struct {
	pos  token.Pos
	name string
	fn   string
}

// uses returns every use in f of a name of packages that opens, called or
// not, through the name its package is imported under, a dot import
// included, with the function it is in.
func uses(f *ast.File, packages map[string][]string) []use {
	names, dotted := map[string]string{}, []string{}
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if len(packages[p]) == 0 {
			continue
		}
		switch {
		case imp.Name == nil:
			names[path.Base(p)] = p
		case imp.Name.Name == ".":
			dotted = append(dotted, p)
		case imp.Name.Name != "_":
			names[imp.Name.Name] = p
		}
	}
	opens := func(p, name string) bool {
		fns := packages[p]
		return slices.Equal(fns, every) || slices.Contains(fns, name)
	}
	var out []use
	for _, decl := range f.Decls {
		fn := ""
		if d, ok := decl.(*ast.FuncDecl); ok {
			fn = d.Name.Name
			if d.Recv != nil && len(d.Recv.List) > 0 {
				fn = receiver(d.Recv.List[0].Type) + "." + fn
			}
		}
		var visit func(ast.Node) bool
		visit = func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				// A name selected from a package is that package's; what
				// is selected from anything else is a field or a method,
				// whose left side, as exec.Command(...) in
				// exec.Command(...).Run(), is walked on its own.
				if id, ok := x.X.(*ast.Ident); ok {
					if p, ok := names[id.Name]; ok {
						if opens(p, x.Sel.Name) {
							out = append(out, use{x.Pos(), p + "." + x.Sel.Name, fn})
						}
						return false
					}
				}
				ast.Inspect(x.X, visit)
				return false
			case *ast.Ident:
				for _, p := range dotted {
					if !slices.Equal(packages[p], every) && opens(p, x.Name) {
						out = append(out, use{x.Pos(), p + "." + x.Name, fn})
					}
				}
			}
			return true
		}
		ast.Inspect(decl, visit)
	}
	// Which names a dot import of a package whose every name opens brings
	// in cannot be told from the syntax: the import is their use.
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if imp.Name != nil && imp.Name.Name == "." && slices.Equal(packages[p], every) {
			out = append(out, use{imp.Pos(), p + " imported with a dot", ""})
		}
	}
	return out
}

// receiver is the name of the type of a method's receiver.
func receiver(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.StarExpr:
		return receiver(x.X)
	case *ast.IndexExpr:
		return receiver(x.X)
	case *ast.IndexListExpr:
		return receiver(x.X)
	case *ast.Ident:
		return x.Name
	}
	return ""
}

// A name that opens is found under any name its package is imported as,
// called or not, with the function it is in; every name of a package
// listed as every opens.
func TestUsesFindsEveryNameAPackageHas(t *testing.T) {
	src := `package p
import (
	xos "os"
	. "os/exec"
	ex "os/exec"
	u "golang.org/x/sys/unix"
	"path/filepath"
	"archive/zip"
)
var open = xos.OpenFile
func f() {
	_ = Cmd{}
	u.Openat(0, "", 0, 0)
	filepath.Join("a")
	xos.Getenv("A")
	xos.Open("f").Close()
	ex.Command("git", "status").Run()
	ex.CommandContext(ctx, "git").CombinedOutput()
	g().Open.Name()
}
func (*T[K]) m() { filepath.WalkDir(".", nil) }`
	f, err := parser.ParseFile(token.NewFileSet(), "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, u := range uses(f, packages) {
		got = append(got, u.name+" in "+u.fn)
	}
	want := []string{"os.OpenFile in ", "golang.org/x/sys/unix.Openat in f", "os.Open in f", "os/exec.Command in f", "os/exec.CommandContext in f", "path/filepath.WalkDir in T.m", "os/exec imported with a dot in "}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := unlisted(f); !slices.Equal(got, []string{"archive/zip"}) {
		t.Fatalf("unlisted %v", got)
	}
}
