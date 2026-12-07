// Package gitcmd runs Git for Chroniclr, which only reads from Git.
//
// Git takes much of what it answers from its environment: which repository
// and index to read (GIT_DIR, GIT_INDEX_FILE, GIT_WORK_TREE and more),
// settings given on a parent Git's command line (GIT_CONFIG_PARAMETERS), how
// to read a path (GIT_GLOB_PATHSPECS and its kin) and what to print on
// stderr (GIT_TRACE). A Git hook, or a shell a person set up, passes these
// on, so a command inheriting them answers about another repository, reads
// paths as patterns, or fails. What Chroniclr asks is always about the
// repository of the directory it names, so a command here inherits no Git
// variable but those that say where Git and the user's own settings are
// installed; the rest are set here. A variable Git adds later is left out
// too, so it needs no case of its own.
package gitcmd

import (
	"cmp"
	"os"
	"os/exec"
	"strings"
)

// installed are the Git variables kept: where Git's programs are, and which
// system and user files hold settings and attributes, as HOME does for the
// user's own. They name no repository, index or way to read a path.
var installed = []string{
	"GIT_EXEC_PATH",
	"GIT_CONFIG_GLOBAL",
	"GIT_CONFIG_SYSTEM",
	"GIT_CONFIG_NOSYSTEM",
	"GIT_ATTR_NOSYSTEM",
}

// set are the variables every command runs with. Chroniclr only reads, so a
// command must neither wait for nor take a lock another Git process holds,
// as status may to refresh the index; a path is a file, never a pattern: a
// file named ":(glob)x" is that file; and Git writes on stderr only what it
// could not do, with no trace a user's settings ask for, which these
// variables override.
var set = []string{"GIT_OPTIONAL_LOCKS=0", "GIT_LITERAL_PATHSPECS=1", "GIT_TRACE2=0", "GIT_TRACE2_PERF=0", "GIT_TRACE2_EVENT=0"}

// Folded returns the pathspec of the path rel, a directory with a trailing
// slash or "" for the top, read as a path, never a pattern, but without
// regard to case, and the variable a command given it must run with.
// Where the file system ignores case, Git's index can name a directory in
// another case than the directory has, and the name Chroniclr has for it
// may be either: a pathspec in one case leaves the files Git names in the
// other out. Magic is read only with GIT_LITERAL_PATHSPECS=0, so every
// pathspec of such a command spells out that it is literal.
func Folded(rel string) (spec, env string) {
	return ":(literal,icase)" + cmp.Or(rel, "."), "GIT_LITERAL_PATHSPECS=0"
}

// Command returns a command running git with args in dir, or the current
// directory when dir is "", in the environment described above.
func Command(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = Environ(os.Environ())
	return cmd
}

// Environ returns inherited without the Git variables a command must not
// inherit, followed by those every command runs with.
func Environ(inherited []string) []string {
	out := make([]string, 0, len(inherited)+len(set))
	for _, kv := range inherited {
		name, _, _ := strings.Cut(kv, "=")
		// Windows names variables without regard to case.
		if len(name) >= 4 && strings.EqualFold(name[:4], "GIT_") && !kept(name) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, set...)
}

func kept(name string) bool {
	for _, k := range installed {
		if strings.EqualFold(name, k) {
			return true
		}
	}
	return false
}
