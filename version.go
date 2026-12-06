// Package chroniclr holds what the command and the Claude Code plugin share.
package chroniclr

import (
	_ "embed"
	"encoding/json"
)

// The plugin's manifest is the one place the version is written: the
// command is built with it, and the plugin is installed with it.
//
//go:embed plugin/.claude-plugin/plugin.json
var manifest []byte

// Version returns the release the command was built from. It is read when
// asked, not when the program starts: every hook is a process of its own,
// and only SessionStart asks.
func Version() string { return ManifestVersion(manifest) }

// ManifestVersion reads the version of a plugin manifest, or "" if it has
// none.
func ManifestVersion(b []byte) string {
	var m struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(b, &m) != nil {
		return ""
	}
	return m.Version
}
