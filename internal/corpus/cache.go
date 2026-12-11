package corpus

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash/crc32"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/filelock"
	"github.com/kawasima/chroniclr/internal/fsread"
)

// The record cache keeps, in Chroniclr's own cache directory (caches),
// one file for each corpus, every record a load found valid, as the JSON
// it was decoded from, keyed by its kind and the SHA-256 of its file's
// content, under the build that checked it. It keeps no conclusion: which
// files there are, whether each can be read and what the records mean
// together are found anew at every load. It is believed as far as the
// user's own files are, as the session state and the source cache are:
// nothing in the working tree, which whoever supplies the repository
// writes, is read as a cache. It is expendable, and nothing it does makes
// a load fail or wait for another process: a cache that is missing,
// cannot be read, is larger than recordCacheLimit, is found damaged by its
// checksum or was written by another build costs a full load; one that
// cannot be replaced at once is not written; and what a load keeps to
// write is bounded by the limit, as the file it reads is, past which it
// still takes what it read and writes nothing (recordCache).

// recordCacheLimit is the most a record cache may hold, about twice the
// cache of a corpus of 10,000 decisions; a larger corpus loads in full.
const recordCacheLimit = 64 << 20

// LoadCached is Load, taking each record whose file holds content this
// build has checked before from the record cache, without parsing or
// checking it again. A build whose sources cannot be identified (buildID)
// never uses the cache, nor does a corpus whose cache cannot be placed.
// Each command decides whether it loads so: validate and every write,
// whose result others rely on, read the files alone (Load), since build
// information does not record every input of a build.
func LoadCached(root string) *Corpus {
	f, ok := cacheFor(root)
	if !ok {
		return Load(root)
	}
	return loadCached(root, f)
}

// A cacheFile is where a record cache is kept, the build whose records it
// keeps and the most it may hold.
type cacheFile struct {
	path  string
	build [sha256.Size]byte
	limit int64
}

// cacheFor returns the record cache of the corpus at root for this build:
// in cacheDir, named by root with its symbolic links resolved, so that two
// spellings of a root that the links make one share it.
func cacheFor(root string) (cacheFile, bool) {
	id, dir, ok := caches()
	if !ok {
		return cacheFile{}, false
	}
	path, err := cachePath(dir, root)
	if err != nil {
		return cacheFile{}, false
	}
	return cacheFile{path, id, recordCacheLimit}, true
}

// caches returns this build and the directory where record caches are
// kept, chroniclr/records under the user's cache directory, when this
// build uses them: one whose sources cannot be identified (buildID) reads,
// writes and prunes none.
func caches() (build [sha256.Size]byte, dir string, ok bool) {
	build, ok = buildID()
	if !ok {
		return build, "", false
	}
	d, err := os.UserCacheDir()
	if err != nil {
		return build, "", false
	}
	return build, filepath.Join(d, "chroniclr", "records"), true
}

// cachePath is where in dir the record cache of the corpus at root is.
func cachePath(dir, root string) (string, error) {
	resolved, err := Resolve(root)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(resolved))
	return filepath.Join(dir, hex.EncodeToString(sum[:16])+cacheSuffix), nil
}

const cacheSuffix = ".cache"

// PruneCaches removes the record caches, and the temporary files a writer
// that died left, not written for age. A cache that is read but has no
// reason to be written is removed too, costing one full load.
func PruneCaches(age time.Duration) {
	if _, dir, ok := caches(); ok {
		pruneCaches(dir, age)
	}
}

func pruneCaches(dir string, age time.Duration) {
	entries, err := fsread.Dir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, cacheSuffix) && !strings.HasPrefix(name, filelock.TempPrefix) {
			continue
		}
		if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() && time.Since(fi.ModTime()) > age {
			os.Remove(filepath.Join(dir, name))
		}
	}
}

// loadCached is LoadCached with the cache f.
func loadCached(root string, f cacheFile) *Corpus {
	cache := f.read()
	c := load(root, cache)
	if cache.changed() {
		// The corpus loaded is what it is whether the cache is written.
		_ = f.write(cache)
	}
	return c
}

// buildID identifies the build running, the code that parses and checks
// records, by a SHA-256 of its build information, when that information
// names its sources: a module of a released version with its checksum, or
// a commit with nothing changed. A build with changes not committed, a
// dependency replaced by a directory, or no version or commit is not
// identified, since two such builds may differ in what they accept. Build
// information does not record everything: a build with -overlay, or with a
// file Git ignores added to a package, is taken for the build it names.
var buildID = sync.OnceValues(func() ([sha256.Size]byte, bool) {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return [sha256.Size]byte{}, false
	}
	return identify(bi)
})

// identify returns the identity of the build bi describes, as buildID.
func identify(bi *debug.BuildInfo) ([sha256.Size]byte, bool) {
	v := bi.Main.Version
	if v == "" || v == "(devel)" || strings.HasSuffix(v, "+dirty") || bi.Main.Replace != nil {
		return [sha256.Size]byte{}, false
	}
	settings := map[string]string{}
	for _, s := range bi.Settings {
		settings[s.Key] = s.Value
	}
	if _, inCheckout := settings["vcs"]; inCheckout {
		// Built in a checkout: Go gives it a version from the commit,
		// so the version says nothing of changes not committed.
		if settings["vcs.revision"] == "" || settings["vcs.modified"] != "false" {
			return [sha256.Size]byte{}, false
		}
	} else if bi.Main.Sum == "" {
		return [sha256.Size]byte{}, false
	}
	for _, d := range bi.Deps {
		m := d
		if d.Replace != nil {
			m = d.Replace
		}
		// A module without a checksum is a directory, which may hold
		// anything.
		if m.Sum == "" {
			return [sha256.Size]byte{}, false
		}
	}
	return sha256.Sum256([]byte(bi.String())), true
}

type recordKey struct {
	kind decision.Kind
	sum  [sha256.Size]byte
}

// A recordCache holds the records read from a cache file (read), each
// the JSON a record was decoded from once it passed every check, and those
// a load found valid (found), in the order found, which is the order they
// are written. A nil cache holds nothing and takes nothing.
//
// What a load keeps to write is charged, as its size in the file, against
// room, once a record is found valid under its file's name (keep); once a
// record does not fit, the cache keeps nothing more to write, drops what
// it kept and is not written, and the load goes on taking records from
// read. A record whose content two files hold is charged twice.
type recordCache struct {
	read  map[recordKey][]byte
	found map[recordKey][]byte
	keys  []recordKey
	// fresh is whether a record found was decoded from its file rather
	// than taken from read, as one read cannot be when it is damaged.
	fresh bool
	room  atomic.Int64
	full  atomic.Bool
}

func newRecordCache() *recordCache {
	return &recordCache{read: map[recordKey][]byte{}, found: map[recordKey][]byte{}}
}

// lookup returns the JSON read for the record of kind k whose file's
// content has the SHA-256 sum, or nil. Goroutines may look up at once.
func (c *recordCache) lookup(k decision.Kind, sum [sha256.Size]byte) []byte {
	if c == nil {
		return nil
	}
	return c.read[recordKey{k, sum}]
}

// keep charges raw against the room left, and reports whether the cache
// keeps it. Goroutines may keep at once.
func (c *recordCache) keep(raw []byte) bool {
	if c == nil || c.full.Load() {
		return false
	}
	if c.room.Add(-entrySize(raw)) < 0 {
		c.full.Store(true)
		return false
	}
	return true
}

// add records that the record of kind k with content sum was found valid,
// decoded from raw, taken from read or not.
func (c *recordCache) add(k decision.Kind, sum [sha256.Size]byte, raw []byte, fromCache bool) {
	if c == nil {
		return
	}
	if c.full.Load() {
		c.found, c.keys = nil, nil
		return
	}
	c.fresh = c.fresh || !fromCache
	key := recordKey{k, sum}
	if _, ok := c.found[key]; ok {
		return
	}
	c.found[key] = raw
	c.keys = append(c.keys, key)
}

// changed reports whether the cache is to be written: it kept every
// record found, and what was found is not what was read, a record decoded
// from its file or one read not found. Every record found otherwise was
// taken from read, so the two are the same.
func (c *recordCache) changed() bool {
	return !c.full.Load() && (c.fresh || len(c.found) != len(c.read))
}

// The file of a record cache is the magic, the format, the build that
// wrote it, then each record as its kind, the SHA-256 of its file's
// content, the length of its JSON as a uvarint and the JSON, and last the
// CRC-32C of everything before it, which finds a file damaged: a change in
// a record's JSON would otherwise still decode.
const (
	recordCacheMagic  = "chroniclr record cache\n"
	recordCacheFormat = 1
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// The size of a cache file around its records, and of a record in it.
const cacheFrame = int64(len(recordCacheMagic) + 4 + sha256.Size + 4)

func entrySize(raw []byte) int64 {
	return int64(1 + sha256.Size + len(binary.AppendUvarint(nil, uint64(len(raw)))) + len(raw))
}

// encode returns the file of the records found by the build id.
func (c *recordCache) encode(id [sha256.Size]byte) []byte {
	size := cacheFrame
	for _, k := range c.keys {
		size += entrySize(c.found[k])
	}
	b := make([]byte, 0, size)
	b = append(b, recordCacheMagic...)
	b = binary.LittleEndian.AppendUint32(b, recordCacheFormat)
	b = append(b, id[:]...)
	for _, k := range c.keys {
		raw := c.found[k]
		b = append(b, byte(k.kind))
		b = append(b, k.sum[:]...)
		b = binary.AppendUvarint(b, uint64(len(raw)))
		b = append(b, raw...)
	}
	return binary.LittleEndian.AppendUint32(b, crc32.Checksum(b, castagnoli))
}

// decodeRecordCache returns a cache that has read what data holds when
// the build id wrote it in this format and it is whole, and has read
// nothing otherwise. The JSON it holds is part of data.
func decodeRecordCache(data []byte, id [sha256.Size]byte) *recordCache {
	empty := newRecordCache()
	header := len(recordCacheMagic) + 4 + sha256.Size
	if len(data) < header+4 {
		return empty
	}
	body, tail := data[:len(data)-4], data[len(data)-4:]
	if crc32.Checksum(body, castagnoli) != binary.LittleEndian.Uint32(tail) ||
		string(body[:len(recordCacheMagic)]) != recordCacheMagic ||
		binary.LittleEndian.Uint32(body[len(recordCacheMagic):]) != recordCacheFormat ||
		!bytes.Equal(body[len(recordCacheMagic)+4:header], id[:]) {
		return empty
	}
	c := newRecordCache()
	rest := body[header:]
	for len(rest) > 0 {
		if len(rest) < 1+sha256.Size {
			return empty
		}
		k := recordKey{kind: decision.Kind(rest[0])}
		copy(k.sum[:], rest[1:1+sha256.Size])
		rest = rest[1+sha256.Size:]
		n, w := binary.Uvarint(rest)
		if w <= 0 || n > uint64(len(rest)-w) {
			return empty
		}
		c.read[k] = rest[w : w+int(n)]
		rest = rest[w+int(n):]
	}
	return c
}

// read returns a cache that has read the file f, or nothing when there is
// none that can be used, with room for what f may hold.
func (f cacheFile) read() *recordCache {
	c := newRecordCache()
	if data, err := fsread.FileAtMost(f.path, f.limit); err == nil {
		c = decodeRecordCache(data, f.build)
	}
	c.room.Store(f.limit - cacheFrame)
	return c
}

// write replaces the file f with the records c found, without waiting for
// another process that has it open.
func (f cacheFile) write(c *recordCache) error {
	if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil {
		return err
	}
	return filelock.TryWriteAtomic(f.path, c.encode(f.build))
}
