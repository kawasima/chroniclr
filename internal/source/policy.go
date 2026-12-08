package source

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/kawasima/chroniclr/internal/corpus"
)

// ErrNotAuthorized is returned for a source the user has not permitted to
// be imported into the corpus at hand.
var ErrNotAuthorized = errors.New("not authorized")

// Policy says which sources may be imported into which corpus. It is the
// user's, never the repository's: being able to read a source does not
// mean its contents may be recorded in any corpus, and a reference found
// in a repository grants nothing.
type Policy struct {
	Imports []Grant `json:"imports"`
}

// Grant permits importing into the corpus Into (its identity, as Origin
// gives it) from the source scopes matching From, as path.Match matches.
type Grant struct {
	Into string   `json:"into"`
	From []string `json:"from"`
}

// Allows reports whether sources in scope, of kind, may be imported into
// the corpus with identity into. A corpus may import from its own origin
// repository by default; anything else needs a grant. A corpus with no
// identity is granted nothing. Scopes name hosts and paths, which are
// compared without case, as a scope written in text may spell them.
func (p Policy) Allows(into, kind, scope string) bool {
	if into == "" {
		return false
	}
	into, scope = strings.ToLower(into), strings.ToLower(scope)
	if scope == kind+":"+into {
		return true
	}
	for _, g := range p.Imports {
		if strings.ToLower(g.Into) != into {
			continue
		}
		for _, f := range g.From {
			if ok, _ := path.Match(strings.ToLower(f), scope); ok {
				return true
			}
		}
	}
	return false
}

// ConfigDir returns where the user's own settings for Chroniclr are kept:
// $CHRONICLR_CONFIG_DIR, which must be absolute, or the user configuration
// directory.
func ConfigDir() (string, error) {
	if d := os.Getenv("CHRONICLR_CONFIG_DIR"); d != "" {
		if !filepath.IsAbs(d) {
			return "", fmt.Errorf("CHRONICLR_CONFIG_DIR must be an absolute path, not %q", d)
		}
		return d, nil
	}
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "chroniclr"), nil
}

// LoadPolicy reads imports.yaml from the user's configuration directory.
// No file is the default policy, which permits only each corpus's origin.
func LoadPolicy() (Policy, error) {
	var p Policy
	dir, err := ConfigDir()
	if err != nil {
		return p, err
	}
	file := filepath.Join(dir, "imports.yaml")
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	g, err := corpus.ParseYAML(data)
	if err != nil {
		return p, fmt.Errorf("%s: %v", file, err)
	}
	raw, err := json.Marshal(g)
	if err != nil {
		return p, err
	}
	if err := strictJSON(raw, &p); err != nil {
		return p, fmt.Errorf("%s: %v", file, err)
	}
	for _, g := range p.Imports {
		for _, f := range g.From {
			if _, err := path.Match(f, ""); err != nil {
				return p, fmt.Errorf("%s: pattern %q: %v", file, f, err)
			}
		}
	}
	return p, nil
}
