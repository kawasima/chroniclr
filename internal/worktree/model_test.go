package worktree

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// view is what a working tree holds, read from the file system alone as
// Git reads a tree, following no symbolic link: the content of every file,
// a link's being its target, with what the file system keeps of it, and
// the directories that are repositories, by their path relative to the
// top; and which files are files of the tree, which is apart from what is
// there: Git says so, by its index and its rules of what to ignore.
type view struct {
	files   map[string]string
	infos   map[string]fs.FileInfo
	repos   map[string]bool
	members map[string]bool
}

// touched reports whether rel, which holds the same at a and b, may have
// been written to in between: as a file another, or one modified since.
// Where a change time is kept, Since takes such a file as changed.
func touched(rel string, a, b view) bool {
	x, y := a.infos[rel], b.infos[rel]
	return !os.SameFile(x, y) || !x.ModTime().Equal(y.ModTime()) || x.Mode() != y.Mode()
}

func viewOf(t *testing.T, top string) view {
	t.Helper()
	v := view{files: map[string]string{}, infos: map[string]fs.FileInfo{}, repos: map[string]bool{}}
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
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			v.files[rel] = "link " + target
		default:
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			v.files[rel] = fmt.Sprintf("%x", sha256.Sum256(data))
		}
		if !d.IsDir() {
			fi, err := os.Lstat(path)
			if err != nil {
				return err
			}
			v.infos[rel] = fi
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	v.members = membersOf(top, v)
	return v
}

// membersOf returns the files of v that are files of the tree, as Git
// lists them for each repository it reaches from the top: those in HEAD or
// its index and those it does not ignore, every file in a submodule's
// directory without a repository, which Git does not look into, and the
// same in each repository so listed. A repository Git cannot list is
// taken to hold files of the tree only.
func membersOf(top string, v view) map[string]bool {
	listed := map[string]bool{}
	open := map[string]bool{} // directories whose every file counts
	reached := map[string]bool{".": true}
	dirs := append([]string{"."}, slices.Sorted(maps.Keys(v.repos))...)
	slices.SortFunc(dirs, func(x, y string) int { return strings.Count(x, "/") - strings.Count(y, "/") })
	within := func(rel string, set map[string]bool) bool {
		for d := path.Dir(rel); d != "."; d = path.Dir(d) {
			if set[d] {
				return true
			}
		}
		return false
	}
	for _, dir := range dirs {
		if !reached[dir] && !listed[dir] && !within(dir, open) {
			continue
		}
		reached[dir] = true
		prefix := ""
		if dir != "." {
			prefix = dir + "/"
		}
		in := filepath.Join(top, filepath.FromSlash(dir))
		out, err := exec.Command("git", "-C", in, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
		stage, err2 := exec.Command("git", "-C", in, "ls-files", "-z", "--stage").Output()
		if err != nil || err2 != nil {
			open[strings.TrimSuffix(prefix, "/")] = true
			continue
		}
		// A file HEAD holds is one too, though the index may have let go
		// of it; with no HEAD there is none.
		head, _ := exec.Command("git", "-C", in, "ls-tree", "-r", "-z", "HEAD").Output()
		for _, rel := range strings.Split(string(out), "\x00") {
			if rel != "" {
				listed[prefix+strings.TrimSuffix(rel, "/")] = true
			}
		}
		// mode SP type SP object TAB path, in HEAD and the index alike
		for _, e := range strings.Split(string(stage)+"\x00"+string(head), "\x00") {
			meta, rel, ok := strings.Cut(e, "\t")
			if !ok {
				continue
			}
			listed[prefix+rel] = true
			if strings.Fields(meta)[0] == gitlink && !v.repos[prefix+rel] {
				open[prefix+rel] = true
			}
		}
	}
	// A file is the nearest repository's reached, or open directory's,
	// above it.
	members := map[string]bool{}
	for rel := range v.files {
		d := path.Dir(rel)
		for d != "." && !open[d] && !reached[d] {
			d = path.Dir(d)
		}
		if open[d] || listed[rel] {
			members[rel] = true
		}
	}
	return members
}

// changed is what a change is, as the spec defines it: a file of the tree
// holding something else than it did, its absence included.
func changed(a, b view) []string {
	var out []string
	for rel, sum := range b.files {
		if a.files[rel] != sum && (a.members[rel] || b.members[rel]) {
			out = append(out, rel)
		}
	}
	for rel := range a.files {
		if _, ok := b.files[rel]; !ok && a.members[rel] {
			out = append(out, rel)
		}
	}
	slices.Sort(out)
	return out
}

// under returns the innermost repository of v that holds rel, or "".
func (v view) under(rel string) string {
	for d := path.Dir(rel); d != "."; d = path.Dir(d) {
		if v.repos[d] {
			return d
		}
	}
	return ""
}

// covers reports whether got names rel or a directory holding it, which
// stands for its files; whether a directory may be named is checked apart.
func covers(got []string, rel string) bool {
	if slices.Contains(got, rel) || slices.Contains(got, "./") {
		return true
	}
	for d := path.Dir(rel); d != "."; d = path.Dir(d) {
		if slices.Contains(got, d+"/") {
			return true
		}
	}
	return false
}

// nested returns the directories of the repositories s holds nested in
// it, at any depth, relative to its top.
func nested(s *Snapshot) map[string]bool {
	out := map[string]bool{}
	for dir, n := range s.Nested {
		out[strings.TrimSuffix(dir, "/")] = true
		for d := range nested(n) {
			out[dir+d] = true
		}
	}
	return out
}

// treeState is what Git says of the tree at top, to tell a failure.
func treeState(top string) string {
	status, _ := exec.Command("git", "-C", top, "status", "--porcelain=v2", "--untracked-files=all", "--ignored").CombinedOutput()
	index, _ := exec.Command("git", "-C", top, "ls-files", "--stage", "-v").CombinedOutput()
	return "status:\n" + string(status) + "index:\n" + string(index)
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
	// Each run takes seconds of Git processes, which an ordinary test run
	// should not wait for; CI runs it on every platform.
	var runs, steps int
	if n, err := fmt.Sscanf(os.Getenv("CHRONICLR_WORKTREE_RUNS"), "%dx%d", &runs, &steps); n != 2 || err != nil {
		t.Skip("CHRONICLR_WORKTREE_RUNS=<runs>x<steps> runs it")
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
			outside := t.TempDir()
			// A directory moved out of the tree and linked back, or a link
			// put in place of a path: Git does not follow a link in the
			// tree, so what is under it is not there.
			link := func() string {
				p := paths[r.IntN(len(paths))]
				n++
				target := filepath.Join(outside, strconv.Itoa(n))
				if err := os.Rename(at(p), target); err != nil {
					os.MkdirAll(target, 0o755)
				}
				os.RemoveAll(at(p))
				os.MkdirAll(filepath.Dir(at(p)), 0o755)
				os.Symlink(target, at(p))
				return "link " + p + " to a directory outside"
			}
			// lost reports whether the commit the repository at dir was at,
			// at the last observation, is gone from the repository there
			// now, which Git is asked directly.
			lost := func(dir string, b view) bool {
				s := before
				if dir != "." {
					if s = before.Nested[dir+"/"]; s == nil || !b.repos[dir] {
						return false
					}
				}
				return s.Head != "" && exec.Command("git", "-C", at(dir), "cat-file", "-e", s.Head+"^{commit}").Run() != nil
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
				// What Git ignores is no file of the tree, wherever it is.
				func() string {
					var ps []string
					for _, p := range []string{"sub/", "a", "r/", "x", "m/", "sub", "r"} {
						if r.IntN(3) == 0 {
							ps = append(ps, p)
						}
					}
					os.WriteFile(at(".gitignore"), []byte(strings.Join(ps, "\n")+"\n"), 0o644)
					return fmt.Sprintf("ignore %q", ps)
				},
				func() string { os.Remove(at(".gitignore")); return "remove .gitignore" },
				// The commit an observation was taken at may go: with the
				// objects collected, or another repository in its place.
				func() string {
					try(top, "reflog", "expire", "--expire=now", "--all")
					try(top, "gc", "-q", "--prune=now")
					return "gc"
				},
				func() string {
					try(at("m"), "reset", "-q", "--hard", "HEAD~1")
					try(at("m"), "reflog", "expire", "--expire=now", "--all")
					try(at("m"), "gc", "-q", "--prune=now")
					return "reset --hard HEAD~1 and gc in m"
				},
				func() string {
					os.RemoveAll(at("r"))
					try(top, "init", "-q", "r")
					write("r/f")
					try(at("r"), "add", "-A")
					try(at("r"), "commit", "-qm", "c")
					return "replace r with another repository"
				},
				func() string { os.RemoveAll(at("r/.git")); return "remove r/.git" },
			}
			if runtime.GOOS != "windows" { // links need a privilege there
				ops = append(ops, link, link)
			}
			var did []string
			// a is what the tree held at the last observation.
			a := viewOf(t, top)
			for range steps {
				var step []string
				for range 1 + r.IntN(3) {
					step = append(step, ops[r.IntN(len(ops))]())
				}
				did = append(did, strings.Join(step, "; "))
				b := viewOf(t, top)
				got, now, err := Since(top, before)
				if err != nil {
					// Git refuses some trees, such as one with a link where
					// a submodule is; that fails the observation, and the
					// next is compared with the last that succeeded.
					if exec.Command("git", "-C", top, "status", "--porcelain").Run() != nil {
						continue
					}
					t.Fatalf("after %q: %v", did, err)
				}
				want := changed(a, b)
				for _, rel := range want {
					if !covers(got, rel) {
						t.Fatalf("after %q: %s changed and is not reported (got %v, want %v)\n%s", did, rel, got, want, treeState(top))
					}
				}
				was, is := nested(before), nested(now)
				for _, rel := range got {
					// A file of the tree, at either observation, may be
					// reported when it joined or left the tree. A repository
					// gone, or whose commit may be, stands for
					// its files, and the tree for all of them; the files
					// of one that appeared or went may be reported, since
					// they cannot be compared with themselves. A file
					// written with what it held may be reported: where it
					// is kept, a file is known by its change time.
					dir, isDir := strings.CutSuffix(rel, "/")
					_, there := b.files[rel]
					// A repository the snapshots hold appearing or going
					// counts too: one initialised over files the outer tree
					// tracks is held only once Git names it.
					moved := there && a.under(rel) != b.under(rel)
					for d := path.Dir(rel); d != "." && there; d = path.Dir(d) {
						moved = moved || was[d] != is[d]
					}
					if !slices.Contains(want, rel) && !(isDir && (a.repos[dir] && !b.repos[dir] || was[dir] && !is[dir] || lost(dir, b))) && !moved && !(there && (a.members[rel] || b.members[rel]) && (touched(rel, a, b) || a.members[rel] != b.members[rel])) {
						t.Fatalf("after %q: %s is reported and did not change (got %v, want %v)\nrepositories then %v, now %v; held then %v, now %v; of the tree then %v, now %v\n%s", did, rel, got, want, a.repos, b.repos, was, is, a.members[rel], b.members[rel], treeState(top))
					}
				}
				before, a = now, b
			}
		})
	}
}
