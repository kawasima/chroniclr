package claudecode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr/internal/corpus"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/query"
	"github.com/kawasima/chroniclr/internal/render"
)

const (
	preferredID = "D-0000000000P1"
	precedentID = "D-0000000000C1"
)

func fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, corpus.DirName), 0o755)
	add := func(id string, f decision.Force, include string) {
		d := &decision.Decision{ID: id, Statement: "statement " + id, Force: f,
			Scope:    decision.Scope{Include: []string{include}},
			Recorded: decision.Recorded{At: "2026-12-05T00:00:00Z", By: "human"}}
		if _, err := corpus.Create(root, id, d); err != nil {
			t.Fatal(err)
		}
	}
	add(preferredID, decision.ForcePreferred, "src/ast/**")
	add(precedentID, decision.ForcePrecedent, "src/**")
	return root
}

type hookOut struct {
	HookSpecificOutput struct {
		AdditionalContext        string `json:"additionalContext"`
		PermissionDecision       string `json:"permissionDecision"`
		PermissionDecisionReason string `json:"permissionDecisionReason"`
	} `json:"hookSpecificOutput"`
}

func fire(t *testing.T, root string, fields map[string]any) (hookOut, string) {
	t.Helper()
	in := map[string]any{"session_id": "s1", "cwd": root}
	for k, v := range fields {
		in[k] = v
	}
	raw, _ := json.Marshal(in)
	var out bytes.Buffer
	if err := Handle(bytes.NewReader(raw), &out); err != nil {
		t.Fatal(err)
	}
	var o hookOut
	if out.Len() > 0 {
		if err := json.Unmarshal(out.Bytes(), &o); err != nil {
			t.Fatalf("hook printed invalid JSON: %s", out.String())
		}
	}
	return o, out.String()
}

func read(t *testing.T, root, rel string) (hookOut, string) {
	return fire(t, root, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Read",
		"tool_input": map[string]any{"file_path": filepath.Join(root, rel)}})
}

func edit(t *testing.T, root, rel string) hookOut {
	o, _ := fire(t, root, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(root, rel)}})
	return o
}

func explainOutput(t *testing.T, root, id string) string {
	t.Helper()
	c, _ := corpus.Load(root)
	e, err := query.Explain(c, id)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	render.Explain(&b, e)
	return b.String()
}

func bash(t *testing.T, root, stdout string) {
	fire(t, root, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Bash",
		"tool_input": map[string]any{"command": "chroniclr explain x"}, "tool_response": map[string]any{"stdout": stdout, "stderr": ""}})
}

func TestReadNotifiesEachDecisionOnce(t *testing.T) {
	root := fixture(t)
	o, _ := read(t, root, "src/ast/Node.java")
	ctx := o.HookSpecificOutput.AdditionalContext
	if !strings.Contains(ctx, preferredID) || !strings.Contains(ctx, precedentID) {
		t.Fatalf("first read did not notify both decisions: %q", ctx)
	}
	for i := range 100 {
		if _, raw := read(t, root, fmt.Sprintf("src/ast/F%d.java", i)); raw != "" {
			t.Fatalf("read %d repeated a notice: %s", i, raw)
		}
	}
}

func TestEditRequiresExplainOfPreferredButNotPrecedent(t *testing.T) {
	root := fixture(t)
	o := edit(t, root, "src/ast/Node.java")
	if o.HookSpecificOutput.PermissionDecision != "deny" ||
		!strings.Contains(o.HookSpecificOutput.PermissionDecisionReason, preferredID) ||
		strings.Contains(o.HookSpecificOutput.PermissionDecisionReason, precedentID) {
		t.Fatalf("unexpected PreToolUse output: %+v", o)
	}
	if o := edit(t, root, "src/util/Strings.java"); o.HookSpecificOutput.PermissionDecision != "" {
		t.Fatal("edit covered only by a precedent was blocked")
	}

	full := explainOutput(t, root, preferredID)
	bash(t, root, full[:len(full)-10]) // truncated: no receipt
	if o := edit(t, root, "src/ast/Node.java"); o.HookSpecificOutput.PermissionDecision != "deny" {
		t.Fatal("truncated explain output counted as explained")
	}
	bash(t, root, full)
	if o := edit(t, root, "src/ast/Node.java"); o.HookSpecificOutput.PermissionDecision != "" {
		t.Fatalf("edit still blocked after explain: %+v", o)
	}
}

func TestCompactionResetsDeliveries(t *testing.T) {
	root := fixture(t)
	bash(t, root, explainOutput(t, root, preferredID))
	read(t, root, "src/ast/Node.java")
	fire(t, root, map[string]any{"hook_event_name": "SessionStart", "source": "compact"})
	if o, _ := read(t, root, "src/ast/Node.java"); !strings.Contains(o.HookSpecificOutput.AdditionalContext, preferredID) {
		t.Fatal("notice not repeated after compaction")
	}
	if o := edit(t, root, "src/ast/Node.java"); o.HookSpecificOutput.PermissionDecision != "deny" {
		t.Fatal("explained state survived compaction")
	}
}

func TestHooksStayQuietWhereTheyDoNotApply(t *testing.T) {
	root := fixture(t)
	outside := filepath.Join(t.TempDir(), "Other.java")
	cases := map[string]map[string]any{
		"outside repository": {"hook_event_name": "PreToolUse", "tool_name": "Edit", "tool_input": map[string]any{"file_path": outside}},
		"subagent":           {"hook_event_name": "PreToolUse", "tool_name": "Edit", "agent_id": "a1", "tool_input": map[string]any{"file_path": filepath.Join(root, "src/ast/N.java")}},
		"corpus file":        {"hook_event_name": "PreToolUse", "tool_name": "Write", "tool_input": map[string]any{"file_path": filepath.Join(root, ".chroniclr/decisions/x.yaml")}},
	}
	for name, f := range cases {
		if _, raw := fire(t, root, f); raw != "" {
			t.Errorf("%s: hook produced output %s", name, raw)
		}
	}
	plain := t.TempDir()
	if _, raw := fire(t, plain, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(plain, "a.go")}}); raw != "" {
		t.Errorf("repository without .chroniclr: hook produced output %s", raw)
	}
}

func TestBrokenRecordDoesNotStopHooks(t *testing.T) {
	root := fixture(t)
	os.WriteFile(filepath.Join(root, corpus.DirName, "decisions", "D-0000000000X1.yaml"), []byte(": : :"), 0o644)
	o, _ := read(t, root, "src/ast/Node.java")
	ctx := o.HookSpecificOutput.AdditionalContext
	if !strings.Contains(ctx, preferredID) || !strings.Contains(ctx, "could not be loaded") {
		t.Fatalf("expected notice and warning, got %q", ctx)
	}
	if o, _ := read(t, root, "src/x.java"); strings.Contains(o.HookSpecificOutput.AdditionalContext, "could not be loaded") {
		t.Fatal("warning repeated")
	}
	if o := edit(t, root, "src/ast/Node.java"); o.HookSpecificOutput.PermissionDecision != "deny" {
		t.Fatal("broken record disabled enforcement")
	}
}

func TestNewAnnotationRequiresExplainAgain(t *testing.T) {
	root := fixture(t)
	bash(t, root, explainOutput(t, root, preferredID))
	if o := edit(t, root, "src/ast/Node.java"); o.HookSpecificOutput.PermissionDecision != "" {
		t.Fatal("blocked after explain")
	}
	a := &decision.Annotation{ID: "A-0000000000A1", Target: decision.Target{Decision: preferredID}, Text: "Found later.",
		Provenance: decision.Provenance{AssertedBy: "human", RecordedBy: "human", Extraction: "observation"},
		Recorded:   decision.Recorded{At: "2026-12-06T00:00:00Z", By: "human"}}
	if _, err := corpus.Create(root, a.ID, a); err != nil {
		t.Fatal(err)
	}
	if o := edit(t, root, "src/ast/Node.java"); o.HookSpecificOutput.PermissionDecision != "deny" {
		t.Fatal("explanation changed but the old receipt still counted")
	}
}

func TestSupersededDecisionNoLongerApplies(t *testing.T) {
	root := fixture(t)
	next := &decision.Decision{ID: "D-0000000000P2", Statement: "successor", Force: decision.ForcePrecedent,
		Scope: decision.Scope{Include: []string{"src/ast/**"}}, Supersedes: []string{preferredID},
		Recorded: decision.Recorded{At: "2026-12-06T00:00:00Z", By: "human"}}
	corpus.Create(root, next.ID, next)
	o, _ := read(t, root, "src/ast/Node.java")
	ctx := o.HookSpecificOutput.AdditionalContext
	if strings.Contains(ctx, preferredID) || !strings.Contains(ctx, next.ID) {
		t.Fatalf("notice lists the wrong decisions: %q", ctx)
	}
	if o := edit(t, root, "src/ast/Node.java"); o.HookSpecificOutput.PermissionDecision != "" {
		t.Fatal("superseded decision still blocks edits")
	}
}

type stopOut struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func stop(t *testing.T, root string) stopOut {
	_, raw := fire(t, root, map[string]any{"hook_event_name": "Stop", "stop_hook_active": false})
	var o stopOut
	if raw != "" {
		json.Unmarshal([]byte(raw), &o)
	}
	return o
}

func prompt(t *testing.T, root string) {
	fire(t, root, map[string]any{"hook_event_name": "UserPromptSubmit", "prompt": "next"})
}

func postEdit(t *testing.T, root, rel string) {
	fire(t, root, map[string]any{"hook_event_name": "PostToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(root, rel)}, "tool_response": map[string]any{}})
}

func TestStopAsksOncePerTurnAndOnlyAfterEdits(t *testing.T) {
	root := fixture(t)
	prompt(t, root)
	if o := stop(t, root); o.Decision != "" {
		t.Fatal("asked to record after a turn without edits")
	}
	prompt(t, root)
	postEdit(t, root, ".chroniclr/decisions/x.yaml")
	if o := stop(t, root); o.Decision != "" {
		t.Fatal("editing the corpus itself counted as a code edit")
	}
	postEdit(t, root, "src/ast/Node.java")
	if o := stop(t, root); o.Decision != "block" || !strings.Contains(o.Reason, "Do not invent a decision") {
		t.Fatalf("first stop after edit: %+v", o)
	}
	for range 3 {
		if o := stop(t, root); o.Decision != "" {
			t.Fatal("asked more than once in a turn")
		}
	}
	prompt(t, root)
	postEdit(t, root, "src/ast/Node.java")
	if o := stop(t, root); o.Decision != "block" {
		t.Fatal("new turn did not ask again")
	}
}

func TestSessionStartListsRepositoryWideRequiredDecisions(t *testing.T) {
	root := fixture(t)
	d := &decision.Decision{ID: "D-0000000000R1", Statement: "Keep Java 8 compatibility", Force: decision.ForceRequired,
		Scope: decision.Scope{Include: []string{"**"}}, Recorded: decision.Recorded{At: "2026-12-05T00:00:00Z", By: "human"}}
	corpus.Create(root, d.ID, d)
	o, _ := fire(t, root, map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
	ctx := o.HookSpecificOutput.AdditionalContext
	if !strings.Contains(ctx, "(3 in effect)") || !strings.Contains(ctx, "D-0000000000R1 Keep Java 8 compatibility") || strings.Contains(ctx, preferredID) {
		t.Fatalf("unexpected session context: %q", ctx)
	}
}

func TestFilteredExplainOutputDoesNotCount(t *testing.T) {
	root := fixture(t)
	full := explainOutput(t, root, preferredID)
	lines := strings.Split(strings.TrimRight(full, "\n"), "\n")
	bash(t, root, lines[len(lines)-1]+"\n") // chroniclr explain ... | tail -1
	bash(t, root, "ls\n"+full)              // explain combined after another command's output
	bash(t, root, full+"done\n")            // explain followed by more output
	if o := edit(t, root, "src/ast/Node.java"); o.HookSpecificOutput.PermissionDecision != "deny" {
		t.Fatal("partial explain output counted as read")
	}
}

func TestEnforcedWhenWorkingDirectoryIsElsewhere(t *testing.T) {
	root := fixture(t)
	o, _ := fire(t, root, map[string]any{"cwd": t.TempDir(), "hook_event_name": "PreToolUse", "tool_name": "Write",
		"tool_input": map[string]any{"file_path": filepath.Join(root, "src", "ast", "new", "Deep.java")}})
	if o.HookSpecificOutput.PermissionDecision != "deny" {
		t.Fatal("edit in scope not checked when cwd is outside the repository")
	}
}
