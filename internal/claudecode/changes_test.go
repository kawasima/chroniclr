package claudecode

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitFixture is fixture in a Git repository with src/ast/Node.java and
// src/util/Strings.java committed.
func gitFixture(t *testing.T) string {
	t.Helper()
	root := fixture(t)
	for _, f := range []string{"src/ast/Node.java", "src/util/Strings.java"} {
		write(t, root, f, "class X {}\n")
	}
	git(t, root, "init", "-q")
	git(t, root, "add", ".")
	git(t, root, "commit", "-qm", "init")
	return root
}

func git(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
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
	root := gitFixture(t)
	start(t, root)
	write(t, root, "src/ast/Node.java", "class Changed {}\n")
	ctx := shell(t, root, nil, "python3 - <<'PY'\nrewrite()\nPY", "")
	if !strings.Contains(ctx, "files this command changed") || !strings.Contains(ctx, preferredID) ||
		!strings.Contains(ctx, "(changed: src/ast/Node.java)") || strings.Contains(ctx, "- "+precedentID) {
		t.Fatalf("change not told:\n%s", ctx)
	}
	if ctx := shell(t, root, nil, "ls", ""); ctx != "" {
		t.Fatalf("an unchanged tree was told again:\n%s", ctx)
	}
	o := stop(t, root)
	if o.Decision != "block" || !strings.Contains(o.Reason, "nobody working in it has read") || !strings.Contains(o.Reason, preferredID) ||
		!strings.Contains(o.Reason, "Do not invent a decision") {
		t.Fatalf("stop did not name the unread decision: %+v", o)
	}
	if o := stop(t, root); o.Decision != "" {
		t.Fatal("stopped twice in one turn")
	}
}

func TestShellEditAfterReadingIsOnlyAskedToBeRecorded(t *testing.T) {
	root := gitFixture(t)
	start(t, root)
	explainAll(t, root, preferredID)
	write(t, root, "src/ast/Node.java", "class Changed {}\n")
	if ctx := shell(t, root, nil, "sed -i '' s/X/Changed/ src/ast/Node.java", ""); strings.Contains(ctx, "files this command changed") {
		t.Fatalf("told about a decision already read:\n%s", ctx)
	}
	o := stop(t, root)
	if o.Decision != "block" || strings.Contains(o.Reason, "nobody working in it") || !strings.Contains(o.Reason, "Do not invent a decision") {
		t.Fatalf("unexpected stop: %+v", o)
	}
}

func TestChangesBeforeTheTurnAndInTheCorpusAreNotCode(t *testing.T) {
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
	root := gitFixture(t)
	start(t, root)
	write(t, root, "src/ast/Node.java", "class Committed {}\n")
	git(t, root, "commit", "-qam", "change")
	if o := stop(t, root); o.Decision != "block" || !strings.Contains(o.Reason, preferredID) {
		t.Fatalf("a change committed during the turn was missed: %+v", o)
	}
}

func TestFilesNamedInACommandAreToldLikeARead(t *testing.T) {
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
	root := gitFixture(t)
	start(t, root)
	sub := map[string]any{"agent_id": "a1"}
	shell(t, root, sub, "chroniclr explain "+preferredID, summary(t, root, preferredID))
	write(t, root, "src/ast/Node.java", "class BySubagent {}\n")
	if ctx := shell(t, root, sub, "sed -i '' s/X/Y/ src/ast/Node.java", ""); strings.Contains(ctx, "files this command changed") {
		t.Fatalf("subagent told about what it read:\n%s", ctx)
	}
	fire(t, root, map[string]any{"hook_event_name": "SubagentStop", "agent_id": "a1"})
	if o := stop(t, root); o.Decision != "block" || strings.Contains(o.Reason, "nobody working in it") {
		t.Fatalf("unexpected stop: %+v", o)
	}
	// The next turn starts over.
	prompt(t, root)
	write(t, root, "src/ast/Node.java", "class Again {}\n")
	if o := stop(t, root); !strings.Contains(o.Reason, "nobody working in it") {
		t.Fatalf("a reading from an earlier turn was counted: %+v", o)
	}
}
