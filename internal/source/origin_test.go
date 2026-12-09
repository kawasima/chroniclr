package source

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestParseRemote(t *testing.T) {
	t.Parallel()
	for remote, want := range map[string]string{
		"https://github.com/Me/App.git":          "github.com/me/app",
		"https://github.com/me/app":              "github.com/me/app",
		"git@github.com:me/app.git":              "github.com/me/app",
		"ssh://git@github.example.com:22/me/app": "github.example.com/me/app",
		"https://gitlab.com/group/sub/app.git":   "gitlab.com/group/sub/app",
		"/srv/git/app.git":                       "",
		"https://github.com/":                    "",
		"git@github.com:../x":                    "",
	} {
		got, ok := parseRemote(remote)
		if got != want || ok != (want != "") {
			t.Errorf("%s: %q %v, want %q", remote, got, ok, want)
		}
	}
}

// Review of PR #26: the origin is what the repository's own configuration
// names, whatever the user's settings give the remote or rewrite it to.
func TestTheOriginIsTheRepositorys(t *testing.T) {
	dir := t.TempDir()
	global := filepath.Join(dir, "global")
	os.WriteFile(global, []byte("[remote \"origin\"]\n\turl = https://github.com/global/repo\n[url \"https://mirror.example/gh/\"]\n\tinsteadOf = https://github.com/\n"), 0o644)
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	repo := filepath.Join(dir, "repo")
	for _, args := range [][]string{{"init", "-q", "--template=", repo}, {"-C", repo, "remote", "add", "origin", "https://github.com/Me/App.git"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	if got, ok := Origin(t.Context(), repo); got != "github.com/me/app" || !ok {
		t.Fatalf("got %q %v", got, ok)
	}
}
