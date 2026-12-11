package corpus

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/filelock"
	"github.com/kawasima/chroniclr/internal/fsread"
)

// The record cache keeps, in .chroniclr/.local/ of each working tree,
// every record a load found valid, as the JSON it was decoded from, keyed
// by its kind and the SHA-256 of its file's content, under the build that
// checked it. It keeps no conclusion: which files there are, whether each
// can be read and what the records mean together are found anew at every
// load. It is expendable, and every use of it is bounded and gives up
// rather than wait or fail: a cache that is missing, cannot be read, is
// larger than recordCacheLimit, is found damaged or was written by another
// build costs a full load, one that cannot be written at once costs
// nothing, and a load that does not use it keeps nothing for it. It is
// only as trustworthy as the file, which no check reads: a cache rewritten
// with a valid checksum is believed. So only readers whose answer guides
// use it; a check others rely on reads the files alone (Load).

// recordCacheLimit is the most a record cache may hold, about twice the
// cache of a corpus of 10,000 decisions; a larger corpus loads in full.
const recordCacheLimit = 64 << 20

// LoadCached is Load, taking each record whose file holds content this
// build has checked before from the record cache, without parsing or
// checking it again. A build whose sources cannot be identified (buildID)
// never uses the cache. It is for readers whose answer guides, such as the
// hooks, explain and resolve.
func LoadCached(root string) *Corpus {
	id, ok := buildID()
	if !ok {
		return Load(root)
	}
	return loadCached(root, cacheFile{filepath.Join(root, DirName, ".local", "records.cache"), id, recordCacheLimit})
}

// A cacheFile is where a record cache is kept, the build whose records it
// keeps and the most it may hold.
type cacheFile struct {
	path  string
	build [sha256.Size]byte
	limit int64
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
type recordCache struct {
	read  map[recordKey][]byte
	found map[recordKey][]byte
	keys  []recordKey
	// fresh is whether a record found was decoded from its file rather
	// than taken from read, as one read cannot be when it is damaged.
	fresh bool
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

// add records that the record of kind k with content sum was found valid,
// decoded from raw, taken from read or not.
func (c *recordCache) add(k decision.Kind, sum [sha256.Size]byte, raw []byte, fromCache bool) {
	if c == nil {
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

// changed reports whether what was found is not what was read: a record
// was decoded from its file, or one read was not found. Every record found
// otherwise was taken from read, so the two are the same.
func (c *recordCache) changed() bool {
	return c.fresh || len(c.found) != len(c.read)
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

// encode returns the file of the records found by the build id, or nil
// when it would hold more than limit bytes, which is known before any of
// it is made.
func (c *recordCache) encode(id [sha256.Size]byte, limit int64) []byte {
	size := int64(len(recordCacheMagic) + 4 + sha256.Size + 4)
	for _, k := range c.keys {
		raw := c.found[k]
		size += int64(1 + sha256.Size + len(binary.AppendUvarint(nil, uint64(len(raw)))) + len(raw))
	}
	if size > limit {
		return nil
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
// none that can be used.
func (f cacheFile) read() *recordCache {
	data, err := fsread.FileAtMost(f.path, f.limit)
	if err != nil {
		return newRecordCache()
	}
	return decodeRecordCache(data, f.build)
}

// write replaces the file f with the records c found, unless they would
// hold more than its limit, without waiting for a reader of it.
func (f cacheFile) write(c *recordCache) error {
	data := c.encode(f.build, f.limit)
	if data == nil {
		return fsread.ErrTooLarge
	}
	if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil {
		return err
	}
	return filelock.TryWriteAtomic(f.path, data)
}
