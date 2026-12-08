package source

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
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

// DefaultKind is the one kind of source a corpus may import from its own
// origin without a grant.
const DefaultKind = "github"

// Scopes returns the scopes, as grant patterns, from which sources of kind
// may be imported into the corpus with identity into: github:<into> for
// the default kind, and the patterns of every grant into it for that kind.
// A kind with none may not be observed for the corpus at all. A corpus
// with no identity is granted nothing.
func (p Policy) Scopes(into, kind string) []string {
	if into == "" {
		return nil
	}
	var out []string
	if kind == DefaultKind {
		out = append(out, kind+":"+into)
	}
	for _, g := range p.Imports {
		if !strings.EqualFold(g.Into, into) {
			continue
		}
		for _, f := range g.From {
			if k, _, _ := strings.Cut(f, ":"); k == kind && !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
	}
	return out
}

// Allows reports whether sources of kind in scope may be imported into the
// corpus with identity into: whether scope matches one of Scopes, as
// path.Match matches, without case when fold is set, as the kind's adapter
// says its scopes compare. Anything else, another kind of source included,
// needs a grant: what a kind calls a scope is its adapter's to say, and
// nothing proves it is the origin's.
func (p Policy) Allows(into, kind, scope string, fold bool) bool {
	if !strings.HasPrefix(scope, kind+":") {
		return false
	}
	for _, f := range p.Scopes(into, kind) {
		if fold {
			f, scope := strings.ToLower(f), strings.ToLower(scope)
			if ok, _ := path.Match(f, scope); ok {
				return true
			}
			continue
		}
		if ok, _ := path.Match(f, scope); ok {
			return true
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
			// A grant names its kind literally, so that which kinds a
			// corpus may observe is known before any adapter runs.
			if k, _, ok := strings.Cut(f, ":"); !ok || !corpus.ValidSourceKind(k) {
				return p, fmt.Errorf("%s: pattern %q does not begin with a kind of source and a colon, such as github:", file, f)
			}
		}
	}
	return p, nil
}
