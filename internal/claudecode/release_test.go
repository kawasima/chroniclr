package claudecode

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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
	if out := tell(addContext("SessionStart", "The rest."), "Notice."); out.SystemMessage != "Notice." ||
		out.HookSpecificOutput.AdditionalContext != "Notice.\n\nThe rest." {
		t.Errorf("tell: %+v", out.HookSpecificOutput)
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
	o := failing(t, t.TempDir(), map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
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

func hooksJSON(t *testing.T) map[string][]struct {
	Matcher string
	Hooks   []struct{ Command string }
} {
	b, err := os.ReadFile("../../plugin/hooks/hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Hooks map[string][]struct {
			Matcher string
			Hooks   []struct{ Command string }
		}
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	return f.Hooks
}

// The plugin registers the hook for exactly the events and tools the code
// handles: an event or tool missing there is never checked.
func TestThePluginRegistersWhatTheHooksHandle(t *testing.T) {
	tools := func(sets ...map[string]bool) []string {
		var out []string
		for _, s := range sets {
			for k := range s {
				out = append(out, k)
			}
		}
		return out
	}
	want := map[string][]string{
		"SessionStart": nil, "UserPromptSubmit": nil, "Stop": nil, "SubagentStop": nil,
		"PreToolUse":         tools(shellTools, editTools),
		"PostToolUse":        tools(shellTools, editTools, map[string]bool{"Read": true}),
		"PostToolUseFailure": tools(shellTools),
	}
	all := tools(shellTools, editTools, map[string]bool{"Read": true, "Grep": true, "Glob": true})
	hooks := hooksJSON(t)
	for ev, ts := range want {
		var m *regexp.Regexp
		for _, h := range hooks[ev] {
			for _, c := range h.Hooks {
				if c.Command == "chroniclr hook" {
					m = regexp.MustCompile("^(" + h.Matcher + ")$")
				}
			}
		}
		if m == nil {
			t.Errorf("%s: chroniclr hook is not registered", ev)
			continue
		}
		if ts == nil {
			continue
		}
		for _, tool := range all {
			if want := strings.Contains(" "+strings.Join(ts, " ")+" ", " "+tool+" "); m.MatchString(tool) != want {
				t.Errorf("%s: matcher %q matches %s: %v, want %v", ev, m, tool, !want, want)
			}
		}
	}
	for ev := range hooks {
		if _, ok := want[ev]; !ok {
			t.Errorf("%s is registered but not handled", ev)
		}
	}
}

// The plugin's probe at the start of a session says nothing when the
// command knows its release, and tells the agent when the command is
// older than the release check or missing.
func TestThePluginsProbeCatchesACommandOlderThanTheCheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stubs are shell scripts")
	}
	var probe string
	for _, h := range hooksJSON(t)["SessionStart"] {
		for _, c := range h.Hooks {
			if strings.Contains(c.Command, "version -q") {
				probe = c.Command
			}
		}
	}
	if probe == "" {
		t.Fatal("no probe at SessionStart")
	}
	for _, tc := range []struct {
		name, stub string // stub: the chroniclr on PATH ("": none)
		told       bool
	}{
		{"knows its release", "#!/bin/sh\nexit 0\n", false},
		{"older: version is an unknown command", "#!/bin/sh\necho 'unknown command' >&2\nexit 2\n", true},
		{"missing", "", true},
	} {
		bin := t.TempDir()
		if tc.stub != "" {
			os.WriteFile(filepath.Join(bin, "chroniclr"), []byte(tc.stub), 0o755)
		}
		cmd := exec.Command("/bin/sh", "-c", probe)
		cmd.Env = []string{"PATH=" + bin}
		out, err := cmd.Output()
		if err != nil || strings.Contains(string(out), "older than this plugin") != tc.told {
			t.Errorf("%s: err %v, output %q", tc.name, err, out)
		}
	}
}
