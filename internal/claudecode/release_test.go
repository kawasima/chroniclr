package claudecode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kawasima/chroniclr"
)

// A plugin of another release than the command is told, to the agent and
// the person both, before what SessionStart had to say; the same release
// is not mentioned, nor is it when no plugin runs the hook.
func TestWithReleaseTellsWhenThePluginIsAnotherRelease(t *testing.T) {
	if chroniclr.Version() == "" {
		t.Fatal("the command has no version: the plugin manifest it embeds has none")
	}
	for _, tc := range []struct {
		name, manifest string // "-": no plugin runs the hook
		told           bool
	}{
		{"same release", `{"version":"` + chroniclr.Version() + `"}`, false},
		{"other release", `{"version":"0.0.1"}`, true},
		{"no manifest", "", true},
		{"no plugin", "-", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plugin := ""
			if tc.manifest != "-" {
				plugin = t.TempDir()
				if tc.manifest != "" {
					os.Mkdir(filepath.Join(plugin, ".claude-plugin"), 0o755)
					if err := os.WriteFile(filepath.Join(plugin, ".claude-plugin", "plugin.json"), []byte(tc.manifest), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			t.Setenv("CLAUDE_PLUGIN_ROOT", plugin)
			for _, before := range []*output{nil, addContext("SessionStart", "The rest.")} {
				out := withRelease(before)
				if !tc.told {
					if out != before || (out != nil && out.SystemMessage != "") {
						t.Errorf("told although it need not be: %+v", out)
					}
					continue
				}
				ctx := out.HookSpecificOutput.AdditionalContext
				if !strings.Contains(out.SystemMessage, "version "+chroniclr.Version()) || !strings.HasPrefix(ctx, out.SystemMessage) ||
					(before != nil && !strings.HasSuffix(ctx, "The rest.")) {
					t.Errorf("not told, or what SessionStart said was lost: %+v", out.HookSpecificOutput)
				}
			}
		})
	}
}
