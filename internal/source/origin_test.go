package source

import "testing"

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
