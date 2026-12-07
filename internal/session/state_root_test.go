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
	dir := t.TempDir()
	repo := filepath.Join(dir, "Repo")
	other := filepath.Join(dir, "Other")
	os.Mkdir(repo, 0o755)
	os.Mkdir(other, 0o755)
	var s State
	s.Work.Meet(repo)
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
