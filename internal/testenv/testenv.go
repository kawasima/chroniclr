// Package testenv sets up what the tests of a package that runs Git share:
// the Git settings every Git process of the test binary reads, and a
// session of each test's own.
package testenv

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/kawasima/chroniclr/internal/gitcmd"
)

// Git sets up the Git every process of the test binary runs, the tests'
// own standing for the person's and Chroniclr's alike, and returns a
// function that removes it. No Git variable the binary was started with
// but those gitcmd keeps is passed on, and Git reads none of the system's
// or the user's settings, attributes or rules of files to ignore, which
// would make a test pass for one person and fail for another: it reads a
// file of settings a person may have that change nothing Chroniclr finds,
// whatever form they make Git answer in, and names files of attributes
// and rules that are not there.
// Their hooks append their name to the file hooks-ran of the repository's
// Git directory, so that one run by Chroniclr's Git changes it.
//
// Settings that change what a file holds, or how Git spares itself the
// work of looking, are a test's own to set, in its repository.
func Git() func() {
	dir, err := os.MkdirTemp("", "chroniclr-git-")
	if err != nil {
		panic(err)
	}
	hooks := filepath.Join(dir, "hooks")
	os.Mkdir(hooks, 0o755)
	for _, h := range []string{"post-index-change", "reference-transaction"} {
		script := "#!/bin/sh\ncat >/dev/null 2>&1 || :\necho " + h + " >> .git/hooks-ran 2>/dev/null || :\n"
		if err := os.WriteFile(filepath.Join(hooks, h), []byte(script), 0o755); err != nil {
			panic(err)
		}
	}
	config := filepath.Join(dir, "config")
	settings := fmt.Sprintf(`[core]
	hooksPath = %s
	attributesFile = %s
	excludesFile = %s
	quotePath = true
[status]
	showUntrackedFiles = no
	relativePaths = true
	renames = copies
[diff]
	relative = true
	noprefix = true
	renames = copies
	external = false
[log]
	showSignature = true
[i18n]
	logOutputEncoding = ISO-8859-1
[color]
	ui = always
`, filepath.ToSlash(hooks), filepath.ToSlash(filepath.Join(dir, "attributes")), filepath.ToSlash(filepath.Join(dir, "ignore")))
	if err := os.WriteFile(config, []byte(settings), 0o644); err != nil {
		panic(err)
	}
	kept := map[string]bool{}
	for _, kv := range gitcmd.Inherited(os.Environ()) {
		kept[kv] = true
	}
	for _, kv := range os.Environ() {
		if !kept[kv] {
			name, _, _ := strings.Cut(kv, "=")
			os.Unsetenv(name)
		}
	}
	os.Setenv("GIT_CONFIG_GLOBAL", config)
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	os.Setenv("GIT_ATTR_NOSYSTEM", "1")
	return func() { os.RemoveAll(dir) }
}

var (
	sessions   sync.Map // test and name to session ID
	sessionSeq atomic.Int64
	unsafeInID = regexp.MustCompile(`[^A-Za-z0-9_-]`)
)

// SessionID returns the session of test t named name, its own whatever the
// test is named and however often it runs in the process: a sequence
// number makes it so, and the test's name only helps a person reading it.
func SessionID(t *testing.T, name string) string {
	type key struct {
		t    *testing.T
		name string
	}
	id := fmt.Sprintf("%d-%s", sessionSeq.Add(1), unsafeInID.ReplaceAllString(t.Name()+"-"+name, "_"))
	if len(id) > 128 {
		id = id[:128]
	}
	got, _ := sessions.LoadOrStore(key{t, name}, id)
	return got.(string)
}
