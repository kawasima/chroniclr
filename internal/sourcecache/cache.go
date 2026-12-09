// Package sourcecache keeps what has been observed of sources outside the
// corpus, on the user's machine: the observations each account made, the
// catalogs of what each listing found, snapshots that were read, and what
// each corpus needs offline. Everything kept is a fact or progress keyed by
// everything it holds under; nothing kept is a conclusion, such as whether
// a source needs examining, which is derived when asked. It is a cache:
// losing it costs calls to the services, never knowledge, since whether a
// source was examined is kept only in the corpus.
package sourcecache

import (
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// Store is the cache at one directory. ctx bounds the wait for its locks,
// none when it is nil.
type Store struct {
	dir string
	ctx context.Context
}

// Open returns the store at Dir, whose locks are waited for within ctx.
func Open(ctx context.Context) (*Store, error) {
	d, err := Dir()
	if err != nil {
		return nil, err
	}
	return &Store{dir: d, ctx: ctx}, nil
}

// Dir returns the directory of the store.
func (s *Store) Dir() string { return s.dir }

// At returns the store at dir.
func At(dir string) *Store { return &Store{dir: dir} }

// Account names the observations of one kind as one account: what an
// account sees of a source is a fact about the source under that account,
// kept apart from what another account sees.
type Account struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Observations is what one account has observed of sources of one kind.
// Each record is a fact, replaced whole and only by one of its own sort
// with a higher Seq: Seq is taken from this file, under its lock, when a
// request is issued, so records are ordered by when they were asked for,
// whatever the clocks say, and a late answer never replaces a newer one.
// Records of different sorts establish different facts, so one never
// replaces or cancels another: Seq orders the attempts at one fact.
// Whether a source may be imported, and whether it needs examining, is
// derived from these records when asked, never stored.
type Observations struct {
	Account  Account             `json:"account"`
	Seq      int64               `json:"seq"`
	Sources  map[string]*Records `json:"sources"`
	Resolved map[string]Resolved `json:"resolved"`
}

// Records are the latest facts observed of one source, and the latest
// failed attempt at each sort of them.
type Records struct {
	// Meta is the latest observation without reading: a listing's or a
	// resolution's.
	Meta *Meta `json:"meta,omitempty"`
	// Read is the latest read whole.
	Read *Read `json:"read,omitempty"`
	// MetaFailure is the latest attempt to observe the source that failed:
	// a resolution, or the first step of a read. It says that what the
	// source is now is not known, until a Meta or Read with a higher Seq.
	MetaFailure *Failure `json:"metaFailure,omitempty"`
	// ReadFailure is the latest attempt to read the source whole that
	// failed after it was observed. Only a Read with a higher Seq makes its
	// content known again: an observation says nothing of the content.
	ReadFailure *Failure `json:"readFailure,omitempty"`
}

// Meta is an observation of a source without reading it.
type Meta struct {
	source.Observation
	Seq int64     `json:"seq"`
	At  time.Time `json:"at"`
}

// Read is what a read of a source found: the observation it read at, the
// revision, and when its content last changed.
type Read struct {
	source.Observation
	Revision string `json:"revision"`
	// ContentChangedAt is when the content last changed: the read
	// before's when the revision is the same; else the latest item change,
	// or, when no item changed after the read before's ContentChangedAt, as
	// when something was removed, the time of this read, which stands in
	// for it.
	ContentChangedAt time.Time `json:"contentChangedAt"`
	Seq              int64     `json:"seq"`
	At               time.Time `json:"at"`
}

// Failure is an attempt to observe or read a source that failed, with why.
type Failure struct {
	Reason string    `json:"reason"`
	Seq    int64     `json:"seq"`
	At     time.Time `json:"at"`
}

// Resolved is what a locator was found to name: a source, or nothing; and
// the latest attempt to resolve it that failed.
type Resolved struct {
	Source  string    `json:"source,omitempty"`
	Missing bool      `json:"missing,omitempty"`
	Seq     int64     `json:"seq"`
	At      time.Time `json:"at"`
	Failure *Failure  `json:"failure,omitempty"`
}

// Answered reports whether the locator was answered, by a source or as
// missing, after its latest failed attempt.
func (r Resolved) Answered() bool {
	return (r.Source != "" || r.Missing) && (r.Failure == nil || r.Seq > r.Failure.Seq)
}

func (o *Observations) records(id string) *Records {
	if o.Sources == nil {
		o.Sources = map[string]*Records{}
	}
	r := o.Sources[id]
	if r == nil {
		r = &Records{}
		o.Sources[id] = r
	}
	return r
}

// Observe keeps m unless a later observation of the source is kept.
func (o *Observations) Observe(m Meta) {
	r := o.records(m.Source)
	if r.Meta == nil || m.Seq > r.Meta.Seq {
		r.Meta = &m
	}
}

// PutRead keeps what a read found unless a later read is kept. changed is
// the latest change its items say; ContentChangedAt is derived from it and
// the read before.
func (o *Observations) PutRead(rd Read, changed time.Time) {
	r := o.records(rd.Source)
	if r.Read != nil && rd.Seq <= r.Read.Seq {
		return
	}
	rd.ContentChangedAt = changed
	switch prev := r.Read; {
	case prev == nil:
	case prev.Revision == rd.Revision:
		rd.ContentChangedAt = prev.ContentChangedAt
	case !changed.After(prev.ContentChangedAt):
		rd.ContentChangedAt = rd.At
	}
	if rd.ContentChangedAt.IsZero() {
		rd.ContentChangedAt = rd.CreatedAt
	}
	r.Read = &rd
}

// FailMeta keeps a failed attempt to observe a source unless a later one
// is kept.
func (o *Observations) FailMeta(id string, f Failure) {
	r := o.records(id)
	if r.MetaFailure == nil || f.Seq > r.MetaFailure.Seq {
		r.MetaFailure = &f
	}
}

// FailRead keeps a failed attempt to read a source unless a later one is
// kept.
func (o *Observations) FailRead(id string, f Failure) {
	r := o.records(id)
	if r.ReadFailure == nil || f.Seq > r.ReadFailure.Seq {
		r.ReadFailure = &f
	}
}

// Resolve keeps what a locator was found to name unless a later answer is
// kept; the failure kept with it stays.
func (o *Observations) Resolve(locator string, res Resolved) {
	if o.Resolved == nil {
		o.Resolved = map[string]Resolved{}
	}
	old, ok := o.Resolved[locator]
	if !ok || res.Seq > old.Seq {
		res.Failure = old.Failure
		o.Resolved[locator] = res
	}
}

// FailResolve keeps a failed attempt to resolve a locator unless a later
// one is kept; what it was found to name before stays.
func (o *Observations) FailResolve(locator string, f Failure) {
	if o.Resolved == nil {
		o.Resolved = map[string]Resolved{}
	}
	r := o.Resolved[locator]
	if r.Failure == nil || f.Seq > r.Failure.Seq {
		r.Failure = &f
		o.Resolved[locator] = r
	}
}

func (s *Store) observationsPath(a Account) string {
	sum := digest.Fields(a.Kind, a.Name)
	return filepath.Join(s.dir, "observations", hex.EncodeToString(sum[:16])+".json")
}

// Observations reads what account a has observed.
func (s *Store) Observations(a Account) (*Observations, error) {
	o := &Observations{Account: a}
	if err := readJSON(s.observationsPath(a), o); err != nil {
		return nil, err
	}
	if o.Account != a {
		return nil, fmt.Errorf("the observations at %s are of another account", s.observationsPath(a))
	}
	return o, nil
}

// UpdateObservations applies fn to what account a has observed under a
// lock and writes the result atomically when fn succeeds.
func (s *Store) UpdateObservations(a Account, fn func(*Observations) error) error {
	return s.update(s.observationsPath(a), func() (any, error) {
		o, err := s.Observations(a)
		if errors.Is(err, ErrCorrupt) {
			o, err = &Observations{Account: a}, nil
		}
		if err != nil {
			return nil, err
		}
		return o, fn(o)
	})
}

// Begin takes the next Seq of account a's observations, for a request
// about to be issued.
func (s *Store) Begin(a Account) (int64, error) {
	var seq int64
	err := s.UpdateObservations(a, func(o *Observations) error {
		o.Seq++
		seq = o.Seq
		return nil
	})
	return seq, err
}

// Key names a catalog: what the adapter of Kind, observing as Account,
// lists for the corpus with identity Corpus when asked for the scopes
// whose digest is Scopes. A cursor holds only for all four: another
// account, corpus or set of permitted scopes lists from the start.
type Key struct {
	Kind    string `json:"kind"`
	Account string `json:"account"`
	Corpus  string `json:"corpus"`
	Scopes  string `json:"scopes"`
}

// ScopesDigest identifies a set of permitted scopes in a Key.
func ScopesDigest(scopes []string) string {
	sorted := slices.Sorted(slices.Values(scopes))
	sum := digest.Fields(sorted...)
	return hex.EncodeToString(sum[:8])
}

func (k Key) file() string {
	sum := digest.Fields(k.Kind, k.Account, k.Corpus, k.Scopes)
	return hex.EncodeToString(sum[:16]) + ".json"
}

// Catalog is which sources one key's listings found, and where the next
// listing goes on from. A full listing, from the empty cursor, replaces
// Listed, so a source deleted or moved out is no longer listed.
type Catalog struct {
	Key         Key             `json:"key"`
	Cursor      string          `json:"cursor"`
	LastAttempt time.Time       `json:"lastAttempt"`
	LastSuccess time.Time       `json:"lastSuccess"`
	LastFull    time.Time       `json:"lastFull"`
	Listed      map[string]bool `json:"listed"`
	// Failure says why the last listing failed, empty when it succeeded.
	Failure string `json:"failure,omitempty"`
}

// Corpus is what the cache keeps for one corpus: the catalog each kind was
// last listed into; the latest description of each kind, which names the
// account it was last observed as and the patterns that find references
// offline; and whether the latest attempt to describe it failed.
type Corpus struct {
	Identity     string                        `json:"identity"`
	Catalogs     map[string]Key                `json:"catalogs"`
	Descriptions map[string]source.Description `json:"descriptions"`
	// Undescribed says, for a kind whose latest attempt to describe it
	// failed, why: nothing of the kind was observed since.
	Undescribed map[string]Failure `json:"undescribed,omitempty"`
	// Seq numbers the requests to describe a kind for the corpus, each
	// taken before the request is made (BeginDescription).
	Seq int64 `json:"seq,omitempty"`
	// Described holds, for each kind, the number of the request whose
	// description or failure is kept: the answer to an earlier request,
	// arriving late, never replaces it.
	Described map[string]int64 `json:"described,omitempty"`
}

// Describe keeps d as what kind was described as, by the request seq,
// unless a later request's answer is kept.
func (c *Corpus) Describe(kind string, d source.Description, seq int64) {
	if seq <= c.Described[kind] {
		return
	}
	c.Descriptions[kind], c.Described[kind] = d, seq
	delete(c.Undescribed, kind)
}

// FailDescribe keeps f as why kind could not be described by the request
// f.Seq, unless a later request's answer is kept.
func (c *Corpus) FailDescribe(kind string, f Failure) {
	if f.Seq <= c.Described[kind] {
		return
	}
	c.Undescribed[kind], c.Described[kind] = f, f.Seq
}

// Scan is what searching the canonical branch's commit messages found, by
// locator: everything up to Tip, with the reference patterns whose digest
// is Patterns. Found holds only for both.
type Scan struct {
	Tip      string                      `json:"tip"`
	Patterns string                      `json:"patterns"`
	Found    map[string]source.Reference `json:"found"`
}

func (s *Store) catalogPath(k Key) string { return filepath.Join(s.dir, "catalogs", k.file()) }

func (s *Store) corpusPath(identity string) string {
	sum := digest.Fields(identity)
	return filepath.Join(s.dir, "corpora", hex.EncodeToString(sum[:16])+".json")
}

func (s *Store) scanPath(identity, repository string) string {
	sum := digest.Fields(identity, repository)
	return filepath.Join(s.dir, "scans", hex.EncodeToString(sum[:16])+".json")
}

// Catalog reads the catalog of k; one never written is empty.
func (s *Store) Catalog(k Key) (*Catalog, error) {
	c := &Catalog{Key: k}
	if err := readJSON(s.catalogPath(k), c); err != nil {
		return nil, err
	}
	if c.Key != k {
		return nil, fmt.Errorf("the catalog at %s is for another key", s.catalogPath(k))
	}
	if c.Listed == nil {
		c.Listed = map[string]bool{}
	}
	return c, nil
}

// UpdateCatalog applies fn to the catalog of k under a lock and writes the
// result atomically when fn succeeds.
func (s *Store) UpdateCatalog(k Key, fn func(*Catalog) error) error {
	return s.update(s.catalogPath(k), func() (any, error) {
		c, err := s.Catalog(k)
		if errors.Is(err, ErrCorrupt) {
			c, err = &Catalog{Key: k, Listed: map[string]bool{}}, nil
		}
		if err != nil {
			return nil, err
		}
		return c, fn(c)
	})
}

// Corpus reads what the cache keeps for a corpus.
func (s *Store) Corpus(identity string) (*Corpus, error) {
	c := &Corpus{Identity: identity}
	if err := readJSON(s.corpusPath(identity), c); err != nil {
		return nil, err
	}
	if c.Identity != identity {
		return nil, fmt.Errorf("the cache at %s is for another corpus", s.corpusPath(identity))
	}
	if c.Catalogs == nil {
		c.Catalogs = map[string]Key{}
	}
	if c.Descriptions == nil {
		c.Descriptions = map[string]source.Description{}
	}
	if c.Undescribed == nil {
		c.Undescribed = map[string]Failure{}
	}
	if c.Described == nil {
		c.Described = map[string]int64{}
	}
	return c, nil
}

// UpdateCorpus applies fn to what the cache keeps for a corpus under a
// lock and writes the result atomically when fn succeeds.
func (s *Store) UpdateCorpus(identity string, fn func(*Corpus) error) error {
	return s.update(s.corpusPath(identity), func() (any, error) {
		c, err := s.Corpus(identity)
		if errors.Is(err, ErrCorrupt) {
			c, err = &Corpus{Identity: identity, Catalogs: map[string]Key{}, Descriptions: map[string]source.Description{}, Undescribed: map[string]Failure{}, Described: map[string]int64{}}, nil
		}
		if err != nil {
			return nil, err
		}
		return c, fn(c)
	})
}

// BeginDescription takes the number of a request to describe a kind for
// the corpus with identity, before the request is made.
func (s *Store) BeginDescription(identity string) (int64, error) {
	var seq int64
	err := s.UpdateCorpus(identity, func(c *Corpus) error {
		c.Seq++
		seq = c.Seq
		return nil
	})
	return seq, err
}

// Scan reads what was found searching the canonical branch of the corpus
// with identity in the repository whose Git directory is repository.
func (s *Store) Scan(identity, repository string) (*Scan, error) {
	c := &Scan{}
	if err := readJSON(s.scanPath(identity, repository), c); err != nil {
		return nil, err
	}
	if c.Found == nil {
		c.Found = map[string]source.Reference{}
	}
	return c, nil
}

// UpdateScan applies fn to a scan under a lock and writes the result
// atomically when fn succeeds.
func (s *Store) UpdateScan(identity, repository string, fn func(*Scan) error) error {
	return s.update(s.scanPath(identity, repository), func() (any, error) {
		c, err := s.Scan(identity, repository)
		if errors.Is(err, ErrCorrupt) {
			c, err = &Scan{Found: map[string]source.Reference{}}, nil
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
	release, err := filelock.Lock(cmp.Or(s.ctx, context.Background()), path+".lock")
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

// snapshotDir holds the snapshots of a source at a revision, one file for
// each scope it was read in: a revision is the content, and what a read
// made of it in its scope, such as the references its relative links
// resolve to, is kept beside it, never over another scope's.
func (s *Store) snapshotDir(id, revision string) string {
	src, rev := digest.Fields(id), digest.Fields(revision)
	return filepath.Join(s.dir, "snapshots", hex.EncodeToString(src[:16]), hex.EncodeToString(rev[:16]))
}

func scopeFile(scope string) string {
	sum := digest.Fields(scope)
	return hex.EncodeToString(sum[:16]) + ".json"
}

// PutSnapshot keeps a snapshot under the scope it was read in.
func (s *Store) PutSnapshot(snap source.Snapshot) error {
	dir := s.snapshotDir(snap.Source, snap.Revision)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	return filelock.WriteAtomic(filepath.Join(dir, scopeFile(snap.Scope)), data)
}

// Snapshots returns every snapshot kept of a source at a revision, one for
// each scope it was read in, ordered by scope. It is the caller's to check
// that a snapshot's scope may be imported before showing anything of it;
// source.Access does.
func (s *Store) Snapshots(id, revision string) ([]source.Snapshot, error) {
	dir := s.snapshotDir(id, revision)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []source.Snapshot
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		var snap source.Snapshot
		path := filepath.Join(dir, e.Name())
		if err := readJSON(path, &snap); err != nil {
			return nil, err
		}
		if snap.Source != id || snap.Revision != revision || scopeFile(snap.Scope) != e.Name() {
			return nil, fmt.Errorf("the snapshot kept at %s is of another source, revision or scope", path)
		}
		out = append(out, snap)
	}
	slices.SortFunc(out, func(a, b source.Snapshot) int { return strings.Compare(a.Scope, b.Scope) })
	return out, nil
}

// Periods is when each need to examine a source of one corpus began: by
// source, and by the heads the need is against, their IDs sorted and
// joined by commas, empty for a source never examined. A need is history,
// not something the source shows now: an issue edited every day shows only
// its last edit, and two working trees whose examinations differ need
// different things of one source. A period ends when its source is
// examined against the same heads.
type Periods struct {
	Identity string                          `json:"identity"`
	Since    map[string]map[string]time.Time `json:"since"`
}

// HeadsKey is how Periods names the heads a need is against.
func HeadsKey(heads []string) string {
	return strings.Join(slices.Sorted(slices.Values(heads)), ",")
}

func (s *Store) periodsPath(identity string) string {
	sum := digest.Fields(identity)
	return filepath.Join(s.dir, "periods", hex.EncodeToString(sum[:16])+".json")
}

// Periods reads when the needs of a corpus began.
func (s *Store) Periods(identity string) (*Periods, error) {
	p := &Periods{Identity: identity}
	if err := readJSON(s.periodsPath(identity), p); err != nil {
		return nil, err
	}
	if p.Identity != identity {
		return nil, fmt.Errorf("the periods at %s are for another corpus", s.periodsPath(identity))
	}
	if p.Since == nil {
		p.Since = map[string]map[string]time.Time{}
	}
	return p, nil
}

// UpdatePeriods applies fn to when the needs of a corpus began, under a
// lock, and writes the result atomically when fn succeeds.
func (s *Store) UpdatePeriods(identity string, fn func(*Periods) error) error {
	return s.update(s.periodsPath(identity), func() (any, error) {
		p, err := s.Periods(identity)
		if errors.Is(err, ErrCorrupt) {
			p, err = &Periods{Identity: identity, Since: map[string]map[string]time.Time{}}, nil
		}
		if err != nil {
			return nil, err
		}
		return p, fn(p)
	})
}

// Begin keeps that the need of id against heads began at, unless it is
// known to have begun already.
func (p *Periods) Begin(id, heads string, at time.Time) {
	if _, ok := p.Since[id][heads]; ok {
		return
	}
	if p.Since[id] == nil {
		p.Since[id] = map[string]time.Time{}
	}
	p.Since[id][heads] = at
}

// End forgets the need of id against heads: it was examined.
func (p *Periods) End(id, heads string) {
	delete(p.Since[id], heads)
	if len(p.Since[id]) == 0 {
		delete(p.Since, id)
	}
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
