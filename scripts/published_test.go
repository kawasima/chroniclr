// Package scripts holds tests for the repository's shell scripts.
package scripts

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/testenv"
)

// repo is a throwaway Git repository in which commits are built from
// explicit file sets, so each case states the exact states it compares.
// The script under test reads it with Git; the commits are written here as
// loose objects, which costs no process.
type repo struct {
	t     *testing.T
	dir   string
	cwd   string            // where the script runs, relative to dir
	trees map[string]string // commit to its tree
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	r := &repo{t: t, dir: t.TempDir(), trees: map[string]string{}}
	r.git("init", "-q", "--template=", "--object-format=sha1")
	return r
}

func (r *repo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// state commits exactly files (path to content) on top of parent, or as a
// root commit when parent is empty, and returns the commit.
func (r *repo) state(parent string, files map[string]string) string {
	r.t.Helper()
	tree := r.tree(files)
	body := "tree " + tree + "\n"
	if parent != "" {
		body += "parent " + parent + "\n"
	}
	body += "author test <test@example.invalid> 0 +0000\ncommitter test <test@example.invalid> 0 +0000\n\nstate\n"
	commit := r.object("commit", []byte(body))
	r.trees[commit] = tree
	return commit
}

// tree writes the tree holding files, paths relative to it.
func (r *repo) tree(files map[string]string) string {
	r.t.Helper()
	blobs := map[string]string{}
	subdirs := map[string]map[string]string{}
	for p, content := range files {
		if dir, rest, ok := strings.Cut(p, "/"); ok {
			if subdirs[dir] == nil {
				subdirs[dir] = map[string]string{}
			}
			subdirs[dir][rest] = content
		} else {
			blobs[p] = r.object("blob", []byte(content))
		}
	}
	type entry struct{ mode, name, id string }
	var es []entry
	for name, id := range blobs {
		es = append(es, entry{"100644", name, id})
	}
	for name, fs := range subdirs {
		es = append(es, entry{"40000", name, r.tree(fs)})
	}
	// Git orders a tree as if a directory's name ended in a slash.
	key := func(e entry) string {
		if e.mode == "40000" {
			return e.name + "/"
		}
		return e.name
	}
	sort.Slice(es, func(i, j int) bool { return key(es[i]) < key(es[j]) })
	var b bytes.Buffer
	for _, e := range es {
		raw, _ := hex.DecodeString(e.id)
		fmt.Fprintf(&b, "%s %s\x00", e.mode, e.name)
		b.Write(raw)
	}
	return r.object("tree", b.Bytes())
}

// object writes a loose object and returns its ID.
func (r *repo) object(kind string, body []byte) string {
	r.t.Helper()
	data := append([]byte(fmt.Sprintf("%s %d\x00", kind, len(body))), body...)
	sum := sha1.Sum(data)
	id := hex.EncodeToString(sum[:])
	path := filepath.Join(r.dir, ".git", "objects", id[:2], id[2:])
	if _, err := os.Stat(path); err == nil {
		return id
	}
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	w.Write(data)
	w.Close()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path, z.Bytes(), 0o444); err != nil {
		r.t.Fatal(err)
	}
	return id
}

// check runs the script and returns its exit status and output.
func (r *repo) check(published, before, after string) (int, string) {
	r.t.Helper()
	return r.checkIn(r.t, published, before, after)
}

// checkIn is check for a subtest t, which may run in parallel.
func (r *repo) checkIn(t *testing.T, published, before, after string) (int, string) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not found")
	}
	script, err := filepath.Abs("check-published-records.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", filepath.ToSlash(script), published, before, after)
	cmd.Dir = filepath.Join(r.dir, filepath.FromSlash(r.cwd))
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, string(out)
	case errors.As(err, &exit):
		return exit.ExitCode(), string(out)
	default:
		t.Fatal(err)
		return 0, ""
	}
}

const (
	pub   = ".chroniclr/decisions/D-PUBLISHED001.yaml"
	draft = ".chroniclr/decisions/D-DRAFT0000001.yaml"
	added = ".chroniclr/questions/Q-ADDED0000001.yaml"
	exam  = ".chroniclr/examinations/X-PUBLISHED001.yaml"
)

func with(base map[string]string, kv ...string) map[string]string {
	m := map[string]string{}
	for k, v := range base {
		m[k] = v
	}
	for i := 0; i < len(kv); i += 2 {
		if kv[i+1] == "" {
			delete(m, kv[i])
		} else {
			m[kv[i]] = kv[i+1]
		}
	}
	return m
}

func TestPublishedRecordsCheck(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	canonical := map[string]string{pub: "id: published\n", exam: "id: examined\n", ".chroniclr/config.yaml": "schemaVersion: 1\n", "main.go": "package main\n"}
	main := r.state("", canonical)
	// A feature branch that added a draft, which a stacked branch builds on.
	featureFiles := with(canonical, draft, "id: draft\n")
	feature := r.state(main, featureFiles)

	cases := []struct {
		name   string
		before string
		files  map[string]string
		// names is the published record the check must name; empty when
		// the change must pass.
		names string
	}{
		{"adding a record", main, with(canonical, added, "id: added\n"), ""},
		{"changing files that are not records", main, with(canonical, "main.go", "package main // changed\n", ".chroniclr/config.yaml", "schemaVersion: 1 # changed\n"), ""},
		{"correcting a draft in a stacked change", feature, with(featureFiles, draft, "id: draft, corrected\n"), ""},
		{"removing a draft in a stacked change", feature, with(featureFiles, draft, ""), ""},
		{"changing a published record", main, with(canonical, pub, "id: rewritten\n"), pub},
		{"removing a published record", main, with(canonical, pub, ""), pub},
		{"changing a published examination", main, with(canonical, exam, "id: examined again\n"), exam},
		{"renaming a published record", main, with(canonical, pub, "", ".chroniclr/decisions/D-RENAMED00001.yaml", "id: published\n"), pub},
		{"changing a published record while adding one", main, with(canonical, pub, "id: rewritten\n", added, "id: added\n"), pub},
		{"changing a published record in a stacked change", feature, with(featureFiles, pub, "id: rewritten\n"), pub},
	}
	for _, c := range cases {
		after := r.state(c.before, c.files)
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			code, out := r.checkIn(t, main, c.before, after)
			if want := map[bool]int{false: 0, true: 1}[c.names != ""]; code != want {
				t.Errorf("exit %d, want %d\n%s", code, want, out)
			}
			if c.names != "" && !strings.Contains(out, c.names) {
				t.Errorf("output does not name %s:\n%s", c.names, out)
			}
		})
	}
}

// A push that rewrites the canonical branch is compared with what the
// branch held before it, so a published record the new history lacks is
// caught even though no commit of the new history deletes it.
func TestPublishedRecordsCheckCatchesRewrittenHistory(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	root := r.state("", map[string]string{"main.go": "package main\n"})
	before := r.state(root, map[string]string{"main.go": "package main\n", pub: "id: published\n"})
	after := r.state(root, map[string]string{"main.go": "package main // other history\n"})
	if code, out := r.check(before, before, after); code != 1 || !strings.Contains(out, pub) {
		t.Fatalf("exit %d, want 1 naming %s:\n%s", code, pub, out)
	}
	if code, out := r.check(before, before+"..."+after, after); code != 2 {
		t.Fatalf("a range is not a commit: exit %d, want 2:\n%s", code, out)
	}
}

func TestPublishedRecordsCheckRefusesUnknownCommits(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	main := r.state("", map[string]string{pub: "id: published\n"})
	for _, args := range [][3]string{{"origin/missing", main, main}, {main, "0000000000000000000000000000000000000000", main}} {
		if code, out := r.check(args[0], args[1], args[2]); code != 2 {
			t.Errorf("%v: exit %d, want 2:\n%s", args, code, out)
		}
	}
}

// lose removes the loose object holding the tree of commit, so the commit
// still resolves but its files cannot be read.
func (r *repo) lose(commit string) {
	r.t.Helper()
	tree := r.trees[commit]
	path := filepath.Join(r.dir, ".git", "objects", tree[:2], tree[2:])
	if err := os.Chmod(path, 0o644); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		r.t.Fatal(err)
	}
}

// A commit that resolves but cannot be read settles nothing: neither that
// no published record changed nor that a record is not published.
func TestPublishedRecordsCheckRefusesUnreadableStates(t *testing.T) {
	t.Parallel()
	t.Run("the state after the change", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		main := r.state("", map[string]string{pub: "id: published\n"})
		after := r.state(main, map[string]string{pub: "id: rewritten\n"})
		r.lose(after)
		if code, out := r.check(main, main, after); code != 2 {
			t.Fatalf("exit %d, want 2:\n%s", code, out)
		}
	})
	t.Run("the published state", func(t *testing.T) {
		t.Parallel()
		r := newRepo(t)
		published := r.state("", map[string]string{pub: "id: published\n", "only-here": "x\n"})
		before := r.state("", map[string]string{pub: "id: published\n"})
		after := r.state(before, map[string]string{pub: "id: rewritten\n"})
		r.lose(published)
		if code, out := r.check(published, before, after); code != 2 {
			t.Fatalf("exit %d, want 2:\n%s", code, out)
		}
	})
}

// Git resolves paths against the working directory; the check must not.
func TestPublishedRecordsCheckFromASubdirectory(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	main := r.state("", map[string]string{pub: "id: published\n", "src/main.go": "package main\n"})
	changed := r.state(main, map[string]string{pub: "id: rewritten\n", "src/main.go": "package main\n"})
	withAdded := r.state(main, map[string]string{pub: "id: published\n", added: "id: added\n", "src/main.go": "package main\n"})
	if err := os.MkdirAll(filepath.Join(r.dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.cwd = "src"
	if code, out := r.check(main, main, changed); code != 1 || !strings.Contains(out, pub) {
		t.Errorf("changed published record: exit %d, want 1 naming %s:\n%s", code, pub, out)
	}
	if code, out := r.check(main, main, withAdded); code != 0 {
		t.Errorf("added record: exit %d, want 0:\n%s", code, out)
	}
}

// A record is found wherever its corpus is, and whatever Git settings the
// check runs with: no setting of how Git reads paths makes it pass
// without looking. It sets the environment, so it runs alone.
func TestPublishedRecordsCheckFindsEveryRecord(t *testing.T) {
	t.Setenv("GIT_LITERAL_PATHSPECS", "1")
	r := newRepo(t)
	nested := "pkg/" + pub
	main := r.state("", map[string]string{pub: "id: published\n", nested: "id: nested\n"})
	for _, path := range []string{pub, nested} {
		after := r.state(main, map[string]string{pub: "id: published\n", nested: "id: nested\n", path: "id: rewritten\n"})
		if code, out := r.check(main, main, after); code != 1 || !strings.Contains(out, path) {
			t.Errorf("%s: exit %d, want 1 naming it:\n%s", path, code, out)
		}
	}
}

// TestMain runs Git with settings of the tests' own, not the person's.
func TestMain(m *testing.M) {
	done := testenv.Git()
	code := m.Run()
	done()
	os.Exit(code)
}
