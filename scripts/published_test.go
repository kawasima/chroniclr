// Package scripts holds tests for the repository's shell scripts.
package scripts

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// repo is a throwaway Git repository in which commits are built from
// explicit file sets, so each case states the exact states it compares.
type repo struct {
	t   *testing.T
	dir string
	cwd string // where the script runs, relative to dir
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	r := &repo{t: t, dir: t.TempDir()}
	r.git("init", "-q")
	r.git("config", "core.autocrlf", "false")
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
	r.git("rm", "-rq", "--cached", "--ignore-unmatch", ".")
	for p, body := range files {
		full := filepath.Join(r.dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			r.t.Fatal(err)
		}
		r.git("add", p)
	}
	tree := r.git("write-tree")
	args := []string{"commit-tree", tree, "-m", "state"}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	return r.git(args...)
}

// check runs the script and returns its exit status and output.
func (r *repo) check(published, before, after string) (int, string) {
	r.t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		r.t.Skip("bash not found")
	}
	script, err := filepath.Abs("check-published-records.sh")
	if err != nil {
		r.t.Fatal(err)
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
		r.t.Fatal(err)
		return 0, ""
	}
}

const (
	pub   = ".chroniclr/decisions/D-PUBLISHED001.yaml"
	draft = ".chroniclr/decisions/D-DRAFT0000001.yaml"
	added = ".chroniclr/questions/Q-ADDED0000001.yaml"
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
	r := newRepo(t)
	canonical := map[string]string{pub: "id: published\n", ".chroniclr/config.yaml": "schemaVersion: 1\n", "main.go": "package main\n"}
	main := r.state("", canonical)
	// A feature branch that added a draft, which a stacked branch builds on.
	featureFiles := with(canonical, draft, "id: draft\n")
	feature := r.state(main, featureFiles)

	cases := []struct {
		name   string
		before string
		files  map[string]string
		fail   bool
	}{
		{"adding a record", main, with(canonical, added, "id: added\n"), false},
		{"changing files that are not records", main, with(canonical, "main.go", "package main // changed\n", ".chroniclr/config.yaml", "schemaVersion: 1 # changed\n"), false},
		{"correcting a draft in a stacked change", feature, with(featureFiles, draft, "id: draft, corrected\n"), false},
		{"removing a draft in a stacked change", feature, with(featureFiles, draft, ""), false},
		{"changing a published record", main, with(canonical, pub, "id: rewritten\n"), true},
		{"removing a published record", main, with(canonical, pub, ""), true},
		{"renaming a published record", main, with(canonical, pub, "", ".chroniclr/decisions/D-RENAMED00001.yaml", "id: published\n"), true},
		{"changing a published record while adding one", main, with(canonical, pub, "id: rewritten\n", added, "id: added\n"), true},
		{"changing a published record in a stacked change", feature, with(featureFiles, pub, "id: rewritten\n"), true},
	}
	for _, c := range cases {
		after := r.state(c.before, c.files)
		code, out := r.check(main, c.before, after)
		if want := map[bool]int{false: 0, true: 1}[c.fail]; code != want {
			t.Errorf("%s: exit %d, want %d\n%s", c.name, code, want, out)
		}
		if c.fail && !strings.Contains(out, pub) {
			t.Errorf("%s: output does not name %s:\n%s", c.name, pub, out)
		}
	}
}

// A push that rewrites the canonical branch is compared with what the
// branch held before it, so a published record the new history lacks is
// caught even though no commit of the new history deletes it.
func TestPublishedRecordsCheckCatchesRewrittenHistory(t *testing.T) {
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
	tree := r.git("rev-parse", commit+"^{tree}")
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
	t.Run("the state after the change", func(t *testing.T) {
		r := newRepo(t)
		main := r.state("", map[string]string{pub: "id: published\n"})
		after := r.state(main, map[string]string{pub: "id: rewritten\n"})
		r.lose(after)
		if code, out := r.check(main, main, after); code != 2 {
			t.Fatalf("exit %d, want 2:\n%s", code, out)
		}
	})
	t.Run("the published state", func(t *testing.T) {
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
