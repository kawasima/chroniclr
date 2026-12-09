package session

import (
	"os"
	"path/filepath"
	"testing"
)

// Two paths to one directory are one repository, whatever spells them:
// through a symbolic link, and in another case where the file system
// folds case. Another directory is another repository, and a directory
// that cannot be looked at keeps the path given.
func TestRootIsTheDirectoryNotItsSpelling(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(dir, "Repo")
	other := filepath.Join(dir, "Other")
	os.Mkdir(repo, 0o755)
	os.Mkdir(other, 0o755)
	var s State
	s.Work.Meet(t.Context(), repo)
	spellings := []string{repo}
	if err := os.Symlink(repo, filepath.Join(dir, "link")); err == nil {
		spellings = append(spellings, filepath.Join(dir, "link"))
	}
	if _, err := os.Stat(filepath.Join(dir, "rEPO")); err == nil {
		spellings = append(spellings, filepath.Join(dir, "rEPO"))
	} else if os.Getenv("CHRONICLR_CASEFOLD") != "" {
		t.Fatal(err)
	}
	for _, p := range spellings {
		if got := s.Root(p); got != repo {
			t.Errorf("Root(%s) = %s, want %s", p, got, repo)
		}
	}
	for _, p := range []string{other, filepath.Join(dir, "gone")} {
		if got := s.Root(p); got != p {
			t.Errorf("Root(%s) = %s", p, got)
		}
	}
}

// A key leads to the directory it was made for as long as it is kept: a
// repository first met through a link is kept under where the link led,
// so pointing the link at another repository, or removing it, neither
// moves the key nor merges the two.
func TestRootOutlivesTheLinkItWasMetThrough(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a, b, link := filepath.Join(dir, "repo-a"), filepath.Join(dir, "repo-b"), filepath.Join(dir, "current")
	os.Mkdir(a, 0o755)
	os.Mkdir(b, 0o755)
	if err := os.Symlink(a, link); err != nil {
		t.Skip(err)
	}
	var s State
	key := s.Root(link)
	s.Work.Meet(t.Context(), key)
	if key != a {
		t.Fatalf("met through the link, kept under %s, want %s", key, a)
	}
	os.Remove(link)
	if got := s.Root(a); got != a {
		t.Errorf("after the link was removed, Root(%s) = %s", a, got)
	}
	os.Symlink(b, link)
	if got := s.Root(link); got != b {
		t.Errorf("after the link was pointed at %s, Root(link) = %s", b, got)
	}
	if got := s.Root(a); got != a {
		t.Errorf("Root(%s) = %s", a, got)
	}
	// A link put in place of the directory a key was made for leads
	// elsewhere, and the key is not that directory's.
	os.Rename(a, filepath.Join(dir, "repo-old"))
	os.Symlink(b, a)
	if got := s.Root(b); got != b {
		t.Errorf("after %s was replaced by a link to %s, Root(%s) = %s", a, b, b, got)
	}
}
