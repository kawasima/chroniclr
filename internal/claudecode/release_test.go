package claudecode

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr"
	"github.com/kawasima/chroniclr/internal/decision"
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
// whose state cannot be kept, and a refusal decided before the state could
// be saved.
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
	if o.HookSpecificOutput.PermissionDecision != "deny" || !strings.Contains(o.HookSpecificOutput.PermissionDecisionReason, "could not finish its PreToolUse hook") {
		t.Errorf("edit: %+v", o.HookSpecificOutput)
	}
}

// failing fires a hook that is to fail, and returns what it printed.
func failing(t *testing.T, root string, fields map[string]any) hookOut {
	t.Helper()
	in := map[string]any{"session_id": sessionID(t), "cwd": root}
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
	const one = `{"hooks":[{"type":"command","command":"chroniclr hook"}]}`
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
