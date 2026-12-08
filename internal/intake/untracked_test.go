package intake

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnUntrackedFileIsReadOnlyWhenItIsSmallAndRegular(t *testing.T) {
	t.Parallel()
	dir, outside := t.TempDir(), t.TempDir()
	write := func(dir, name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	secret := write(outside, "secret", "corp/secret#4")
	link := filepath.Join(dir, "link")
	if err := os.Symlink(secret, link); err != nil {
		t.Skip("no symbolic links here:", err)
	}
	for path, want := range map[string]string{
		write(dir, "notes", "me/app#1"): "me/app#1",
		link:                            "",
		write(dir, "large", strings.Repeat("x", untrackedLimit+1)): "",
	} {
		got, err := readUntracked(path)
		if err != nil || string(got) != want {
			t.Errorf("%s: %q %v", filepath.Base(path), got, err)
		}
	}
}
