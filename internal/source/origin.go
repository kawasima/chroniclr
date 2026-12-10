package source

import (
	"context"
	"net/url"
	"strings"

	"github.com/kawasima/chroniclr/internal/gitcmd"
)

// Origin returns the identity of the corpus at root: the host and path of
// its repository's origin remote, lowercased, such as
// github.com/owner/repo. It reports false when the origin cannot be
// established; then no source is permitted by default.
//
// The origin is the repository's: the first URL its own configuration
// gives the remote, with what that includes. A URL the user's or the
// system's settings give it, or a rewrite of it (url.<base>.insteadOf),
// says how this user reaches the repository, not which it is, and would
// give one repository another identity for each user.
func Origin(ctx context.Context, root string) (string, bool) {
	out, err := gitcmd.Command(ctx, root, "config", "--local", "--includes", "--null", "--get-all", "remote.origin.url").Output()
	if err != nil {
		return "", false
	}
	url, _, _ := strings.Cut(string(out), "\x00")
	return parseRemote(strings.TrimSpace(url))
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
