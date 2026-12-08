package gitcmd

import (
	"slices"
	"testing"
)

// What a parent process passes on decides nothing: only the variables that
// say where Git and the user's settings are installed are kept, whatever
// their case, and every command runs with literal paths and no optional
// lock, whatever was inherited.
func TestEnvironKeepsNoGitVariableButWhereGitIsInstalled(t *testing.T) {
	got := Environ([]string{
		"HOME=/h", "PATH=/p", "GITHUB_TOKEN=t",
		"GIT_DIR=/other/.git", "git_index_file=/other/index", "GIT_WORK_TREE=/other",
		"GIT_CONFIG_PARAMETERS='core.ignorestat'='true'", "GIT_CONFIG_COUNT=1",
		"GIT_GLOB_PATHSPECS=1", "GIT_ICASE_PATHSPECS=1", "GIT_LITERAL_PATHSPECS=0",
		"GIT_TRACE=1", "GIT_OPTIONAL_LOCKS=1",
		"GIT_EXEC_PATH=/x", "GIT_CONFIG_GLOBAL=/g", "GIT_CONFIG_NOSYSTEM=1",
	})
	want := []string{
		"HOME=/h", "PATH=/p", "GITHUB_TOKEN=t",
		"GIT_EXEC_PATH=/x", "GIT_CONFIG_GLOBAL=/g", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_OPTIONAL_LOCKS=0", "GIT_ALLOW_PROTOCOL=", "GIT_LITERAL_PATHSPECS=1", "GIT_TRACE2=0", "GIT_TRACE2_PERF=0", "GIT_TRACE2_EVENT=0", "GIT_ADVICE=0", "LC_ALL=C",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}
