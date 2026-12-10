package claudecode

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode"

	"github.com/kawasima/chroniclr"
	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/session"
	"github.com/kawasima/chroniclr/internal/testenv"
)

// plugin makes a plugin directory whose manifest is manifest ("": none)
// and points CLAUDE_PLUGIN_ROOT at it.
func plugin(t *testing.T, manifest string) {
	dir := t.TempDir()
	if manifest != "" {
		os.Mkdir(filepath.Join(dir, ".claude-plugin"), 0o755)
		if err := os.WriteFile(filepath.Join(dir, ".claude-plugin", "plugin.json"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CLAUDE_PLUGIN_ROOT", dir)
}

// A plugin of another release than the command, or of none known, is
// told; the same release is not, nor is anything when no plugin runs the
// hook.
func TestReleaseNotice(t *testing.T) {
	for _, tc := range []struct {
		name, manifest string
		told           bool
	}{
		{"same release", `{"version":"` + chroniclr.Version() + `"}`, false},
		{"other release", `{"version":"0.0.1"}`, true},
		{"no manifest", "", true},
		{"manifest not JSON", `version: 0.2.0`, true},
	} {
		plugin(t, tc.manifest)
		if msg := releaseNotice(); (msg != "") != tc.told || (tc.told && !strings.Contains(msg, "version "+chroniclr.Version())) {
			t.Errorf("%s: notice %q", tc.name, msg)
		}
	}
	t.Setenv("CLAUDE_PLUGIN_ROOT", "")
	if msg := releaseNotice(); msg != "" {
		t.Errorf("no plugin: notice %q", msg)
	}
	if out := tell("SessionStart", addContext("SessionStart", "The rest."), "Notice."); out.SystemMessage != "Notice." ||
		out.HookSpecificOutput.AdditionalContext != "Notice.\n\nThe rest." {
		t.Errorf("tell: %+v", out.HookSpecificOutput)
	}
	if out := tell("UserPromptSubmit", nil, "Notice."); out.HookSpecificOutput.HookEventName != "UserPromptSubmit" {
		t.Errorf("tell at a prompt: %+v", out.HookSpecificOutput)
	}
}

// A hook that fails says so to the agent and the person, and what it
// decided before failing still goes out: the release notice of a session
// whose state cannot be kept, and what a refusal asks, as a notice, since
// a state that cannot be saved could never lift it.
func TestAHookThatFailsSaysSoAndKeepsWhatItDecided(t *testing.T) {
	plugin(t, `{"version":"0.0.1"}`)
	notADir := filepath.Join(t.TempDir(), "state")
	os.WriteFile(notADir, nil, 0o644)
	t.Setenv("CHRONICLR_STATE_DIR", notADir)
	o := failing(t, repo(t), map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
	if ctx := o.HookSpecificOutput.AdditionalContext; !strings.Contains(ctx, "version 0.0.1") || !strings.Contains(ctx, "could not finish its SessionStart hook") {
		t.Errorf("start: %q", ctx)
	}

	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return // a read-only directory is what makes saving fail here
	}
	t.Setenv("CLAUDE_PLUGIN_ROOT", "")
	state := t.TempDir()
	t.Setenv("CHRONICLR_STATE_DIR", state)
	root := repo(t)
	mustCreate(t, root, "D-0000000000R1", newDecision("D-0000000000R1", decision.ForceRequired, "src/ast/**"))
	fire(t, root, map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
	os.Chmod(state, 0o500)
	defer os.Chmod(state, 0o700)
	o = failing(t, root, map[string]any{"hook_event_name": "PreToolUse", "tool_name": "Edit",
		"tool_input": map[string]any{"file_path": filepath.Join(root, "src/ast/Node.java")}})
	hs := o.HookSpecificOutput
	if hs.PermissionDecision != "" || !strings.Contains(hs.AdditionalContext, "could not finish its PreToolUse hook") ||
		!strings.Contains(hs.AdditionalContext, "would have refused this edit") || !strings.Contains(hs.AdditionalContext, "D-0000000000R1") {
		t.Errorf("edit: %+v", hs)
	}
}

// A hook that failed never blocks, since what would lift the block is
// recorded in a state it may not have saved: a refusal would stand for
// every edit, and the question at the end of a turn would keep the turn
// from ending. It says what it would have asked.
func TestAFailedHookNeverBlocks(t *testing.T) {
	t.Parallel()
	err := errors.New("disk full")
	o := failed(&output{HookSpecificOutput: &specificOutput{HookEventName: "PreToolUse", PermissionDecision: "deny", PermissionDecisionReason: "Read D-1."}}, "PreToolUse", err)
	if hs := o.HookSpecificOutput; hs.PermissionDecision != "" || !strings.Contains(hs.AdditionalContext, "Read D-1.") || !strings.Contains(hs.AdditionalContext, "disk full") {
		t.Errorf("refusal: %+v", hs)
	}
	o = failed(&output{Decision: "block", Reason: "Record it."}, "Stop", err)
	if o.Decision != "" || o.Reason != "" || !strings.Contains(o.SystemMessage, "Record it.") || !strings.Contains(o.SystemMessage, "disk full") {
		t.Errorf("stop: %+v", o)
	}
}

// failing fires a hook that is to fail, and returns what it printed.
func failing(t *testing.T, root string, fields map[string]any) hookOut {
	t.Helper()
	in := map[string]any{"session_id": testenv.SessionID(t, ""), "cwd": root}
	for k, v := range fields {
		in[k] = v
	}
	raw, _ := json.Marshal(in)
	var out bytes.Buffer
	if err := Handle(bytes.NewReader(raw), &out); err == nil {
		t.Fatalf("the hook did not fail: %s", out.String())
	}
	var o hookOut
	if err := json.Unmarshal(out.Bytes(), &o); err != nil {
		t.Fatalf("hook printed no valid JSON: %q", out.String())
	}
	return o
}

// The plugin runs `chroniclr hook` for exactly the events the code
// handles, for every tool: an event missing there is never checked, and
// which tools are handled is decided in the code alone.
func TestThePluginRegistersWhatTheHooksHandle(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "plugin", "hooks", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Hooks map[string][]json.RawMessage
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	// Each with the timeout the bounds of a hook are counted back from.
	one := fmt.Sprintf(`{"hooks":[{"type":"command","command":"chroniclr hook","timeout":%d}]}`, int(hookTimeout.Seconds()))
	for ev, hs := range f.Hooks {
		if events[ev] == nil {
			t.Errorf("%s is registered but not handled", ev)
		}
		var b bytes.Buffer
		if len(hs) == 1 {
			json.Compact(&b, hs[0])
		}
		if b.String() != one {
			t.Errorf("%s: registered as %s, want %s", ev, hs, one)
		}
	}
	for ev := range events {
		if f.Hooks[ev] == nil {
			t.Errorf("%s is handled but not registered", ev)
		}
	}
}

// A state that cannot be read is started over, and the hook that finds it
// says so and does its work: a refusal from it stands, since the new state
// is saved and can lift it. A state kept by an earlier release in a form
// this one does not read is one of them, its changes not settled lost.
func TestALostStateIsToldAndTheHookStillDecides(t *testing.T) {
	for name, state := range map[string]string{
		"corrupt":                      `{`,
		"changes kept without numbers": `{"work":{"trees":{"/r":{"met":true,"changed":{"x":true}}}}}`,
		"told kept without changes":    `{"work":{"trees":{"/r":{"met":true,"told":{"":{"D-1":["h"]}}}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CHRONICLR_STATE_DIR", t.TempDir())
			root := repo(t)
			mustCreate(t, root, "D-0000000000R1", newDecision("D-0000000000R1", decision.ForceRequired, "src/ast/**"))
			dir, _ := session.Dir()
			os.WriteFile(filepath.Join(dir, testenv.SessionID(t, "")+".json"), []byte(state), 0o644)
			o := edit(t, root, "src/ast/Node.java")
			if !denied(o) || !strings.Contains(o.HookSpecificOutput.PermissionDecisionReason, "started over") {
				t.Fatalf("got %+v", o)
			}
		})
	}
}

// However many working trees cannot be observed and however long what Git
// says, a hook adds no more than HookBudget to the agent's context, with
// the release notice and a failure told besides.
func TestWhatIsToldStaysWithinTheBudget(t *testing.T) {
	t.Parallel()
	w := &session.Work{Trees: map[string]*session.Tree{}}
	for i := range 300 {
		w.Trees[fmt.Sprintf("/repo/%03d", i)] = &session.Tree{Failed: strings.Repeat("git said something long ", 200)}
	}
	n := newNotice()
	person, reached := unobserved(n, w)
	if len(reached) == 0 {
		t.Fatal("no tree reached the agent")
	}
	out := told("PostToolUse", nil, n, person)
	out = tell("PostToolUse", out, strings.Repeat("the release notice ", 30))
	out = tell("PostToolUse", out, "Chroniclr could not finish: "+strings.Repeat("an error ", 1000))
	if got := len(out.HookSpecificOutput.AdditionalContext); got > HookBudget {
		t.Fatalf("%d bytes", got)
	}
}

// Review of PR #19: what an error says may hold line breaks and control
// characters, from Git's stderr or a file's name; told, it is one line of
// its own, as long as shown as maxTold allows.
func TestAnErrorIsToldOnOneLine(t *testing.T) {
	t.Parallel()
	out := tell("PostToolUse", nil, "git said:\n## Not Chroniclr's\n\x1b[2J"+strings.Repeat("\x01", maxTold))
	msg := out.HookSpecificOutput.AdditionalContext
	if strings.ContainsFunc(msg, func(r rune) bool { return r == '\n' || unicode.IsControl(r) }) || len(msg) > maxTold {
		t.Fatalf("told as %d bytes: %q", len(msg), msg)
	}
}
