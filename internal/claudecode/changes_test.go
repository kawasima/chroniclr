package claudecode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/render"
	"github.com/kawasima/chroniclr/internal/session"
	"github.com/kawasima/chroniclr/internal/testenv"
)

// gitFixture is fixture in a Git repository with src/ast/Node.java and
// src/util/Strings.java committed. The repository is made once and copied:
// Git would take three processes per test.
func gitFixture(t *testing.T) string {
	t.Helper()
	gitTemplate.once.Do(func() {
		dir, err := os.MkdirTemp("", "chroniclr-git-fixture-")
		if err != nil {
			t.Fatal(err)
		}
		gitTemplate.dir = dir
		writeFixture(t, dir)
		for _, f := range []string{"src/ast/Node.java", "src/util/Strings.java"} {
			write(t, dir, f, "class X {}\n")
		}
		git(t, dir, "init", "-q", "--template=")
		git(t, dir, "add", ".")
		git(t, dir, "commit", "-qm", "init")
	})
	root := canonicalTemp(t)
	if err := os.CopyFS(root, os.DirFS(gitTemplate.dir)); err != nil {
		t.Fatal(err)
	}
	return root
}

var gitTemplate struct {
	once sync.Once
	dir  string
}

// TestMain keeps session state in one directory for the package; each test
// has a session of its own (testenv.SessionID), so tests run in parallel.
func TestMain(m *testing.M) {
	state, err := os.MkdirTemp("", "chroniclr-state-")
	if err != nil {
		panic(err)
	}
	os.Setenv("CHRONICLR_STATE_DIR", state)
	os.Setenv("CHRONICLR_CACHE_DIR", filepath.Join(state, "cache"))
	os.Setenv("CHRONICLR_CONFIG_DIR", filepath.Join(state, "config"))
	done := testenv.Git()
	code := m.Run()
	done()
	os.RemoveAll(state)
	if gitTemplate.dir != "" {
		os.RemoveAll(gitTemplate.dir)
	}
	os.Exit(code)
}

func git(t *testing.T, root string, args ...string) {
	t.Helper()
	// No maintenance in the background: a fixture is copied while it runs.
	cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
		"-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func write(t *testing.T, root, rel, text string) {
	t.Helper()
	path := filepath.Join(root, rel)
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// shell fires PostToolUse for a Bash command that printed stdout.
func shell(t *testing.T, root string, fields map[string]any, command, stdout string) string {
	f := map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash",
		"tool_input": map[string]any{"command": command}, "tool_response": map[string]any{"stdout": stdout}}
	for k, v := range fields {
		f[k] = v
	}
	o, _ := fire(t, root, f)
	return o.HookSpecificOutput.AdditionalContext
}

func start(t *testing.T, root string) {
	fire(t, root, map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
	prompt(t, root)
}

// Issue #5: a file changed by a shell command is checked after the command
// and before the turn ends, whatever the command looked like.
func TestShellEditsAreCheckedAfterTheCommandAndAtStop(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	write(t, root, "src/ast/Node.java", "class Changed {}\n")
	ctx := shell(t, root, nil, "python3 - <<'PY'\nrewrite()\nPY", "")
	if !strings.Contains(ctx, "files observed to change in the working tree") || !strings.Contains(ctx, preferredID) ||
		!strings.Contains(ctx, "(changed: src/ast/Node.java)") || strings.Contains(ctx, "- "+precedentID) {
		t.Fatalf("change not told:\n%s", ctx)
	}
	if ctx := shell(t, root, nil, "ls", ""); ctx != "" {
		t.Fatalf("an unchanged tree was told again:\n%s", ctx)
	}
	o := stop(t, root)
	if o.Decision != "block" || !strings.Contains(o.Reason, StopChangeHeading) || !strings.Contains(o.Reason, preferredID) ||
		!strings.Contains(o.Reason, "Do not invent a decision") {
		t.Fatalf("stop did not name the unread decision: %+v", o)
	}
	if o := stop(t, root); o.Decision != "" {
		t.Fatal("stopped twice in one turn")
	}
}

func TestShellEditAfterReadingIsOnlyAskedToBeRecorded(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	explainAll(t, root, preferredID)
	write(t, root, "src/ast/Node.java", "class Changed {}\n")
	if ctx := shell(t, root, nil, "sed -i '' s/X/Changed/ src/ast/Node.java", ""); strings.Contains(ctx, "files observed to change in the working tree") {
		t.Fatalf("told about a decision already read:\n%s", ctx)
	}
	o := stop(t, root)
	if o.Decision != "block" || strings.Contains(o.Reason, StopChangeHeading) || !strings.Contains(o.Reason, "Do not invent a decision") {
		t.Fatalf("unexpected stop: %+v", o)
	}
}

func TestChangesBeforeTheTurnAndInTheCorpusAreNotCode(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	write(t, root, "src/ast/Node.java", "class DirtyBefore {}\n")
	start(t, root)
	write(t, root, ".chroniclr/notes.txt", "x")
	shell(t, root, nil, "chroniclr record", "")
	if o := stop(t, root); o.Decision != "" {
		t.Fatalf("a turn that changed no code was asked: %+v", o)
	}
}

func TestCommittedChangesAreSeen(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	write(t, root, "src/ast/Node.java", "class Committed {}\n")
	git(t, root, "commit", "-qam", "change")
	if o := stop(t, root); o.Decision != "block" || !strings.Contains(o.Reason, preferredID) {
		t.Fatalf("a change committed during the turn was missed: %+v", o)
	}
}

// Issue #15: a turn that only commits the changes an earlier turn was asked
// about changed no code, and is not asked again.
func TestCommittingChangesAlreadyAskedAboutIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	write(t, root, "src/ast/Node.java", "class Changed {}\n")
	if o := stop(t, root); o.Decision != "block" {
		t.Fatalf("the edit was not asked about: %+v", o)
	}
	prompt(t, root)
	git(t, root, "commit", "-qam", "change")
	shell(t, root, nil, "git commit -qam change", "")
	if o := stop(t, root); o.Decision != "" {
		t.Fatalf("asked again for a commit: %+v", o)
	}
}

// Review of PR #18: committing the user's own edits from before the turn
// writes no code, so the turn is not asked.
func TestCommittingTheUsersEditsIsNotAsked(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	write(t, root, "src/ast/Node.java", "class UserChange {}\n")
	start(t, root)
	git(t, root, "commit", "-qam", "user change")
	shell(t, root, nil, "git commit -qam 'user change'", "")
	if o := stop(t, root); o.Decision != "" {
		t.Fatalf("asked for the user's change: %+v", o)
	}
}

func TestFilesNamedInACommandAreToldLikeARead(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	ctx := shell(t, root, nil, "cat src/ast/Node.java | head -5", "class X {}\n")
	if !strings.Contains(ctx, "recorded decisions cover src/ast/Node.java") || !strings.Contains(ctx, preferredID) {
		t.Fatalf("named file not told:\n%s", ctx)
	}
	if ctx := shell(t, root, nil, "cat src/ast/Node.java", ""); ctx != "" {
		t.Fatalf("told twice:\n%s", ctx)
	}
}

// Issue #5: a subagent has a context of its own. What the main agent read
// does not let a subagent edit, and what a subagent read is forgotten when
// it stops.
func TestSubagentsReadInTheirOwnContext(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	sub := map[string]any{"agent_id": "a1"}
	subEdit := func() hookOut {
		o, _ := fire(t, root, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Edit", "agent_id": "a1",
			"tool_input": map[string]any{"file_path": filepath.Join(root, "src/ast/Node.java")}})
		return o
	}
	explainAll(t, root, preferredID)
	if !denied(subEdit()) {
		t.Fatal("the main agent's reading let a subagent edit")
	}
	shell(t, root, sub, "chroniclr explain "+preferredID, summary(t, root, preferredID))
	if o := subEdit(); denied(o) {
		t.Fatalf("subagent blocked after reading: %+v", o)
	}
	fire(t, root, map[string]any{"hook_event_name": "SubagentStop", "agent_id": "a1"})
	if !denied(subEdit()) {
		t.Fatal("a stopped subagent's reading was kept")
	}
}

// Issue #5: a change cannot be traced to the context that made it, so the
// end of a turn accepts a decision that a subagent read during the turn.
func TestStopAcceptsWhatASubagentReadInTheTurn(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	sub := map[string]any{"agent_id": "a1"}
	shell(t, root, sub, "chroniclr explain "+preferredID, summary(t, root, preferredID))
	write(t, root, "src/ast/Node.java", "class BySubagent {}\n")
	if ctx := shell(t, root, sub, "sed -i '' s/X/Y/ src/ast/Node.java", ""); strings.Contains(ctx, "files observed to change in the working tree") {
		t.Fatalf("subagent told about what it read:\n%s", ctx)
	}
	fire(t, root, map[string]any{"hook_event_name": "SubagentStop", "agent_id": "a1"})
	if o := stop(t, root); o.Decision != "block" || strings.Contains(o.Reason, StopChangeHeading) {
		t.Fatalf("unexpected stop: %+v", o)
	}
	// The next turn starts over.
	prompt(t, root)
	write(t, root, "src/ast/Node.java", "class Again {}\n")
	if o := stop(t, root); !strings.Contains(o.Reason, StopChangeHeading) {
		t.Fatalf("a reading from an earlier turn was counted: %+v", o)
	}
}

// rooted is how an agent in cwd reaches the corpus at root.
func rooted(cwd, root string) render.Invocation { return render.NewInvocation(cwd, root, true) }

// preShell fires PreToolUse for a Bash command.
func preShell(t *testing.T, cwd string, fields map[string]any, command string) {
	f := map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Bash", "tool_input": map[string]any{"command": command}}
	for k, v := range fields {
		f[k] = v
	}
	fire(t, cwd, f)
}

// Issue #6, reviews of PR #22: across hooks, with the working tree
// observed and the session's state kept between them, a check after a
// change tells a decision for each change of a file it covers and asks the
// agent to judge whether it bears on it; a command that changed nothing
// tells nothing; a decision told is still unread, so the next turn's edit
// requires it until its summary is read; and once read, it is not told for
// later changes. An edit asks nothing of the kind.
func TestAChecksToldDecisionsFollowTheChangesAcrossHooks(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	const node = "src/ast/Node.java"
	judged := func(out string) bool {
		return strings.Contains(out, ChangeReadingWhich) && strings.Contains(out, ChangeReadingLeft)
	}
	if out := edit(t, root, node).HookSpecificOutput.PermissionDecisionReason; !strings.Contains(out, preferredID) ||
		strings.Contains(out, ChangeReadingWhich) || strings.Contains(out, ChangeReadingLeft) {
		t.Fatalf("the edit's refusal:\n%s", out)
	}
	for i, step := range []struct {
		change string
		told   bool
	}{{"class A {}\n", true}, {"", false}, {"class B {}\n", true}} {
		if step.change != "" {
			write(t, root, node, step.change)
		}
		out := shell(t, root, nil, "true", "")
		if strings.Contains(out, "- "+preferredID) != step.told || step.told && !judged(out) {
			t.Fatalf("command %d told %s: %v, want %v:\n%s", i, preferredID, !step.told, step.told, out)
		}
	}
	if out := stop(t, root).Reason; !strings.Contains(out, "- "+preferredID) || !judged(out) {
		t.Fatalf("the end of the turn:\n%s", out)
	}
	prompt(t, root)
	if !denied(edit(t, root, node)) {
		t.Fatal("a decision told after a change counted as read")
	}
	explainAll(t, root, preferredID)
	if o := edit(t, root, node); denied(o) {
		t.Fatalf("the edit is still refused once the summary was read: %s", o.HookSpecificOutput.PermissionDecisionReason)
	}
	write(t, root, node, "class C {}\n")
	if out := shell(t, root, nil, "true", ""); strings.Contains(out, "- "+preferredID) {
		t.Fatalf("a decision read was told for a later change:\n%s", out)
	}
}

// Review of PR #10, P1-1: a change observed by one agent's command is still
// checked against the agent that has not read the decision.
func TestAChangeObservedByAnotherAgentIsStillCheckedForEach(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	a, b := map[string]any{"agent_id": "a"}, map[string]any{"agent_id": "b"}
	shell(t, root, b, "chroniclr explain "+preferredID, summary(t, root, preferredID))
	write(t, root, "src/ast/Node.java", "class ByA {}\n") // a's command is still running
	if ctx := shell(t, root, b, "ls", ""); strings.Contains(ctx, ShellChangeHeading) {
		t.Fatalf("b, which read the decision, was told:\n%s", ctx)
	}
	if ctx := shell(t, root, a, "sed -i '' s/X/ByA/ src/ast/Node.java", ""); !strings.Contains(ctx, ShellChangeHeading) || !strings.Contains(ctx, preferredID) {
		t.Fatalf("a lost its check to b's observation:\n%s", ctx)
	}
	if ctx := shell(t, root, a, "ls", ""); ctx != "" {
		t.Fatalf("a was told twice:\n%s", ctx)
	}
}

// Review of PR #10, P1-2: a repository first reached through a Bash command
// is watched from before that command.
func TestARepositoryNamedInACommandIsWatchedFromThatCommand(t *testing.T) {
	t.Parallel()
	here := gitFixture(t)
	there := gitFixture(t)
	start(t, here)
	target := filepath.Join(there, "src/ast/Node.java")
	cmd := "python3 rewrite.py " + target
	preShell(t, here, nil, cmd)
	write(t, there, "src/ast/Node.java", "class Rewritten {}\n")
	ctx := shell(t, here, nil, cmd, "")
	if !strings.Contains(ctx, ShellChangeHeading) || !strings.Contains(ctx, rooted(here, there).Cmd("explain")+" <ID>") {
		t.Fatalf("change in the other repository not told with its corpus:\n%s", ctx)
	}
	// The same command named the file, so it was told as read too.
	if !strings.Contains(ctx, "recorded decisions cover") {
		t.Fatalf("named file not told:\n%s", ctx)
	}
}

// Review of PR #10, P1-3: changes in two corpora are told per corpus, each
// with the commands that reach it, and files are named so that they can
// be told apart.
func TestChangesInTwoCorporaAreToldPerCorpus(t *testing.T) {
	t.Parallel()
	here := gitFixture(t)
	there := gitFixture(t)
	start(t, here)
	preShell(t, here, nil, "cat "+filepath.Join(there, "src/util/Strings.java"))
	write(t, here, "src/ast/Node.java", "class A {}\n")
	write(t, there, "src/ast/Node.java", "class B {}\n")
	ctx := shell(t, here, nil, "./generate.sh", "")
	hereAt := strings.Index(ctx, "(decisions recorded in "+render.PathWord(here)+")")
	thereAt := strings.Index(ctx, "(decisions recorded in "+render.PathWord(there)+")")
	if hereAt < 0 || thereAt < 0 {
		t.Fatalf("corpora not told apart:\n%s", ctx)
	}
	first, second := ctx[:thereAt], ctx[thereAt:]
	if hereAt > thereAt {
		first, second = ctx[:hereAt], ctx[hereAt:]
	}
	for _, part := range []string{first, second} {
		if strings.Count(part, "explain <ID>") != 1 {
			t.Fatalf("each corpus needs its own explain command:\n%s", ctx)
		}
	}
	if !strings.Contains(ctx, rooted(here, there).Cmd("explain")+" <ID>") || !strings.Contains(ctx, "(changed: "+filepath.ToSlash(filepath.Join(there, "src/ast/Node.java"))+")") ||
		!strings.Contains(ctx, "(changed: src/ast/Node.java)") {
		t.Fatalf("commands or files do not reach their corpus:\n%s", ctx)
	}
	o := stop(t, here)
	if !strings.Contains(o.Reason, "(decisions recorded in "+render.PathWord(there)+")") || !strings.Contains(o.Reason, "(decisions recorded in "+render.PathWord(here)+")") {
		t.Fatalf("stop does not tell corpora apart:\n%s", o.Reason)
	}
}

// Review of PR #10, P1-4: a command that failed is checked too, and its
// output never counts as an explanation.
func TestAFailedCommandIsChecked(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	write(t, root, "src/ast/Node.java", "class Half {}\n")
	o, _ := fire(t, root, map[string]any{"hook_event_name": "PostToolUseFailure", "tool_name": "Bash",
		"tool_input": map[string]any{"command": "python3 rewrite.py && go test ./..."}, "error": "exit status 1"})
	if !strings.Contains(o.HookSpecificOutput.AdditionalContext, ShellChangeHeading) {
		t.Fatalf("failed command not checked: %+v", o)
	}
	var raw map[string]map[string]any
	_, out := fire(t, root, map[string]any{"hook_event_name": "PostToolUseFailure", "tool_name": "Bash",
		"tool_input": map[string]any{"command": "cat src/util/Strings.java"}, "error": "exit status 1"})
	json.Unmarshal([]byte(out), &raw)
	if raw["hookSpecificOutput"]["hookEventName"] != "PostToolUseFailure" {
		t.Fatalf("wrong event name: %s", out)
	}
}

// Review of PR #10, P2-2: a check that could not be done is done again.
func TestAChangeIsNotLostWhenTheCorpusCannotBeRead(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	write(t, root, "src/ast/Node.java", "class Changed {}\n")
	dir := filepath.Join(root, ".chroniclr", "decisions")
	os.Chmod(dir, 0)
	ctx := shell(t, root, nil, "gen", "")
	os.Chmod(dir, 0o755)
	if strings.Contains(ctx, ShellChangeHeading) {
		t.Skip("the corpus could still be read (running as root?)")
	}
	if ctx := shell(t, root, nil, "ls", ""); !strings.Contains(ctx, preferredID) {
		t.Fatalf("the change was lost:\n%s", ctx)
	}
}

// Review of PR #10: a file changed and restored during the turn is still
// named at its end; it was changed without the decision being read.
func TestAChangeUndoneLaterInTheTurnIsStillNamed(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	write(t, root, "src/ast/Node.java", "class Changed {}\n")
	shell(t, root, nil, "gen", "")
	write(t, root, "src/ast/Node.java", "class X {}\n")
	shell(t, root, nil, "git checkout src/ast/Node.java", "")
	if o := stop(t, root); !strings.Contains(o.Reason, preferredID) {
		t.Fatalf("undone change not named: %+v", o)
	}
}

// Review of PR #10: a list of changes cut short reaches every decision it
// does not show. Its decisions cover different files, so no one command
// lists the rest: they are named.
func TestEveryUnreadDecisionOfALongListIsReached(t *testing.T) {
	t.Parallel()
	here := gitFixture(t)
	there := gitFixture(t)
	// Fifteen files, each under a required decision of its own: more than
	// one list shows, though no file needs more than one.
	for i := range 15 {
		id := fmt.Sprintf("D-00000000%04d", i)
		q := fmt.Sprintf("Q-00000000%04d", i)
		mustCreate(t, there, q, &decision.Question{ID: q, Text: "q", Recorded: rec})
		d := newDecision(id, decision.ForceRequired, fmt.Sprintf("src/hot/F%d.java", i))
		d.Question = q
		mustCreate(t, there, id, d)
	}
	start(t, here)
	preShell(t, here, nil, "cat "+filepath.Join(there, "src/util/Strings.java"))
	for i := range 15 {
		write(t, there, fmt.Sprintf("src/hot/F%d.java", i), "x")
	}
	ctx := shell(t, here, nil, "gen", "")
	if !strings.Contains(ctx, "and 5 more: D-000000000010, D-000000000011, D-000000000012, D-000000000013, D-000000000014\n") ||
		!strings.Contains(ctx, rooted(here, there).Cmd("explain")+" <ID>") {
		t.Fatalf("rest not reachable:\n%s", ctx)
	}
	// Everything was reached: the check is done.
	if ctx := shell(t, here, nil, "ls", ""); ctx != "" {
		t.Fatalf("told again:\n%s", ctx)
	}
}

// Review of PR #10: the same decision ID in two checkouts with different
// content is told for each, with its own corpus.
func TestTheSameIDInTwoCorporaIsToldForEach(t *testing.T) {
	t.Parallel()
	here := gitFixture(t)
	there := gitFixture(t)
	mustCreate(t, there, "A-0000000000A1", &decision.Annotation{ID: "A-0000000000A1", Target: decision.Target{Decision: preferredID}, Text: "Only here.",
		Provenance: decision.Provenance{AssertedBy: "human", RecordedBy: "human", Extraction: "observation", Source: "test:fixture"}, Recorded: rec})
	start(t, here)
	explainAll(t, here, preferredID)
	preShell(t, here, nil, "cat "+filepath.Join(there, "src/util/Strings.java"))
	write(t, here, "src/ast/Node.java", "class A {}\n")
	write(t, there, "src/ast/Node.java", "class B {}\n")
	ctx := shell(t, here, nil, "gen", "")
	if strings.Count(ctx, "- "+preferredID) != 1 || !strings.Contains(ctx, "(decisions recorded in "+render.PathWord(there)+")") {
		t.Fatalf("expected only the other corpus's version as unread:\n%s", ctx)
	}
}

// Review of PR #10: what the main agent read during the turn stops counting
// once its context is compacted.
func TestCompactionForgetsWhatTheTurnRead(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	explainAll(t, root, preferredID)
	write(t, root, "src/ast/Node.java", "class Changed {}\n")
	fire(t, root, map[string]any{"hook_event_name": "SessionStart", "source": "compact"})
	if o := stop(t, root); !strings.Contains(o.Reason, preferredID) {
		t.Fatalf("a reading lost in compaction still counted: %+v", o)
	}
}

// Two paths to one repository are one repository: its working tree is
// watched once and its changes are told once.
func TestTwoPathsToOneRepositoryAreOne(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Skip(err)
	}
	start(t, root)
	fire(t, link, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Read",
		"tool_input": map[string]any{"file_path": filepath.Join(link, "src/util/Strings.java")}})
	write(t, root, "src/ast/Node.java", "class C {}\n")
	ctx := shell(t, link, nil, "gen", "")
	if strings.Count(ctx, ShellChangeHeading) != 1 || strings.Contains(ctx, "--root") {
		t.Fatalf("one repository told as two, or as another:\n%s", ctx)
	}
}

// A list and what to do with it arrive together or not at all.
func TestAListNeverArrivesWithoutItsInstructions(t *testing.T) {
	t.Parallel()
	n := &notice{limit: 120}
	k, _ := n.list("Heading:", []string{"- one", "- two"}, nil, "all", strings.Repeat("x", 100))
	if k != 0 || n.String() != "" {
		t.Fatalf("list delivered without room for its trailer: %d %q", k, n.String())
	}
	n = &notice{limit: 200}
	if k, _ := n.list("Heading:", []string{"- one", "- two"}, nil, "all", "Run it."); k != 2 || !strings.HasSuffix(n.String(), "\nRun it.") {
		t.Fatalf("got %d %q", k, n.String())
	}
}

// After a change, the agent is told of record files that could not be
// read with the decisions, since a decision may cover the change without
// being listed.
func TestACheckAfterAChangeTellsRecordFilesThatCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"decisions/D-0000000000X1.yaml", "withdrawals/W-0000000000X1.yaml", "annotations/A-0000000000X1.yaml"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			root := fixture(t)
			broken := filepath.Join(root, ".chroniclr", filepath.FromSlash(file))
			os.MkdirAll(filepath.Dir(broken), 0o755)
			os.WriteFile(broken, []byte("id: [\n"), 0o644)
			s := &session.State{Work: session.Work{Trees: map[string]*session.Tree{
				root: {Met: true, Seq: 1, Changed: map[string]uint64{"src/ast/Node.java": 1}},
			}}}
			s.Context.Decisions = map[string]session.Seen{}
			n := &notice{limit: HookBudget}
			h := &handler{input: &Input{Cwd: root}}
			h.checkChanges(s, n, map[string]bool{root: true}, audience{ctx: &s.Context, read: s.ExplainedByAnyone, heading: "Heading", howToRead: "and check."}, nil)
			for _, want := range []string{"- " + preferredID, "could not read 1 record file"} {
				if !strings.Contains(n.String(), want) {
					t.Fatalf("missing %q:\n%s", want, n.String())
				}
			}
		})
	}
}

// A subagent's compaction forgets what that subagent read, not what the
// main agent read.
func TestASubagentCompactionResetsOnlyItsContext(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	explainAll(t, root, preferredID)
	sub := map[string]any{"agent_id": "a1"}
	shell(t, root, sub, "chroniclr explain "+preferredID, summary(t, root, preferredID))
	fire(t, root, map[string]any{"hook_event_name": "SessionStart", "source": "compact", "agent_id": "a1"})
	if denied(edit(t, root, "src/ast/Node.java")) {
		t.Fatal("the main agent lost what it read")
	}
	o, _ := fire(t, root, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Edit", "agent_id": "a1",
		"tool_input": map[string]any{"file_path": filepath.Join(root, "src/ast/Node.java")}})
	if !denied(o) {
		t.Fatal("the subagent kept what it read across its compaction")
	}
}

// Review of PR #10, second round: a check made while a decision file could
// not be read is not done. It is done again once the file can be read, and
// tells only what it has not told.
func TestAChangeIsCheckedAgainOnceTheRecordsCanBeRead(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	const other, q = "D-0000000000P2", "Q-0000000000Q2"
	mustCreate(t, root, q, &decision.Question{ID: q, Text: "q", Recorded: rec})
	d := newDecision(other, decision.ForcePreferred, "src/ast/**")
	d.Question = q
	mustCreate(t, root, other, d)
	start(t, root)
	path := filepath.Join(root, ".chroniclr", "decisions", other+".yaml")
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(path, []byte("id: [\n"), 0o644)
	write(t, root, "src/ast/Node.java", "x")
	ctx := shell(t, root, nil, "gen", "")
	if !strings.Contains(ctx, preferredID) || !strings.Contains(ctx, "could not read 1") || strings.Contains(ctx, "- "+other) {
		t.Fatalf("incomplete check not told as such:\n%s", ctx)
	}
	os.WriteFile(path, good, 0o644)
	ctx = shell(t, root, nil, "ls", "")
	if !strings.Contains(ctx, "- "+other) || strings.Contains(ctx, "- "+preferredID) {
		t.Fatalf("the check was not done again, or told again what it had told:\n%s", ctx)
	}
	if ctx := shell(t, root, nil, "ls", ""); ctx != "" {
		t.Fatalf("a complete check was done again:\n%s", ctx)
	}
}

// A list cut short by the budget reaches only what it shows or names; what
// it does not reach was not told.
func TestAListReachesOnlyWhatItNames(t *testing.T) {
	t.Parallel()
	var lines, ids []string
	for i := range 40 {
		id := fmt.Sprintf("D-00000000%04d", i)
		ids = append(ids, id)
		lines = append(lines, "- "+id+" [required] statement")
	}
	n := &notice{limit: 300}
	shown, reached := n.list("Heading:", lines, ids, "", "Run it.")
	out := n.String()
	if reached == 0 || reached == len(ids) || shown > reached || len(out) > 300 || !strings.HasSuffix(out, "\nRun it.") {
		t.Fatalf("shown %d reached %d:\n%s", shown, reached, out)
	}
	for i, id := range ids {
		if strings.Contains(out, id) != (i < reached) {
			t.Fatalf("%s named: %v, reached %d:\n%s", id, i < reached, reached, out)
		}
	}
}

// Claude Code reports a background subagent's result with a new prompt.
// What the subagent changed after the turn ended is the next turn's,
// whether its last command or its end observed it.
func TestChangesByWorkThatOutlivesTheTurnPassToTheNext(t *testing.T) {
	t.Parallel()
	for _, observedBy := range []string{"its last command", "its end"} {
		t.Run(observedBy, func(t *testing.T) {
			t.Parallel()
			root := gitFixture(t)
			start(t, root)
			if o := stop(t, root); o.Decision != "" {
				t.Fatalf("nothing was edited: %+v", o)
			}
			sub := map[string]any{"agent_id": "bg"}
			if observedBy == "its end" {
				shell(t, root, sub, "ls", "")
			}
			write(t, root, "src/ast/Node.java", "x")
			if observedBy == "its last command" {
				shell(t, root, sub, "gen", "")
			}
			fire(t, root, map[string]any{"hook_event_name": "SubagentStop", "agent_id": "bg"})
			prompt(t, root)
			if o := stop(t, root); o.Decision != "block" || !strings.Contains(o.Reason, preferredID) {
				t.Fatalf("the subagent's change was lost: %+v", o)
			}
		})
	}
}

// What changed between turns without being observed, such as the user's
// own edits, is not the next turn's.
func TestEditsBetweenTurnsAreNotTheNextTurns(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	stop(t, root)
	write(t, root, "src/ast/Node.java", "x")
	prompt(t, root)
	shell(t, root, nil, "ls", "")
	if o := stop(t, root); o.Decision != "" {
		t.Fatalf("an edit made between turns was the turn's: %+v", o)
	}
}

// Review of PR #10, second round: the end of a turn stays within the
// budget however many repositories it edited, and keeps its checklist.
func TestStopStaysWithinTheBudgetWithManyRepositories(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	write(t, root, "src/ast/Node.java", "x")
	session.Update(t.Context(), testenv.SessionID(t, ""), false, session.Event{}, func(s *session.State) error {
		for i := range HookBudget / 64 { // their lines alone exceed the budget
			s.Turn.Mark(fmt.Sprintf("/elsewhere/a-repository-with-a-rather-long-name-%03d", i), time.Now())
		}
		return nil
	})
	// Review of PR #22, fourth round: where records belong is told at
	// every end of a turn, so it goes after the decisions and does not keep
	// the changes from being told and settled.
	o := stop(t, root)
	if o.Decision != "block" || len(o.Reason) > HookBudget || !strings.HasSuffix(o.Reason, StopChecklist) || !strings.Contains(o.Reason, "name-000 ...") || !strings.Contains(o.Reason, preferredID) {
		t.Fatalf("len %d:\n%.400s", len(o.Reason), o.Reason)
	}
	session.Update(t.Context(), testenv.SessionID(t, ""), false, session.Event{}, func(s *session.State) error {
		if changed := s.Work.Changed(s.Root(root)); len(changed) != 0 {
			t.Errorf("not settled: %v", changed)
		}
		return nil
	})
}

// On Windows commands may run through the PowerShell tool.
func TestPowerShellCommandsAreCheckedLikeBash(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	start(t, root)
	write(t, root, "src/ast/Node.java", "x")
	if ctx := shell(t, root, map[string]any{"tool_name": "PowerShell"}, "Set-Content src/ast/Node.java x", ""); !strings.Contains(ctx, preferredID) {
		t.Fatalf("not checked:\n%s", ctx)
	}
}

// Review of PR #10, third round: decisions that cover changes in another
// corpus are told with that corpus and the command that reads them, once.
func TestDecisionsCoveringChangesInAnotherCorpusAreToldWithIt(t *testing.T) {
	t.Parallel()
	here, there := canonicalTemp(t), fixture(t)
	s := &session.State{Work: session.Work{Trees: map[string]*session.Tree{
		there: {Met: true, Seq: 1, Changed: map[string]uint64{"src/ast/Node.java": 1}},
	}}}
	s.Context.Decisions = map[string]session.Seen{}
	h := &handler{input: &Input{Cwd: here}}
	check := func() string {
		n := &notice{limit: HookBudget}
		h.checkChanges(s, n, map[string]bool{there: true}, audience{ctx: &s.Context, read: s.ExplainedByAnyone, heading: ShellChangeHeading, howToRead: "and check."}, nil)
		return n.String()
	}
	if out := check(); !strings.Contains(out, ShellChangeHeading+" (decisions recorded in "+render.PathWord(there)+")") || !strings.Contains(out, "- "+preferredID) ||
		!strings.Contains(out, "Run "+explainCommand(rooted(here, there), ChangeReadingWhich)) {
		t.Fatalf("not told with its corpus:\n%s", out)
	}
	if out := check(); out != "" {
		t.Fatalf("told again:\n%s", out)
	}
}

// Review of PR #10, third round: a subagent that starts is told the
// problems of the records in its own context; the main agent still is.
func TestASubagentStartTellsOnlyItsOwnContext(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	rival := newDecision("D-0000000000P2", decision.ForcePreferred, "src/ast/**")
	rival.Relations = []decision.Relation{{Type: "conflicts_with", Target: preferredID}}
	mustCreate(t, root, rival.ID, rival)
	o, _ := fire(t, root, map[string]any{"hook_event_name": "SessionStart", "source": "startup", "agent_id": "sub"})
	if !strings.Contains(o.HookSpecificOutput.AdditionalContext, "problem(s) you have not been shown") {
		t.Fatalf("the subagent was not told:\n%s", o.HookSpecificOutput.AdditionalContext)
	}
	if o, _ := read(t, root, "src/x.java"); !strings.Contains(o.HookSpecificOutput.AdditionalContext, "problem(s) you have not been shown") {
		t.Fatalf("what the subagent was told counted for the main agent:\n%s", o.HookSpecificOutput.AdditionalContext)
	}
}

// Review of PR #10, fourth round: a check settles a tree only when all it
// found reached the agent, binding decisions beyond the required ones
// included, and a check done again goes on from what has not reached it,
// telling nothing twice.
// Shell commands and the end of a turn check alike (checkChanges).
func TestACheckSettlesOnlyWhatReachedTheAgent(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	ids := binding(t, root, render.MaxRequired+2)
	s := &session.State{Work: session.Work{Trees: map[string]*session.Tree{
		root: {Met: true, Changed: map[string]uint64{"src/hot/A.java": 1}},
	}}}
	s.Context.Decisions = map[string]session.Seen{}
	h := &handler{input: &Input{Cwd: root}}
	a := audience{told: session.EndOfTurn, ctx: &s.Context, read: s.ExplainedByAnyone, heading: "Heading", howToRead: "and read it."}
	observed := map[string]bool{root: true}
	check := func(limit int) (string, []string) {
		n := &notice{limit: limit}
		done := h.checkChanges(s, n, observed, a, nil)
		return n.String(), done
	}
	// With little room, each check tells what fits of what has not reached
	// the agent, and settles only once all of it has.
	told := map[string]int{}
	for checks := 0; len(told) < len(ids); checks++ {
		out, done := check(250 + len(ChangeReadingWhich+ChangeReadingLeft))
		listed := section(out, "Heading")
		if checks == len(ids) || len(listed) == 0 || len(done) != 0 && len(told)+len(listed) < len(ids) {
			t.Fatalf("no progress, or settled with decisions untold (%v):\n%s", done, out)
		}
		for _, id := range listed {
			told[id]++
		}
	}
	for _, id := range ids {
		if told[id] != 1 {
			t.Fatalf("%s told %d times: %v", id, told[id], told)
		}
	}
	if last, done := check(HookBudget); last != "" || len(done) != 1 {
		t.Fatalf("told again, or not settled once all was told (%v):\n%s", done, last)
	}
}

// A working tree that cannot be observed is told at every hook that
// observes, until it can be, and the work that went unobserved then until
// the end of a turn tells it: work going on unchecked must not go on
// unnoticed, and observing again does not observe what came before.
func TestATreeThatCannotBeObservedIsTold(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	// Git refuses a repository with an extension it does not know.
	config := filepath.Join(root, ".git", "config")
	good, _ := os.ReadFile(config)
	git(t, root, "config", "core.repositoryformatversion", "1")
	git(t, root, "config", "extensions.chroniclrTest", "x")
	fire(t, root, map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
	const told = UnobservedHeading
	if _, raw := fire(t, root, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "next"}); !strings.Contains(raw, told) {
		t.Fatalf("prompt: %s", raw)
	}
	write(t, root, "src/ast/Node.java", "class Changed {}\n")
	if ctx := shell(t, root, nil, "gen", ""); !strings.Contains(ctx, told) {
		t.Fatalf("shell: %s", ctx)
	}
	if _, raw := fire(t, root, map[string]any{"hook_event_name": "Stop"}); !strings.Contains(raw, told) {
		t.Fatalf("stop: %s", raw)
	}
	os.WriteFile(config, good, 0o644)
	if ctx := shell(t, root, nil, "gen", ""); !strings.Contains(ctx, told) {
		t.Fatalf("the work before it could be observed is not told: %s", ctx)
	}
	if _, raw := fire(t, root, map[string]any{"hook_event_name": "Stop"}); !strings.Contains(raw, told) {
		t.Fatalf("stop after it could be observed: %s", raw)
	}
	fire(t, root, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "next"})
	if ctx := shell(t, root, nil, "gen", ""); strings.Contains(ctx, told) {
		t.Fatalf("told after the end of a turn told it: %s", ctx)
	}
}

// Hook input that cannot be read is told like any hook that could not do
// its work, not taken for an event with nothing to check.
func TestUnreadableHookInputIsTold(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	for _, in := range []string{
		"{not json",
		fmt.Sprintf(`{"session_id":%q,"cwd":%q,"hook_event_name":"PreToolUse","tool_name":"Edit","tool_input":"src/ast/Node.java"}`, testenv.SessionID(t, ""), root),
		fmt.Sprintf(`{"session_id":%q,"cwd":%q,"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":["ls"]}`, testenv.SessionID(t, ""), root),
	} {
		var out bytes.Buffer
		Handle(strings.NewReader(in), &out)
		if !strings.Contains(out.String(), "Chroniclr could not finish") {
			t.Errorf("%s: %q", in, out.String())
		}
	}
}

// A nested repository removed takes away files that can no longer be
// listed: the decisions whose scope reaches into it are told.
func TestARemovedNestedRepositoryTellsTheDecisionsUnderIt(t *testing.T) {
	t.Parallel()
	root := gitFixture(t)
	d := newDecision("D-NESTED000001", decision.ForceRequired, "nested/src/**")
	mustCreate(t, root, d.ID, d)
	write(t, root, "nested/src/A.java", "class A {}\n")
	git(t, filepath.Join(root, "nested"), "init", "-q", "--template=")
	git(t, filepath.Join(root, "nested"), "add", ".")
	git(t, filepath.Join(root, "nested"), "commit", "-qm", "init")
	start(t, root)
	preShell(t, root, nil, "rm -rf nested")
	os.RemoveAll(filepath.Join(root, "nested"))
	if ctx := shell(t, root, nil, "rm -rf nested", ""); !strings.Contains(ctx, d.ID) || !strings.Contains(ctx, "nested/") {
		t.Fatalf("not told:\n%s", ctx)
	}
}

// The end of a turn settles a tree, dropping its changes and its gap, only
// when it checked them to the end: every record could be read, every
// decision to name reached the agent, and the gap was told.
func TestAnEndOfATurnSettlesOnlyWhatItCheckedToTheEnd(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		before  func(t *testing.T, root string)
		settled bool
	}{
		{"checked to the end", nil, true},
		{"a record cannot be read", func(t *testing.T, root string) {
			os.WriteFile(filepath.Join(root, ".chroniclr", "decisions", "D-0000000000X1.yaml"), []byte(": : :"), 0o644)
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			root := gitFixture(t)
			start(t, root)
			if c.before != nil {
				c.before(t, root)
			}
			write(t, root, "src/hot/A.java", "x")
			stop(t, root)
			var kept []string
			session.Update(t.Context(), testenv.SessionID(t, ""), false, session.Event{}, func(s *session.State) error {
				for _, r := range s.Work.Roots() {
					kept = append(kept, s.Work.Changed(r)...)
				}
				return nil
			})
			if settled := len(kept) == 0; settled != c.settled {
				t.Errorf("settled %v, want %v (kept %v)", settled, c.settled, kept)
			}
		})
	}
	t.Run("a gap not told", func(t *testing.T) {
		t.Parallel()
		root := gitFixture(t)
		start(t, root)
		session.Update(t.Context(), testenv.SessionID(t, ""), false, session.Event{}, func(s *session.State) error {
			for _, r := range s.Work.Roots() {
				s.Work.Trees[r].Gap = "a gap"
			}
			return nil
		})
		fillNotice(t, root)
		stop(t, root)
		session.Update(t.Context(), testenv.SessionID(t, ""), false, session.Event{}, func(s *session.State) error {
			if s.Work.Unobserved()[s.Root(root)] == "" {
				t.Error("settled a gap that was not told")
			}
			return nil
		})
	})
}

// fillNotice gives the session trees beside root with only a gap, named
// before it, which the end of a turn tells first and whose lines fill half
// of its notice, so that root's gap is not told.
func fillNotice(t *testing.T, root string) {
	t.Helper()
	session.Update(t.Context(), testenv.SessionID(t, ""), false, session.Event{}, func(s *session.State) error {
		for i := range HookBudget / 32 {
			dir := filepath.Join(filepath.Dir(s.Root(root)), fmt.Sprintf("000-a-repository-with-a-rather-long-name-%03d", i))
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			s.Work.Trees[dir] = &session.Tree{Met: true, Gap: "a gap"}
		}
		return nil
	})
}

// The problems of the records are told to an agent once, not with every
// file it reads after.
func TestProblemsOfTheRecordsAreToldOnce(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	rival := newDecision("D-0000000000P2", decision.ForcePreferred, "src/ast/**")
	rival.Relations = []decision.Relation{{Type: "conflicts_with", Target: preferredID}}
	mustCreate(t, root, rival.ID, rival)
	o, _ := read(t, root, "src/x.java")
	again, _ := read(t, root, "src/y.java")
	const told = "problem(s) you have not been shown"
	if !strings.Contains(o.HookSpecificOutput.AdditionalContext, told) || strings.Contains(again.HookSpecificOutput.AdditionalContext, told) {
		t.Fatalf("first:\n%s\nthen:\n%s", o.HookSpecificOutput.AdditionalContext, again.HookSpecificOutput.AdditionalContext)
	}
}

// A repository a shell command ran in is watched from its end on, even
// when nothing was told before the command: what changes there later is
// found.
func TestARepositoryFirstWorkedInByACommandIsWatched(t *testing.T) {
	t.Parallel()
	here, there := gitFixture(t), gitFixture(t)
	start(t, here)
	in := map[string]any{"cwd": there}
	shell(t, here, in, "ls", "")
	write(t, there, "src/ast/Node.java", "class Changed {}\n")
	if ctx := shell(t, here, in, "ls", ""); !strings.Contains(ctx, "Node.java") {
		t.Fatalf("not found:\n%s", ctx)
	}
}

// section returns the decision IDs named under heading in out, up to the
// line saying how to read them, each once and sorted.
func section(out, heading string) []string {
	i := strings.Index(out, heading)
	if i < 0 {
		return nil
	}
	s := out[i:]
	if j := strings.Index(s, "\nRun `"); j >= 0 {
		s = s[:j]
	}
	ids := regexp.MustCompile(`D-[0-9A-Z]{12}`).FindAllString(s, -1)
	slices.Sort(ids)
	return slices.Compact(ids) // a line can name an ID twice
}

// A problem told is forgotten only once it is known to be fixed: while a
// record file cannot be read, a problem missing may be in it, and is not
// told again when the file can be read.
func TestAProblemIsNotTakenForFixedWhileARecordCannotBeRead(t *testing.T) {
	t.Parallel()
	root := fixture(t)
	rival := newDecision("D-0000000000P2", decision.ForcePreferred, "src/ast/**")
	rival.Relations = []decision.Relation{{Type: "conflicts_with", Target: preferredID}}
	mustCreate(t, root, rival.ID, rival)
	read(t, root, "src/x.java")
	file := filepath.Join(root, ".chroniclr", "decisions", rival.ID+".yaml")
	text, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(file, []byte(": : :"), 0o644)
	read(t, root, "src/y.java")
	os.WriteFile(file, text, 0o644)
	if o, _ := read(t, root, "src/z.java"); strings.Contains(o.HookSpecificOutput.AdditionalContext, rival.ID) {
		t.Fatalf("told again:\n%s", o.HookSpecificOutput.AdditionalContext)
	}
}
