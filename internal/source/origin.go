package source

import (
	"net/url"
	"strings"

	"github.com/kawasima/chroniclr/internal/gitcmd"
)

// Origin returns the identity of the corpus at root: the host and path of
// its repository's origin remote, lowercased, such as
// github.com/owner/repo. It reports false when the origin cannot be
// established; then no source is permitted by default.
func Origin(root string) (string, bool) {
	out, err := gitcmd.Command(root, "remote", "get-url", "origin").Output()
	if err != nil {
		return "", false
	}
	return parseRemote(strings.TrimSpace(string(out)))
}

// parseRemote reads a Git remote URL, in URL form or in the scp-like form
// host:path, as host/path.
func parseRemote(remote string) (string, bool) {
	var host, path string
	if u, err := url.Parse(remote); err == nil && u.Scheme != "" && u.Host != "" {
		host, path = u.Hostname(), u.Path
	} else if at := strings.Index(remote, ":"); at > 0 && !strings.Contains(remote[:at], "/") {
		host, path = remote[:at], remote[at+1:]
		if i := strings.LastIndex(host, "@"); i >= 0 {
			host = host[i+1:]
		}
	} else {
		return "", false
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	if host == "" || path == "" || strings.Contains(path, "..") {
		return "", false
	}
	return strings.ToLower(host + "/" + path), true
}
