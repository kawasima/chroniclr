package corpus

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/digest"
	"github.com/kawasima/chroniclr/internal/filelock"
	"github.com/kawasima/chroniclr/internal/fsread"
)

// The record cache keeps, for one corpus, every record a load found valid,
// as the JSON it was decoded from, keyed by its kind and the SHA-256 of its
// file's content, under the build that checked it. It keeps no conclusion:
// which files there are, whether each can be read and what the records
// mean together are found anew at every load. It is expendable: a cache
// that is missing, cannot be read, is damaged or was written by another
// build costs a full load, and one that cannot be written costs nothing.

// LoadCached is Load, taking each record whose file holds content this
// build has checked before from the record cache of the corpus at root,
// without parsing or checking it again. A build whose sources cannot be
// identified (buildID) never uses the cache.
func LoadCached(root string) *Corpus {
	id, ok := buildID()
	if !ok {
		return Load(root)
	}
	path, err := recordCachePath(root)
	if err != nil {
		return Load(root)
	}
	return loadCached(root, path, id)
}

// loadCached is LoadCached with the cache at path, written by the build id.
func loadCached(root, path string, id [sha256.Size]byte) *Corpus {
	from := readRecordCache(path, id)
	to := newRecordCache()
	c := load(root, from, to)
	if !to.sameKeys(from) {
		// The corpus loaded is what it is whether the cache is written.
		_ = writeRecordCache(path, id, to)
	}
	return c
}

// RecordCacheDir returns where record caches are kept:
// $CHRONICLR_RECORD_CACHE_DIR, which must be absolute, or
// chroniclr/records under the user's cache directory.
func RecordCacheDir() (string, error) {
	if d := os.Getenv("CHRONICLR_RECORD_CACHE_DIR"); d != "" {
		if !filepath.IsAbs(d) {
			return "", fmt.Errorf("CHRONICLR_RECORD_CACHE_DIR must be an absolute path, not %q", d)
		}
		return d, nil
	}
	d, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "chroniclr", "records"), nil
}

// recordCachePath returns the file of the record cache of the corpus at
// root, one file per corpus.
func recordCachePath(root string) (string, error) {
	dir, err := RecordCacheDir()
	if err != nil {
		return "", err
	}
	sum := digest.Fields(root)
	return filepath.Join(dir, hex.EncodeToString(sum[:])+".cache"), nil
}

// buildID identifies the build running, the code that parses and checks
// records, by a SHA-256 of its build information, when that information
// names its sources: a module of a released version with its checksum, or
// a commit with nothing changed. A build with changes not committed, a
// dependency replaced by a directory, or no version or commit is not
// identified, since two such builds may differ in what they accept.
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

// A recordCache maps records, by kind and content, to the JSON each was
// decoded from once it passed every check. A nil cache holds nothing and
// takes nothing.
type recordCache struct {
	raw map[recordKey][]byte
	// keys are the keys of raw in the order they were added.
	keys []recordKey
}

func newRecordCache() *recordCache {
	return &recordCache{raw: map[recordKey][]byte{}}
}

// lookup returns the JSON of the record of kind k whose file's content has
// the SHA-256 sum, or nil. Goroutines may look up at once.
func (c *recordCache) lookup(k decision.Kind, sum [sha256.Size]byte) []byte {
	if c == nil {
		return nil
	}
	return c.raw[recordKey{k, sum}]
}

func (c *recordCache) add(k decision.Kind, sum [sha256.Size]byte, raw []byte) {
	if c == nil {
		return
	}
	key := recordKey{k, sum}
	if _, ok := c.raw[key]; ok {
		return
	}
	c.raw[key] = raw
	c.keys = append(c.keys, key)
}

// sameKeys reports whether c and o hold the same records: the JSON of a
// key, checked by one build, is the same in both.
func (c *recordCache) sameKeys(o *recordCache) bool {
	if o == nil {
		return len(c.keys) == 0
	}
	if len(c.keys) != len(o.keys) {
		return false
	}
	for _, k := range c.keys {
		if _, ok := o.raw[k]; !ok {
			return false
		}
	}
	return true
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

func (c *recordCache) encode(id [sha256.Size]byte) []byte {
	size := len(recordCacheMagic) + 4 + sha256.Size + 4
	for _, k := range c.keys {
		size += 1 + sha256.Size + binary.MaxVarintLen64 + len(c.raw[k])
	}
	b := make([]byte, 0, size)
	b = append(b, recordCacheMagic...)
	b = binary.LittleEndian.AppendUint32(b, recordCacheFormat)
	b = append(b, id[:]...)
	for _, k := range c.keys {
		raw := c.raw[k]
		b = append(b, byte(k.kind))
		b = append(b, k.sum[:]...)
		b = binary.AppendUvarint(b, uint64(len(raw)))
		b = append(b, raw...)
	}
	return binary.LittleEndian.AppendUint32(b, crc32.Checksum(b, castagnoli))
}

// decodeRecordCache returns the cache data holds when the build id wrote
// it in this format and it is whole, or nil. The JSON it holds is part of
// data.
func decodeRecordCache(data []byte, id [sha256.Size]byte) *recordCache {
	header := len(recordCacheMagic) + 4 + sha256.Size
	if len(data) < header+4 {
		return nil
	}
	body, tail := data[:len(data)-4], data[len(data)-4:]
	if crc32.Checksum(body, castagnoli) != binary.LittleEndian.Uint32(tail) ||
		string(body[:len(recordCacheMagic)]) != recordCacheMagic ||
		binary.LittleEndian.Uint32(body[len(recordCacheMagic):]) != recordCacheFormat ||
		!bytes.Equal(body[len(recordCacheMagic)+4:header], id[:]) {
		return nil
	}
	c := newRecordCache()
	rest := body[header:]
	for len(rest) > 0 {
		if len(rest) < 1+sha256.Size {
			return nil
		}
		k := recordKey{kind: decision.Kind(rest[0])}
		copy(k.sum[:], rest[1:1+sha256.Size])
		rest = rest[1+sha256.Size:]
		n, w := binary.Uvarint(rest)
		if w <= 0 || n > uint64(len(rest)-w) {
			return nil
		}
		c.add(k.kind, k.sum, rest[w:w+int(n)])
		rest = rest[w+int(n):]
	}
	return c
}

// readRecordCache returns the cache at path written by the build id, or
// nil when there is none that can be used.
func readRecordCache(path string, id [sha256.Size]byte) *recordCache {
	data, err := fsread.File(path)
	if err != nil {
		return nil
	}
	return decodeRecordCache(data, id)
}

func writeRecordCache(path string, id [sha256.Size]byte, c *recordCache) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return filelock.WriteAtomic(path, c.encode(id))
}
