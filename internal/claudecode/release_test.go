package claudecode

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr"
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

// A session whose start fails is still told that the releases differ.
func TestAFailedStartStillTellsTheRelease(t *testing.T) {
	plugin(t, `{"version":"0.0.1"}`)
	root := t.TempDir()
	// A file where the directory of decisions belongs: the records cannot
	// be loaded.
	os.Mkdir(filepath.Join(root, ".chroniclr"), 0o755)
	os.WriteFile(filepath.Join(root, ".chroniclr", "decisions"), nil, 0o644)
	o, _ := fire(t, root, map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
	if ctx := o.HookSpecificOutput.AdditionalContext; !strings.Contains(ctx, "version 0.0.1") || !strings.Contains(ctx, "could not start") {
		t.Errorf("not told: %q", ctx)
	}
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
