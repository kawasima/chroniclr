package boundary

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// opening are the functions, by package, that open a file or start a
// process, whatever name the package is imported under. Methods of a file
// already open are not among them: opening it was.
var opening = map[string][]string{
	"os":                       {"Open", "OpenFile", "OpenInRoot", "OpenRoot", "ReadFile", "ReadDir", "DirFS", "Create", "CreateTemp", "WriteFile", "StartProcess"},
	"io/ioutil":                nil, // every function
	"path/filepath":            {"Walk", "WalkDir"},
	"os/exec":                  {"Command", "CommandContext"},
	"syscall":                  {"Open", "Openat", "Creat", "Exec", "ForkExec", "StartProcess", "CreateFile"},
	"golang.org/x/sys/unix":    {"Open", "Openat", "Openat2", "Creat", "Exec"},
	"golang.org/x/sys/windows": {"CreateFile", "CreateProcess"},
}

// allowed are the files, relative to the module's root, that may call them,
// and why each may.
var allowed = map[string]string{
	"internal/fsread/open_unix.go":      "opens a path of the tree without waiting",
	"internal/fsread/open_other.go":     "opens a path of the tree where no FIFO stands",
	"internal/gitcmd/gitcmd.go":         "runs Git, bounded by its context",
	"internal/source/exec.go":           "runs an adapter, bounded by its timeout",
	"internal/filelock/filelock.go":     "opens and creates lock files and temporary files in Chroniclr's own directories",
	"internal/session/state.go":         "reads the session's state, in Chroniclr's own directory",
	"internal/sourcecache/cache.go":     "reads the cache of sources, in Chroniclr's own directory",
	"internal/source/policy.go":         "reads the user's imports.yaml, in Chroniclr's own directory",
	"internal/claudecode/hooks.go":      "reads the manifest of the plugin Claude Code loaded",
	"internal/corpus/create.go":         "creates a new file in the corpus, which opens nothing already there",
	"internal/worktree/stored.go":       "copies the index and makes files in a temporary directory of its own",
	"internal/worktree/meta_windows.go": "opens a file for its attributes alone, on Windows, where no FIFO stands",
	"internal/cli/commands.go":          "writes, never in a hook, into a directory it has just made or the one the person names",
	"internal/corpustest/corpustest.go": "makes the corpora of tests",
	"internal/testenv/testenv.go":       "makes the settings of tests",
}

// Design review of PR #27: no file of Chroniclr opens a file or starts a
// process itself, but those allowed: a path of the working tree read
// elsewhere could wait on a FIFO, and a program started elsewhere would
// not be bounded.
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
		for _, call := range calls(f) {
			if _, ok := allowed[rel]; ok {
				used[rel] = true
				continue
			}
			t.Errorf("%s: %s", fset.Position(call.Pos()), call.name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range slices.Sorted(func(yield func(string) bool) {
		for rel := range allowed {
			if !yield(rel) {
				return
			}
		}
	}) {
		if !used[rel] {
			t.Errorf("%s is allowed to open files or start processes and does not: take it off the list", rel)
		}
	}
}

type use struct {
	pos  token.Pos
	name string
}

func (u use) Pos() token.Pos { return u.pos }

// calls returns every use in f of a function of opening, called or not,
// through the name its package is imported under, a dot import included.
func calls(f *ast.File) []use {
	names, dotted := map[string]string{}, []string{}
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if _, ok := opening[p]; !ok {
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
	banned := func(p, name string) bool {
		fns, ok := opening[p]
		return ok && (fns == nil || slices.Contains(fns, name))
	}
	var out []use
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok {
				if p, ok := names[id.Name]; ok && banned(p, x.Sel.Name) {
					out = append(out, use{x.Pos(), p + "." + x.Sel.Name})
				}
			}
			return false
		case *ast.Ident:
			for _, p := range dotted {
				if banned(p, x.Name) {
					out = append(out, use{x.Pos(), p + "." + x.Name})
				}
			}
		}
		return true
	})
	return out
}

// A function of opening is found under any name its package is imported
// as, called or not.
func TestCallsFindsEveryNameAPackageHas(t *testing.T) {
	src := `package p
import (
	xos "os"
	. "os/exec"
	u "golang.org/x/sys/unix"
	"path/filepath"
)
var open = xos.OpenFile
func f() {
	Command("git")
	u.Openat(0, "", 0, 0)
	filepath.Join("a")
	xos.Getenv("A")
}`
	f, err := parser.ParseFile(token.NewFileSet(), "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range calls(f) {
		got = append(got, c.name)
	}
	if want := []string{"os.OpenFile", "os/exec.Command", "golang.org/x/sys/unix.Openat"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
