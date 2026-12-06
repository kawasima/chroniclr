// Package chroniclr holds what the command and the Claude Code plugin share.
package chroniclr

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
)

// The plugin's manifest is the one place the version is written: the
// command is built with it, and the plugin is installed with it.
//
//go:embed plugin/.claude-plugin/plugin.json
var manifest []byte

// Version returns the release the command was built from. It is read when
// asked, not when the program starts, since few hooks ask.
func Version() string {
	v, _ := ManifestVersion(manifest) // the release check keeps it readable
	return v
}

// ManifestVersion reads the version of a plugin manifest.
func ManifestVersion(b []byte) (string, error) {
	var m struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return "", fmt.Errorf("plugin manifest: %w", err)
	}
	return m.Version, nil
}

var semver = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// Release is a version, MAJOR.MINOR.PATCH.
type Release [3]int

// ParseRelease reads a version written MAJOR.MINOR.PATCH.
func ParseRelease(s string) (Release, error) {
	m := semver.FindStringSubmatch(s)
	if m == nil {
		return Release{}, fmt.Errorf("version %q is not MAJOR.MINOR.PATCH", s)
	}
	var r Release
	for i := range r {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return Release{}, fmt.Errorf("version %q: %w", s, err)
		}
		r[i] = n
	}
	return r, nil
}

// Before reports whether r is an earlier release than o.
func (r Release) Before(o Release) bool {
	for i := range r {
		if r[i] != o[i] {
			return r[i] < o[i]
		}
	}
	return false
}
