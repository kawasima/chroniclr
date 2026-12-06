package claudecode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr"
)

// A session started with a plugin of another release than the command is
// told so, the agent and the person both; the same release is not
// mentioned, nor is it when no plugin runs the hook.
func TestSessionStartTellsWhenThePluginIsAnotherRelease(t *testing.T) {
	if chroniclr.Version == "" {
		t.Fatal("the command has no version: the plugin manifest it embeds has none")
	}
	dir := t.TempDir()
	for _, tc := range []struct {
		name, manifest string
		told           bool
	}{
		{"same release", `{"name":"chroniclr","version":"` + chroniclr.Version + `"}`, false},
		{"other release", `{"name":"chroniclr","version":"0.0.1"}`, true},
		{"no manifest", "", true},
		{"no plugin", "-", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plugin := filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "-"))
			if err := os.MkdirAll(filepath.Join(plugin, ".claude-plugin"), 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.manifest != "" && tc.manifest != "-" {
				if err := os.WriteFile(filepath.Join(plugin, ".claude-plugin", "plugin.json"), []byte(tc.manifest), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tc.manifest == "-" {
				plugin = ""
			}
			t.Setenv("CLAUDE_PLUGIN_ROOT", plugin)
			o, _ := fire(t, t.TempDir(), map[string]any{"hook_event_name": "SessionStart", "source": "startup"})
			told := strings.Contains(o.SystemMessage, "version "+chroniclr.Version)
			agentToo := o.SystemMessage != "" && strings.Contains(o.HookSpecificOutput.AdditionalContext, o.SystemMessage)
			if told != tc.told || agentToo != tc.told {
				t.Errorf("told = %v, want %v; output: %+v", told, tc.told, o)
			}
		})
	}
}
