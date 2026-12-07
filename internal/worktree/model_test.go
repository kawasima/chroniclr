package worktree

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// view is what a working tree holds, read from the file system alone: the
// content of every file, and the directories that are repositories, by
// their path relative to the top.
type view struct {
	files map[string]string
	repos map[string]bool
}

func viewOf(t *testing.T, top string) view {
	t.Helper()
	v := view{files: map[string]string{}, repos: map[string]bool{}}
	err := filepath.WalkDir(top, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(top, path)
		rel = filepath.ToSlash(rel)
		switch {
		case d.Name() == ".git":
			if d.IsDir() {
				return filepath.SkipDir
			}
		case d.IsDir():
			if _, err := os.Lstat(filepath.Join(path, ".git")); err == nil && rel != "." {
				v.repos[rel] = true
			}
		default:
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			v.files[rel] = fmt.Sprintf("%x", sha256.Sum256(data))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// changed is what a change is, as the spec defines it: a file holding
// something else than it did, its absence included.
func changed(a, b view) []string {
	var out []string
	for rel, sum := range b.files {
		if a.files[rel] != sum {
			out = append(out, rel)
		}
	}
	for rel := range a.files {
		if _, ok := b.files[rel]; !ok {
			out = append(out, rel)
		}
	}
	slices.Sort(out)
	return out
}

// covers reports whether got names rel or a directory of a repository
// there at a and gone at b holding it, which stands for its files.
func covers(got []string, rel string, a, b view) bool {
	if slices.Contains(got, rel) {
		return true
	}
	for d := filepath.ToSlash(filepath.Dir(rel)); d != "."; d = filepath.ToSlash(filepath.Dir(d)) {
		if a.repos[d] && !b.repos[d] && slices.Contains(got, d+"/") {
			return true
		}
	}
	return false
}

// try runs git in dir, as a person might, whether or not it can succeed.
func try(dir string, args ...string) {
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
		"-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "protocol.file.allow=always",
		"-c", "core.autocrlf=false"}, args...)...)
	cmd.CombinedOutput()
}

// Reviews of PR #19 kept finding a combination of what Git records about a
// path (a file, a submodule, a mark) and what the file system holds there
// (a file, a directory, a repository, nothing) that was not observed. Here
// random work mixes them all, and what Since reports is held to what the
// file system shows changed: every change is reported, and nothing is
// reported of a file that holds what it held and was not written to.
func TestSinceSeesWhatTheFileSystemShows(t *testing.T) {
	t.Parallel()
	runs, steps := 6, 8
	if n, err := fmt.Sscanf(os.Getenv("CHRONICLR_WORKTREE_RUNS"), "%dx%d", &runs, &steps); n == 2 && err == nil {
		t.Logf("%d runs of %d steps", runs, steps)
	}
	// Few paths, each of which can be a file, a directory or a
	// repository, or under one, so that what Git records about a path and
	// what is there meet in every way within a few steps.
	paths := []string{"sub", "sub/a", "m", "m/x", "r", "r/f"}
	for run := range runs {
		t.Run(strconv.Itoa(run), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(uint64(run), 19))
			top, mod := repo(t), repo(t)
			try(top, "submodule", "add", "-q", mod, "m")
			try(top, "commit", "-qm", "add m")
			before, err := Take(top, nil)
			if err != nil {
				t.Fatal(err)
			}
			at := func(rel string) string { return filepath.Join(top, filepath.FromSlash(rel)) }
			n := 0
			write := func(rel string) {
				// Whatever stands where a directory on the way is goes.
				for d := filepath.Dir(rel); d != "."; d = filepath.Dir(d) {
					if fi, err := os.Lstat(at(d)); err == nil && !fi.IsDir() {
						os.Remove(at(d))
					}
				}
				os.RemoveAll(at(rel))
				os.MkdirAll(filepath.Dir(at(rel)), 0o755)
				n++
				os.WriteFile(at(rel), []byte(fmt.Sprintf("%d %d\n", run, n)), 0o644)
			}
			mark := func() string {
				p, m := paths[r.IntN(len(paths))], []string{"--assume-unchanged", "--skip-worktree", "--no-assume-unchanged", "--no-skip-worktree"}[r.IntN(4)]
				try(top, "update-index", m, p)
				return "update-index " + m + " " + p
			}
			ops := []func() string{
				func() string { p := paths[r.IntN(len(paths))]; write(p); return "write " + p },
				func() string { p := paths[r.IntN(len(paths))]; write(p); return "write " + p },
				func() string { p := paths[r.IntN(len(paths))]; os.RemoveAll(at(p)); return "remove " + p },
				func() string { try(top, "add", "-A"); return "add -A" },
				func() string { try(top, "commit", "-qam", "c"); return "commit -a" },
				func() string { try(top, "add", "-A"); try(top, "commit", "-qm", "c"); return "add -A, commit" },
				func() string { try(top, "reset", "-q", "HEAD~1"); return "reset HEAD~1" },
				func() string { try(top, "reset", "-q", "--hard", "HEAD~1"); return "reset --hard HEAD~1" },
				func() string {
					p := paths[r.IntN(len(paths))]
					try(top, "rm", "-rq", "--cached", p)
					return "rm --cached " + p
				},
				mark, mark, mark,
				func() string { try(top, "submodule", "update", "--init"); return "submodule update --init" },
				func() string { try(top, "submodule", "update", "--init"); return "submodule update --init" },
				func() string { try(top, "submodule", "deinit", "-qf", "m"); return "submodule deinit m" },
				func() string { os.RemoveAll(at("m/.git")); return "remove m/.git" },
				func() string { try(at("m"), "commit", "-qam", "c"); return "commit -a in m" },
				func() string { try(top, "init", "-q", "r"); return "init r" },
				func() string { os.RemoveAll(at("r/.git")); return "remove r/.git" },
			}
			var did []string
			for range steps {
				a := viewOf(t, top)
				var step []string
				for range 1 + r.IntN(3) {
					step = append(step, ops[r.IntN(len(ops))]())
				}
				did = append(did, strings.Join(step, "; "))
				b := viewOf(t, top)
				got, now, err := Since(top, before)
				if err != nil {
					t.Fatalf("after %q: %v", did, err)
				}
				want := changed(a, b)
				for _, rel := range want {
					if !covers(got, rel, a, b) {
						t.Fatalf("after %q: %s changed and is not reported (got %v, want %v)", did, rel, got, want)
					}
				}
				for _, rel := range got {
					// A repository gone stands for its files. A file
					// rewritten with what it held may be reported: where it
					// is kept, a file is known by its change time.
					dir, isDir := strings.CutSuffix(rel, "/")
					_, there := b.files[rel]
					if !slices.Contains(want, rel) && !(isDir && a.repos[dir] && !b.repos[dir]) && !(there && a.files[rel] == b.files[rel]) {
						t.Fatalf("after %q: %s is reported and did not change (got %v, want %v)", did, rel, got, want)
					}
				}
				before = now
			}
		})
	}
}
