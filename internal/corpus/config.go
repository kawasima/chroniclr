package corpus

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/kawasima/chroniclr/internal/fsread"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"
)

// ConfigFile is the corpus's configuration, under its directory.
const ConfigFile = "config.yaml"

// Config is a corpus's configuration. It never grants permission to read
// or import a source.
type Config struct {
	SchemaVersion int                     `json:"schemaVersion"`
	Sources       map[string]SourceConfig `json:"sources,omitempty"`
}

// SourceConfig says when the sources of one kind are examined.
type SourceConfig struct {
	SettleAfter string `json:"settleAfter,omitempty"`
	MaxDeferral string `json:"maxDeferral,omitempty"`
}

var configSchema = sync.OnceValues(func() (*schema, error) {
	c := &compiler{docs: map[string]any{}, done: map[string]*schema{}}
	return c.compile("config.schema.json", "")
})

// kindOfSource is what a kind of source may be called: a plain name, so
// that it can name nothing but its adapter.
var kindOfSource = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// ValidSourceKind reports whether kind may name a kind of source.
func ValidSourceKind(kind string) bool { return kindOfSource.MatchString(kind) }

// ReadConfig reads the configuration of the corpus at root. A corpus with
// no configuration file has the default one.
func ReadConfig(root string) (Config, error) {
	cfg := Config{SchemaVersion: 1}
	path := filepath.Join(root, DirName, ConfigFile)
	data, err := fsread.File(path)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	g, err := ParseYAML(data)
	if err != nil {
		return cfg, fmt.Errorf("%s: %v", path, err)
	}
	s, err := configSchema()
	if err != nil {
		return cfg, fmt.Errorf("load schemas: %w", err)
	}
	if err := s.validate(g); err != nil {
		return cfg, fmt.Errorf("%s: %v", path, err)
	}
	raw, err := json.Marshal(g)
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, fmt.Errorf("%s: %v", path, err)
	}
	for kind := range cfg.Sources {
		if !ValidSourceKind(kind) {
			return cfg, fmt.Errorf("%s: %q is not a kind of source: a kind is a lowercase name of letters, digits and hyphens", path, kind)
		}
	}
	return cfg, nil
}

// Span reads a length of time as the configuration writes it, such as 7d,
// 12h or 30m; the empty string is def.
func Span(s string, def time.Duration) time.Duration {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s[:len(s)-1])
	if err != nil {
		return def
	}
	unit := map[byte]time.Duration{'d': 24 * time.Hour, 'h': time.Hour, 'm': time.Minute}[s[len(s)-1]]
	if unit == 0 {
		return def
	}
	return time.Duration(n) * unit
}
