package worktree

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Design review of PR #27: comparing two snapshots reads nothing but what
// was gathered while the later one was taken, and changes neither.
func TestComparingReadsNothingAndChangesNoSnapshot(t *testing.T) {
	t.Parallel()
	top := repo(t)
	put(t, filepath.Join(top, "sub", "a"), "dirty\n")
	before, err := Take(t.Context(), top, nil)
	if err != nil {
		t.Fatal(err)
	}
	kept, _ := json.Marshal(before)
	put(t, filepath.Join(top, "sub", "a"), "dirty again\n")
	put(t, filepath.Join(top, "other"), "o2\n")
	run(t, top, "commit", "-qm", "o", "other")
	put(t, filepath.Join(top, "sub", "b"), "b2\n")
	now, err := take(t.Context(), top, "", before)
	if err != nil {
		t.Fatal(err)
	}
	c, err := now.gather(before)
	if err != nil {
		t.Fatal(err)
	}
	now.over()
	taken, _ := json.Marshal(now)
	if err := os.RemoveAll(top); err != nil {
		t.Fatal(err)
	}
	changed := compare(c)
	if got := slices.Sorted(func(yield func(string) bool) {
		for rel := range changed {
			yield(rel)
		}
	}); !slices.Equal(got, []string{"other", "sub/a", "sub/b"}) {
		t.Fatalf("got %v", got)
	}
	if after, _ := json.Marshal(before); string(after) != string(kept) {
		t.Errorf("comparing changed the earlier snapshot:\n%s\n%s", kept, after)
	}
	if after, _ := json.Marshal(now); string(after) != string(taken) {
		t.Errorf("comparing changed the later snapshot:\n%s\n%s", taken, after)
	}
}

// Review of PR #27: a file whose metadata had not settled is read again to
// be compared, and the snapshot keeps what that reading found, without the
// hash where its metadata have settled since: a file gone meanwhile is
// gone, and one written meanwhile holds its new metadata, so the next
// comparison does not report either again.
func TestWhatAFileIsComparedByIsWhatTheSnapshotKeeps(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		meddle func(path string)
	}{
		{"left alone", func(string) {}},
		{"gone", func(path string) { os.Remove(path) }},
		{"written", func(path string) { os.WriteFile(path, []byte("n2, longer\n"), 0o644) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			top := repo(t)
			path := filepath.Join(top, "n")
			put(t, path, "n1\n")
			then, err := Take(t.Context(), top, nil)
			if err != nil {
				t.Fatal(err)
			}
			then.Dirty = map[string]File{"n": other(identified(t, then, "n", false))}
			now, err := take(t.Context(), top, "", then)
			if err != nil {
				t.Fatal(err)
			}
			now.Dirty["n"] = identified(t, now, "n", true)
			now.meddle = func(rel string, attempt int) {
				if attempt == 0 {
					c.meddle(path)
				}
			}
			changed, err := compared(now, then)
			if err != nil || !changed["n"] {
				t.Fatalf("changed %v: %v", changed, err)
			}
			now.over()
			if f := now.Dirty["n"]; f.Sum != "" && f.Sum != "absent" {
				t.Errorf("kept the hash taken to compare: %v", f)
			}
			if changed, _ := since(t, top, now); slices.Contains(changed, "n") {
				t.Errorf("reported again: %v", changed)
			}
		})
	}
}

// Design review of PR #27: Git failing to compare a nested repository
// leaves what changed in it unknown, not the repository: every file under
// it is reported, and the snapshot keeps the repository, so the next
// comparison reports nothing more of it.
func TestANestedRepositoryThatCannotBeComparedIsReportedOnce(t *testing.T) {
	t.Parallel()
	top := repo(t)
	mod := filepath.Join(top, "mod")
	put(t, filepath.Join(mod, "a"), "1\n")
	run(t, mod, "init", "-q", "--template=")
	run(t, mod, "add", ".")
	run(t, mod, "commit", "-qm", "1")
	before, err := Take(t.Context(), top, nil)
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(mod, "a"), "2\n")
	run(t, mod, "commit", "-qam", "2")
	// The earlier commit is there, and its tree is not: Git cannot compare
	// the commits.
	tree := strings.TrimSpace(output(t, mod, "rev-parse", before.Nested["mod/"].Head+"^{tree}"))
	if err := os.Remove(filepath.Join(mod, ".git", "objects", tree[:2], tree[2:])); err != nil {
		t.Fatal(err)
	}
	changed, now := since(t, top, before)
	if !slices.Equal(changed, []string{"mod/"}) || len(now.holes()) > 0 {
		t.Fatalf("got %v, unknown %v", changed, now.holes())
	}
	if changed, _ := since(t, top, now); len(changed) > 0 {
		t.Fatalf("reported again: %v", changed)
	}
}

// output runs git in dir and returns what it printed.
func output(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}
