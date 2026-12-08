// Package sourcecache keeps what has been observed of sources outside the
// corpus, on the user's machine: catalogs of the sources each adapter
// listed, snapshots that were read, and what each corpus needs offline. It
// is a cache: losing it costs calls to the services, never knowledge,
// since whether a source was examined is kept only in the corpus.
package sourcecache

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/kawasima/chroniclr/internal/digest"
	"github.com/kawasima/chroniclr/internal/filelock"
	"github.com/kawasima/chroniclr/internal/source"
)

// Dir returns where the cache is kept: $CHRONICLR_CACHE_DIR, which must be
// absolute, or chroniclr/sources under the user's cache directory.
func Dir() (string, error) {
	if d := os.Getenv("CHRONICLR_CACHE_DIR"); d != "" {
		if !filepath.IsAbs(d) {
			return "", fmt.Errorf("CHRONICLR_CACHE_DIR must be an absolute path, not %q", d)
		}
		return d, nil
	}
	d, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "chroniclr", "sources"), nil
}

// Store is the cache at one directory.
type Store struct{ dir string }

// Open returns the store at Dir.
func Open() (*Store, error) {
	d, err := Dir()
	if err != nil {
		return nil, err
	}
	return &Store{dir: d}, nil
}

// At returns the store at dir.
func At(dir string) *Store { return &Store{dir: dir} }

// Key names a catalog: what an adapter of Kind, observing as Account,
// lists for the corpus with identity Corpus. Catalogs of different keys
// are never mixed, so a cursor of one account or host never skips what
// another would list.
type Key struct {
	Kind    string `json:"kind"`
	Account string `json:"account"`
	Corpus  string `json:"corpus"`
}

func (k Key) file() string {
	sum := digest.Fields(k.Kind, k.Account, k.Corpus)
	return hex.EncodeToString(sum[:16]) + ".json"
}

// Catalog is what one key's listings have observed. The cursor and the
// observations are written together, so that the cursor never passes a
// source the catalog does not hold.
type Catalog struct {
	Key         Key                           `json:"key"`
	Cursor      string                        `json:"cursor"`
	LastAttempt time.Time                     `json:"lastAttempt"`
	LastSuccess time.Time                     `json:"lastSuccess"`
	Sources     map[string]source.Observation `json:"sources"`
	// Refused holds the scope of each source listed that the corpus may
	// not import, by source ID; listing it again in a permitted scope
	// takes it out.
	Refused map[string]string `json:"refused,omitempty"`
}

// Corpus is what the cache keeps for one corpus: the catalogs that serve
// it, the descriptions of its kinds, for finding references offline, the
// sources locators were resolved to, observations of sources found by
// reference rather than listed, and when each source was first seen
// needing examination.
type Corpus struct {
	Identity     string                        `json:"identity"`
	Catalogs     map[string]Key                `json:"catalogs"`
	Descriptions map[string]source.Description `json:"descriptions"`
	Resolved     map[string]string             `json:"resolved"`
	Referenced   map[string]source.Observation `json:"referenced"`
	FirstSeen    map[string]time.Time          `json:"firstSeen"`
	// Found holds the references found in the messages of the canonical
	// branch's commits, by locator, up to Scanned, the last commit
	// searched.
	Found   map[string]source.Reference `json:"found"`
	Scanned string                      `json:"scanned,omitempty"`
	// Refused holds the locators and sources that resolved to a scope the
	// corpus may not import, by locator or source ID, with the policy
	// they were refused under; they are not asked for again under it.
	Refused map[string]Refusal `json:"refused"`
	// ReadAt holds when each source was last read whole.
	ReadAt map[string]time.Time `json:"readAt"`
}

// Refusal is a scope a reference was found in that a policy refused.
type Refusal struct {
	Scope  string `json:"scope"`
	Policy string `json:"policy"`
}

func (s *Store) catalogPath(k Key) string { return filepath.Join(s.dir, "catalogs", k.file()) }

func (s *Store) corpusPath(identity string) string {
	sum := digest.Fields(identity)
	return filepath.Join(s.dir, "corpora", hex.EncodeToString(sum[:16])+".json")
}

// Catalog reads the catalog of k; one never written is empty.
func (s *Store) Catalog(k Key) (*Catalog, error) {
	c := &Catalog{Key: k, Sources: map[string]source.Observation{}}
	if err := readJSON(s.catalogPath(k), c); err != nil {
		return nil, err
	}
	if c.Key != k {
		return nil, fmt.Errorf("the catalog at %s is for another key", s.catalogPath(k))
	}
	return c, nil
}

// UpdateCatalog applies fn to the catalog of k under a lock and writes the
// result atomically when fn succeeds.
func (s *Store) UpdateCatalog(k Key, fn func(*Catalog) error) error {
	return s.update(s.catalogPath(k), func() (any, error) {
		c, err := s.Catalog(k)
		if errors.Is(err, ErrCorrupt) {
			c, err = &Catalog{Key: k, Sources: map[string]source.Observation{}}, nil
		}
		if err != nil {
			return nil, err
		}
		return c, fn(c)
	})
}

// Corpus reads what the cache keeps for a corpus.
func (s *Store) Corpus(identity string) (*Corpus, error) {
	c := emptyCorpus(identity)
	if err := readJSON(s.corpusPath(identity), c); err != nil {
		return nil, err
	}
	if c.Identity != identity {
		return nil, fmt.Errorf("the cache at %s is for another corpus", s.corpusPath(identity))
	}
	fresh := emptyCorpus(identity)
	if c.Catalogs == nil {
		c.Catalogs = fresh.Catalogs
	}
	if c.Descriptions == nil {
		c.Descriptions = fresh.Descriptions
	}
	if c.Resolved == nil {
		c.Resolved = fresh.Resolved
	}
	if c.Referenced == nil {
		c.Referenced = fresh.Referenced
	}
	if c.FirstSeen == nil {
		c.FirstSeen = fresh.FirstSeen
	}
	if c.Found == nil {
		c.Found = fresh.Found
	}
	if c.Refused == nil {
		c.Refused = fresh.Refused
	}
	if c.ReadAt == nil {
		c.ReadAt = fresh.ReadAt
	}
	return c, nil
}

func emptyCorpus(identity string) *Corpus {
	return &Corpus{Identity: identity, Catalogs: map[string]Key{}, Descriptions: map[string]source.Description{},
		Resolved: map[string]string{}, Referenced: map[string]source.Observation{}, FirstSeen: map[string]time.Time{},
		Found: map[string]source.Reference{}, Refused: map[string]Refusal{},
		ReadAt: map[string]time.Time{}}
}

// UpdateCorpus applies fn to what the cache keeps for a corpus under a
// lock and writes the result atomically when fn succeeds.
func (s *Store) UpdateCorpus(identity string, fn func(*Corpus) error) error {
	return s.update(s.corpusPath(identity), func() (any, error) {
		c, err := s.Corpus(identity)
		if errors.Is(err, ErrCorrupt) {
			c, err = emptyCorpus(identity), nil
		}
		if err != nil {
			return nil, err
		}
		return c, fn(c)
	})
}

func (s *Store) update(path string, fn func() (any, error)) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	release, err := filelock.Lock(path + ".lock")
	if err != nil {
		return err
	}
	defer release()
	v, err := fn()
	if err != nil {
		return err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return filelock.WriteAtomic(path, data)
}

func (s *Store) snapshotPath(id, revision string) string {
	src, rev := digest.Fields(id), digest.Fields(revision)
	return filepath.Join(s.dir, "snapshots", hex.EncodeToString(src[:16]), hex.EncodeToString(rev[:16])+".json")
}

// PutSnapshot keeps a snapshot, with the scope it was read in.
func (s *Store) PutSnapshot(snap source.Snapshot) error {
	path := s.snapshotPath(snap.Source, snap.Revision)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	return filelock.WriteAtomic(path, data)
}

// Snapshot returns the snapshot of a source at a revision, if kept. It is
// the caller's to check that the snapshot's scope may be imported before
// showing anything of it; source.Access does.
func (s *Store) Snapshot(id, revision string) (source.Snapshot, bool, error) {
	var snap source.Snapshot
	err := readJSON(s.snapshotPath(id, revision), &snap)
	switch {
	case err != nil:
		return snap, false, err
	case snap.Source == "":
		return snap, false, nil
	case snap.Source != id || snap.Revision != revision:
		return snap, false, fmt.Errorf("the snapshot kept for %s at %s is of another source or revision", id, revision)
	}
	return snap, true, nil
}

// ErrCorrupt is returned for a cache file that cannot be decoded. The
// cache can be rebuilt, so writers start such a file over.
var ErrCorrupt = errors.New("the cache file cannot be read")

// readJSON decodes the file at path into v; a file that is not there
// leaves v as it is.
func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%w: %s: %v", ErrCorrupt, path, err)
	}
	return nil
}
