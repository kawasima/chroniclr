package worktree

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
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

	"golang.org/x/text/unicode/norm"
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
	// The change time moves too when another entry of the file, a hard
	// link, is made or removed.
	mx, _ := metadata("", x)
	my, _ := metadata("", y)
	return !os.SameFile(x, y) || !x.ModTime().Equal(y.ModTime()) || x.Mode() != y.Mode() || mx != my
}

func viewOf(t *testing.T, top string, fold func(string) string) view {
	t.Helper()
	v := view{files: map[string]string{}, infos: map[string]fs.FileInfo{}, repos: map[string]bool{}}
	err := filepath.WalkDir(top, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(top, path)
		rel = fold(filepath.ToSlash(rel))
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
	v.members = membersOf(top, v, fold)
	return v
}

// membersOf returns the files of v that are files of the tree, as Git
// lists them for each repository it reaches from the top: those in HEAD or
// its index and those it does not ignore, every file in a submodule's
// directory without a repository, which Git does not look into, and the
// same in each repository so listed. A repository Git cannot list is
// taken to hold files of the tree only.
func membersOf(top string, v view, fold func(string) string) map[string]bool {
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
				listed[fold(prefix+strings.TrimSuffix(rel, "/"))] = true
			}
		}
		// mode SP type SP object TAB path, in HEAD and the index alike
		for _, e := range strings.Split(string(stage)+"\x00"+string(head), "\x00") {
			meta, rel, ok := strings.Cut(e, "\t")
			if !ok {
				continue
			}
			listed[fold(prefix+rel)] = true
			if strings.Fields(meta)[0] == gitlink && !v.repos[fold(prefix+rel)] {
				open[fold(prefix+rel)] = true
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

// restrict returns what v holds under dir, a directory of the tree by
// the name it stores, relative to it; with dir "" all of v.
func restrict(v view, dir string) view {
	if dir == "" {
		return v
	}
	r := view{files: map[string]string{}, infos: map[string]fs.FileInfo{}, repos: map[string]bool{}, members: map[string]bool{}}
	prefix := dir + "/"
	for rel, sum := range v.files {
		if in, ok := strings.CutPrefix(rel, prefix); ok {
			r.files[in], r.infos[in], r.members[in] = sum, v.infos[rel], v.members[rel]
		}
	}
	for rel := range v.repos {
		if in, ok := strings.CutPrefix(rel, prefix); ok {
			r.repos[in] = true
		}
	}
	return r
}

// stored returns the name top stores for the directory key leads to, a
// directory in top reached following no link, or false where key leads
// to no such directory: through a link, to something else or nowhere.
func stored(top, key string) (string, bool) {
	if fi, err := os.Lstat(top); err != nil || !fi.IsDir() {
		return "", false
	}
	if key == top {
		return "", true
	}
	fi, err := os.Lstat(key)
	if err != nil || !fi.IsDir() || filepath.Dir(key) != top {
		return "", false
	}
	entries, _ := os.ReadDir(top)
	for _, e := range entries {
		if ei, err := os.Lstat(filepath.Join(top, e.Name())); err == nil && ei.IsDir() && os.SameFile(ei, fi) {
			return e.Name(), true
		}
	}
	return "", false
}

// spellings returns name with its first letter in another case and in
// the other Unicode normalization, which a file system may take for it.
func spellings(name string) []string {
	nfd := strings.ReplaceAll(name, "\u00e9", "e\u0301")
	upper := strings.ToUpper(name[:1]) + name[1:]
	// The Kelvin sign is K in NFC, one letter for another.
	kelvin := strings.Replace(upper, "K", "\u212a", 1)
	return []string{name, upper, nfd, strings.ToUpper(nfd[:1]) + nfd[1:], kelvin}
}

// folding returns how the file system under dir names one file: names
// it takes for one, in case or normalization, are made one string.
func folding(dir string) func(string) string {
	probe := filepath.Join(dir, "fold\u00e9")
	os.Mkdir(probe, 0o755)
	defer os.Remove(probe)
	same := func(other string) bool {
		x, err1 := os.Stat(probe)
		y, err2 := os.Stat(filepath.Join(dir, other))
		return err1 == nil && err2 == nil && os.SameFile(x, y)
	}
	byCase, byForm := same("FOLD\u00c9"), same("folde\u0301")
	return func(name string) string {
		if byForm {
			name = norm.NFC.String(name)
		}
		if byCase {
			name = strings.ToLower(name)
		}
		return name
	}
}

// unlock makes everything under dir readable again, so it can be removed.
func unlock(dir string) {
	os.Chmod(dir, 0o755)
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			unlock(p)
		} else if e.Type().IsRegular() {
			os.Chmod(p, 0o644)
		}
	}
}

// modeChanged reports whether rel, as the directory stores its names, is
// among the paths whose mode changed, named as work named them.
func modeChanged(chmodded map[string]bool, rel string) bool {
	for p := range chmodded {
		if strings.EqualFold(norm.NFC.String(p), norm.NFC.String(rel)) {
			return true
		}
	}
	return false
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
	//
	// Each run also chooses where the corpus is, the top or a directory
	// below it, named in ASCII or not, and how the session spells its key,
	// in any spelling the file system takes for it; and work may rename
	// that directory in case or normalization, add with Git's rewriting of
	// names turned off, make what is in the tree unreadable, or put a link
	// in place of the top, which ends the run. Since fails only where Git
	// does, takes for unreadable only what work made so, and reports what
	// changed in its directory, neither more nor less, of all it and the
	// observation it compares with could read.
	for run := range runs {
		t.Run(strconv.Itoa(run), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(uint64(run), 19))
			top, mod := repo(t), repo(t)
			at := func(rel string) string { return filepath.Join(top, filepath.FromSlash(rel)) }
			d := []string{"sub", "s\u00e9", "kb"}[r.IntN(3)]
			if d != "sub" {
				os.Rename(at("sub"), at(d))
				try(top, "add", "-A")
				try(top, "commit", "-qm", "rename")
			}
			paths := []string{d, d + "/a", "m", "m/x", "r", "r/f"}
			try(top, "submodule", "add", "-q", mod, "m")
			try(top, "commit", "-qm", "add m")
			key, obs := top, ""
			if r.IntN(2) == 0 {
				obs = d
				var same []string
				fi, _ := os.Stat(at(d))
				for _, sp := range spellings(d) {
					if si, err := os.Stat(at(sp)); err == nil && os.SameFile(fi, si) {
						same = append(same, sp)
					}
				}
				key = at(same[r.IntN(len(same))])
			}
			// What Since gives to compare with next goes through JSON, as the
			// session keeps it between hooks.
			again := func(s *Snapshot) *Snapshot {
				data, err := json.Marshal(s)
				if err != nil {
					t.Fatal(err)
				}
				var out Snapshot
				if err := json.Unmarshal(data, &out); err != nil {
					t.Fatal(err)
				}
				return &out
			}
			var before *Snapshot
			var did []string
			// locked holds what work made unreadable; chmodded what changed
			// mode since the last observation, which counts as a change.
			locked, chmodded := map[string]bool{}, map[string]bool{}
			unlockAll := func() {
				// A directory first, so that what is in it can be reached.
				for _, p := range slices.SortedFunc(maps.Keys(locked), func(x, y string) int { return strings.Count(x, "/") - strings.Count(y, "/") }) {
					// What was locked may since have been moved out and
					// linked back; chmod goes where the link leads.
					if fi, err := os.Stat(at(p)); err == nil && fi.IsDir() {
						os.Chmod(at(p), 0o755)
					} else if err == nil {
						os.Chmod(at(p), 0o644)
					}
				}
			}
			// restore gives back what a file shares with one locked, another
			// entry of it, which locking it locked too.
			var restore func(rel string)
			restore = func(rel string) {
				entries, _ := os.ReadDir(at(rel))
				for _, e := range entries {
					p := path.Join(rel, e.Name())
					if e.Type().IsRegular() {
						if fi, err := e.Info(); err == nil && fi.Mode().Perm()&0o400 == 0 {
							os.Chmod(at(p), 0o644)
							chmodded[p] = true
						}
					} else if e.IsDir() && e.Name() != ".git" {
						// One renamed since it was locked is not where
						// locked names it.
						if fi, err := e.Info(); err == nil && fi.Mode().Perm()&0o700 != 0o700 {
							os.Chmod(at(p), 0o755)
						}
						restore(p)
					}
				}
			}
			relock := func() {
				for p := range locked {
					if fi, err := os.Lstat(at(p)); err == nil && fi.Mode().IsRegular() {
						os.Chmod(at(p), 0)
						chmodded[p] = true
					} else if err == nil && fi.IsDir() {
						os.Chmod(at(p), []fs.FileMode{0, 0o311}[r.IntN(2)])
					}
				}
			}
			t.Cleanup(func() { unlock(filepath.Dir(top)) })
			fold := folding(filepath.Dir(top))
			// unreadable reports whether Since may take rel, a path of the
			// tree or a directory with a trailing slash, for a place it
			// cannot read: what work locked is at it or above it, as the
			// file system says, another entry of a locked file included;
			// the rules of what to ignore, in the tree or outside it, are
			// locked, which concern every place; or Git fails in the
			// repository there.
			unreadable := func(rel string) bool {
				if locked[".gitignore"] || locked[".git/info/exclude"] {
					return true
				}
				for q := strings.TrimSuffix(rel, "/"); ; q = path.Dir(q) {
					if fi, err := os.Lstat(at(q)); err == nil {
						for p := range locked {
							if li, err := os.Lstat(at(p)); err == nil && os.SameFile(fi, li) {
								return true
							}
						}
					}
					if q == "." || q == "" {
						break
					}
				}
				return exec.Command("git", "-C", at(rel), "status").Run() != nil
			}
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
					// Git reads rules from outside the tree too.
					rules := []string{".gitignore", ".git/info/exclude"}[r.IntN(2)]
					os.WriteFile(at(rules), []byte(strings.Join(ps, "\n")+"\n"), 0o644)
					return fmt.Sprintf("ignore %q in %s", ps, rules)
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
			ops = append(ops,
				// The directory renamed in case or normalization, as a
				// file system that takes them for one keeps it.
				func() string {
					sp := spellings(d)[r.IntN(len(spellings(d)))]
					for _, e := range func() []os.DirEntry { es, _ := os.ReadDir(top); return es }() {
						if slices.Contains(spellings(d), e.Name()) || strings.EqualFold(e.Name(), d) {
							// A file renamed changes its change time.
							if !e.IsDir() {
								chmodded[e.Name()] = true
							}
							os.Rename(at(e.Name()), at("tmp"))
							os.Rename(at("tmp"), at(sp))
						}
					}
					return fmt.Sprintf("rename %s to %+q", d, sp)
				},
				func() string {
					try(top, "-c", "core.precomposeunicode=false", "add", "-A")
					return "add -A without precomposing"
				},
				// A second entry for a file, named as it is in another
				// case, which a file system that tells case apart keeps as
				// another path, as Git does.
				func() string {
					p := paths[r.IntN(len(paths))]
					q := path.Join(path.Dir(p), strings.ToUpper(path.Base(p)))
					if err := os.Link(at(p), at(q)); err != nil {
						return "hard link " + p + " (none)"
					}
					return "hard link " + p + " as " + q
				},
			)
			if runtime.GOOS != "windows" { // links need a privilege there
				ops = append(ops, link, link, func() string {
					moved := top + "-moved"
					os.Rename(top, moved)
					os.Symlink(moved, top)
					return "move the top away and link it back"
				})
			}
			if runtime.GOOS != "windows" && os.Geteuid() != 0 {
				lockable := append(slices.Clone(paths), ".gitignore", ".git/info/exclude")
				ops = append(ops, func() string {
					p := lockable[r.IntN(len(lockable))]
					locked[p] = true
					relock()
					return "lock " + p
				}, func() string {
					unlockAll()
					for p := range locked {
						chmodded[p] = true
						delete(locked, p)
					}
					return "unlock all"
				})
			}
			// look reads the tree as it is, everything unlocked, and the
			// directory of the key in it.
			look := func() (view, string, bool) {
				if fi, err := os.Lstat(top); err != nil || !fi.Mode().IsDir() {
					return view{}, "", false
				}
				unlockAll()
				restore("")
				defer relock()
				dir, ok := stored(top, key)
				return viewOf(t, top, fold), fold(dir), ok
			}
			// The first observation, at the start of a turn, comes after
			// work too, and may not read all either.
			var work []string
			for range r.IntN(6) {
				work = append(work, ops[r.IntN(len(ops))]())
			}
			if lockable := append(slices.Clone(paths), ".gitignore", ".git/info/exclude"); runtime.GOOS != "windows" && os.Geteuid() != 0 && r.IntN(2) == 0 {
				p := lockable[r.IntN(len(lockable))]
				locked[p] = true
				relock()
				work = append(work, "lock "+p)
			}
			did = append(did, "before the first: "+strings.Join(work, "; "))
			// base is what the tree held at the observation Since compares
			// with, and basedir its directory.
			base, basedir, there := look()
			if !there {
				return
			}
			first, err := Take(key, nil)
			if _, incomplete := errors.AsType[*Incomplete](err); err != nil && !incomplete {
				// The directory observed cannot be looked into.
				unlockAll()
				clear(locked)
				base, basedir, _ = look()
				if first, err = Take(key, nil); err != nil {
					// Git refuses the tree, and there is nothing to compare.
					if exec.Command("git", "-C", top, "status", "--porcelain").Run() != nil {
						return
					}
					t.Fatal(err)
				}
			}
			before = again(first)
			for range steps {
				var step []string
				for range 1 + r.IntN(3) {
					step = append(step, ops[r.IntN(len(ops))]())
				}
				did = append(did, strings.Join(step, "; "))
				b, bdir, there := look()
				if !there {
					// The key leads through a link or to no directory: no
					// tree there is the one observed, which the session
					// tells and does not observe, and the run ends.
					return
				}
				got, next, err := Since(key, before)
				inc, incomplete := errors.AsType[*Incomplete](err)
				t.Logf("%q: got %v, %v", step, got, err)
				if err != nil && !incomplete {
					// Git refuses some trees, such as one with a link where
					// a submodule is, and which tree the directory is in is
					// not known where it cannot be looked into; that fails
					// the observation, and the next is compared with the
					// last that succeeded.
					_, inside := os.Lstat(filepath.Join(key, ".git"))
					if exec.Command("git", "-C", top, "status", "--porcelain").Run() != nil || inside != nil && !errors.Is(inside, fs.ErrNotExist) {
						continue
					}
					t.Fatalf("after %q: %v", did, err)
				}
				// What Since could not read is what work made unreadable;
				// all else it compares, and it compares the next
				// observation with this one.
				var holes map[string]string
				if incomplete {
					holes = inc.Unknown
				}
				for h := range holes {
					if !unreadable(h) {
						t.Fatalf("after %q: %s is taken for a place that cannot be read: %v\n%s", did, h, err, treeState(top))
					}
				}
				if next == before {
					t.Fatalf("after %q: compares the next observation with this one's predecessor", did)
				}
				then := before.holes()
				// top gives rel, a path relative to the directory observed,
				// relative to the top of the tree.
				toTop := func(rel string) string {
					if obs == "" || rel == "./" && bdir == "" {
						return rel
					}
					return strings.TrimPrefix(path.Join(bdir, rel)+strings.Repeat("/", strings.Count(rel[len(rel)-1:], "/")), "./")
				}
				in := func(set map[string]string, rel string) bool {
					for h := range set {
						if h == "" || fold(rel) == fold(h) || strings.HasSuffix(h, "/") && strings.HasPrefix(fold(rel), fold(h)) {
							return true
						}
					}
					return false
				}
				// What was not read at both observations is compared with
				// nothing; a place read at one of them only is reported as
				// it is, for what it holds at the other is not known.
				hidden := func(rel string) bool { return in(holes, toTop(rel)) && in(then, toTop(rel)) }
				unsure := func(rel string) bool {
					r := toTop(rel)
					for _, set := range []map[string]string{holes, then} {
						for h := range set {
							if fold(h) == fold(r) || h == "" && rel == "./" || h+"/" == bdir+"/" && rel == "./" || h == bdir+"/" && rel == "./" {
								return true
							}
						}
					}
					return false
				}
				now := next
				for i := range got {
					got[i] = fold(got[i])
				}
				full, a := b, base
				if obs != "" {
					a, b = restrict(base, basedir), restrict(b, bdir)
				}
				want := changed(a, b)
				for _, rel := range want {
					if !hidden(rel) && !covers(got, rel) {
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
					if !slices.Contains(want, rel) && !unsure(rel) && !modeChanged(chmodded, path.Join(bdir, rel)) && !(isDir && (a.repos[dir] && !b.repos[dir] || was[dir] && !is[dir] || lost(dir, b))) && !moved && !(there && (a.members[rel] || b.members[rel]) && (touched(rel, a, b) || a.members[rel] != b.members[rel])) {
						t.Fatalf("after %q: %s is reported and did not change (got %v, want %v)\nrepositories then %v, now %v; held then %v, now %v; of the tree then %v, now %v\n%s", did, rel, got, want, a.repos, b.repos, was, is, a.members[rel], b.members[rel], treeState(top))
					}
				}
				base, basedir = full, bdir
				clear(chmodded)
				before = again(next)
			}
		})
	}
}
