// Package gitcmd runs Git for Chroniclr, which only reads from Git, and
// holds what every such command may take for granted of what Git answers.
//
// Git takes much of what it answers from its environment and its settings.
// Some decide which repository it answers about; some spare it the work of
// looking, or decide for it which names are one file, and so decide what
// it finds; some make it run a program, fetch what the repository lacks or
// write. None of these is the repository's to decide for Chroniclr, and
// every command here runs without them. The settings that say what a file
// holds, modes, symbolic links, line endings, filters and attributes, are
// the repository's, and stay its own. How a command prints its answer is
// the caller's to fix: it asks for a form no setting changes, such as a
// plumbing command or one with -z, and for the encoding it reads.
package gitcmd

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"time"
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

// set are the variables every command runs with. Every other Git variable
// of the environment Chroniclr runs in is left out, those naming the
// repository, the index and settings given on a parent Git's command line
// included, and one Git adds later too, so it needs no case of its own.
//
// A command neither waits for nor takes a lock another Git process holds,
// as status may to refresh the index. It reads what the repository holds
// and nothing else: Git is allowed no transport, so an object a partial
// clone lacks is missing, not fetched, whatever Git's version. A path is a
// file, never a pattern: a file named ":(glob)x" is that file. Git writes
// on stderr only what it could not do, with no trace a user's settings ask
// for and no advice, in its own words, untranslated.
var set = []string{
	"GIT_OPTIONAL_LOCKS=0", "GIT_ALLOW_PROTOCOL=",
	"GIT_LITERAL_PATHSPECS=1",
	"GIT_TRACE2=0", "GIT_TRACE2_PERF=0", "GIT_TRACE2_EVENT=0", "GIT_ADVICE=0", "LC_ALL=C",
}

// settings are given to every command, before its own arguments.
//
// Git reads every file and directory it is asked about itself, taking
// nothing from a file system monitor (core.fsmonitor), a cache of
// untracked files (core.untrackedCache) or marks of files assumed
// unchanged that it would set (core.ignoreStat), and compares a file's
// stat data in full (core.trustctime, core.checkStat).
//
// Git names each file as the directory stores it and never takes two names
// for one (core.ignoreCase, core.precomposeUnicode): which names are one
// file is the file system's to say. The repository's rules then match a
// name as it is spelled.
//
// Git runs no hook (core.hooksPath), and writes no index file but one a
// command names itself (core.splitIndex), though reading a split index
// still freshens the time of its shared index file. It warns only of what
// it could not read, not of line endings it would change (core.safecrlf).
// The program a filter runs is still run, as part of what a file holds,
// and may do what it does.
var settings = []string{
	"-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-c", "core.ignoreStat=false",
	"-c", "core.trustctime=true", "-c", "core.checkStat=default",
	"-c", "core.ignoreCase=false", "-c", "core.precomposeUnicode=false",
	"-c", "core.hooksPath=" + os.DevNull, "-c", "core.splitIndex=false",
	"-c", "core.safecrlf=false",
}

// Command returns a command running git with args in dir, or the current
// directory when dir is "", in the environment and with the settings
// described above.
//
// Git may wait without end: on a FIFO where it reads a file, such as
// .gitignore, or on a filter that does not answer. The command is killed
// when ctx is done, on Unix with every process of the group it starts,
// its filters included, and waited for no longer than waitDelay after
// that, so that a process that left its group, or one Windows does not
// kill with Git, does not keep the caller waiting by holding Git's
// output open. Such a process may outlive the command.
func Command(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append(append([]string{}, settings...), args...)...)
	cmd.Dir = dir
	cmd.Env = Environ(os.Environ())
	cmd.WaitDelay = waitDelay
	group(cmd)
	return cmd
}

// waitDelay bounds how long a command killed, or one that exited, is
// waited for to close its output.
const waitDelay = time.Second

// Environ returns inherited without the Git variables a command must not
// inherit, followed by those every command runs with.
func Environ(inherited []string) []string {
	return append(Inherited(inherited), set...)
}

// Inherited returns env without any Git variable but those saying where Git
// and the user's settings are installed.
func Inherited(env []string) []string {
	out := make([]string, 0, len(env)+len(set))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		// Windows names variables without regard to case.
		if len(name) >= 4 && strings.EqualFold(name[:4], "GIT_") && !kept(name) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func kept(name string) bool {
	for _, k := range installed {
		if strings.EqualFold(name, k) {
			return true
		}
	}
	return false
}
