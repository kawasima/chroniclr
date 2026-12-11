package corpus

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"testing"

	"github.com/kawasima/chroniclr/internal/decision"
	"github.com/kawasima/chroniclr/internal/fsread"
)

var thisBuild = sha256.Sum256([]byte("this build"))

const broken = "id: [\n"

// cachedRoot returns a corpus of two decisions and a file that cannot be
// read as a record, and its record cache.
func cachedRoot(t *testing.T) (string, cacheFile) {
	t.Helper()
	root := newRoot(t)
	mustCreate(t, root, sampleDecision("D-7K3F9Q2M8X4C", "a/**"))
	mustCreate(t, root, sampleDecision("D-0000000000A1", "b/**"))
	put(t, root, "D-0000000000B2", broken)
	return root, cacheFile{filepath.Join(root, DirName, ".local", "records.cache"), thisBuild, recordCacheLimit}
}

func recordPath(root, id string) string {
	k, _ := decision.ParseID(id)
	return filepath.Join(root, DirName, KindDir(k), id+".yaml")
}

// put writes data as the file of record id.
func put(t *testing.T, root, id, data string) {
	t.Helper()
	if err := os.WriteFile(recordPath(root, id), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Each step changes the corpus a cache was written for, as records are
// added, removed or broken, and the corpus loaded from that cache is the
// one Load reads: what records mean together is found anew, though the
// file of a record whose meaning changed did not.
func TestALoadFromTheCacheIsTheLoadAsTheCorpusChanges(t *testing.T) {
	t.Parallel()
	root, f := cachedRoot(t)
	superseding := sampleDecision("D-0000000000C3", "a/**")
	superseding.Supersedes = []string{"D-7K3F9Q2M8X4C"}
	for _, step := range []struct {
		name   string
		change func()
	}{
		{"nothing", func() {}},
		{"a decision superseded", func() { mustCreate(t, root, superseding) }},
		{"a decision withdrawn", func() {
			mustCreate(t, root, &decision.Withdrawal{ID: "W-0000000000W1", Decision: "D-0000000000A1", Reason: "r", Recorded: rec})
		}},
		{"a decision's force raised", func() { mustCreate(t, root, raise("A-0000000000R1", "D-0000000000C3", decision.ForcePreferred)) }},
		{"a record removed", func() { os.Remove(recordPath(root, "W-0000000000W1")) }},
		{"a record under another's name", func() {
			data, _ := os.ReadFile(recordPath(root, "D-0000000000A1"))
			put(t, root, "D-0000000000E5", string(data))
		}},
		{"a record broken", func() { put(t, root, "D-0000000000A1", "id: D-0000000000A1\n") }},
	} {
		step.change()
		want := Load(root)
		for _, when := range []string{"after the change", "from the cache written then"} {
			if got := loadCached(root, f); !reflect.DeepEqual(got, want) {
				t.Errorf("%s, %s: the corpus differs from Load's", step.name, when)
			}
		}
	}
	if c := f.read(); len(c.read) != 3 {
		t.Errorf("the cache holds %d records, want the three valid ones", len(c.read))
	}
}

// A file that cannot be read has no content, which its violation names as
// nothing, as it did before there was a cache; a file that can be read is
// named by its content.
func TestAnUnreadableFileIsNamedByNoContent(t *testing.T) {
	t.Parallel()
	root, f := cachedRoot(t)
	if err := os.Symlink("nowhere", recordPath(root, "D-0000000000F6")); err != nil {
		t.Skip("no symbolic links here:", err)
	}
	sum := sha256.Sum256([]byte(broken))
	want := map[string]string{
		"D-0000000000F6": key("unreadable", ".chroniclr/decisions/D-0000000000F6.yaml", ""),
		"D-0000000000B2": key("unreadable", ".chroniclr/decisions/D-0000000000B2.yaml", hex.EncodeToString(sum[:8])),
	}
	for _, c := range []*Corpus{Load(root), loadCached(root, f)} {
		found := 0
		for _, d := range c.Diagnostics {
			if w, ok := want[d.Subjects[0]]; ok {
				found++
				if d.Violations[0] != w {
					t.Errorf("%s: violation %q, want %q", d.Subjects[0], d.Violations[0], w)
				}
			}
		}
		if found != len(want) {
			t.Errorf("%d of the files that cannot be read are told, want %d", found, len(want))
		}
	}
}

const original = "statement of D-7K3F9Q2M8X4C"

// found returns a cache that found what the cache f holds, with the
// statement of decision D-7K3F9Q2M8X4C replaced by s.
func found(f cacheFile, s string) *recordCache {
	c := newRecordCache()
	for k, raw := range f.read().read {
		c.add(k.kind, k.sum, bytes.Replace(raw, []byte(original), []byte(s), 1), false)
	}
	return c
}

// edit writes found(f, s) as the cache f, and returns what the file holds.
func edit(t *testing.T, f cacheFile, s string) []byte {
	t.Helper()
	c := found(f, s)
	if len(c.keys) == 0 {
		t.Fatal("no cache of this build")
	}
	if err := f.write(c); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(f.path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func statement(c *Corpus) string { return c.Decisions["D-7K3F9Q2M8X4C"].Statement }

func TestTheCacheServesOnlyTheContentAndBuildItWasCheckedFor(t *testing.T) {
	t.Parallel()
	root, f := cachedRoot(t)
	loadCached(root, f)

	// The cache is what is read: a record taken from it is not parsed
	// again, and a cache holding the records found is not written again.
	data := edit(t, f, "from the cache")
	if got := statement(loadCached(root, f)); got != "from the cache" {
		t.Errorf("statement %q, want the cache's", got)
	}
	if after, _ := os.ReadFile(f.path); !bytes.Equal(after, data) {
		t.Error("a cache holding every record found was written again")
	}

	other := f
	other.build = sha256.Sum256([]byte("another build"))
	if got := statement(loadCached(root, other)); got != original {
		t.Errorf("another build took statement %q from the cache", got)
	}

	loadCached(root, f)
	data = edit(t, f, "from the cache")
	data[bytes.Index(data, []byte("from the cache"))] = 'F'
	if err := os.WriteFile(f.path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := statement(loadCached(root, f)); got != original {
		t.Errorf("a damaged cache gave statement %q", got)
	}

	edit(t, f, "from the cache")
	d := sampleDecision("D-7K3F9Q2M8X4C", "a/**")
	d.Statement = "edited"
	mustCreate(t, root, d)
	if got := statement(loadCached(root, f)); got != "edited" {
		t.Errorf("an edited record gave statement %q", got)
	}
}

// A record the cache holds but cannot give is decoded from its file, and
// the cache is written again, so that the next load takes it from there.
func TestARecordTheCacheCannotGiveIsWrittenAgain(t *testing.T) {
	t.Parallel()
	root, f := cachedRoot(t)
	loadCached(root, f)
	edit(t, f, `"}`)
	if got := statement(loadCached(root, f)); got != original {
		t.Errorf("statement %q, want the file's", got)
	}
	data, _ := os.ReadFile(f.path)
	if !bytes.Contains(data, []byte(original)) {
		t.Error("the cache was not written again")
	}
}

// A cache larger than its limit is neither read nor written: the load is
// the full one.
func TestACacheIsNoLargerThanItsLimit(t *testing.T) {
	t.Parallel()
	root, f := cachedRoot(t)
	loadCached(root, f)
	data := edit(t, f, "from the cache")
	small := f
	small.limit = int64(len(data)) - 1
	if got := statement(loadCached(root, small)); got != original {
		t.Errorf("a cache over the limit gave statement %q", got)
	}
	if err := small.write(found(f, original)); !errors.Is(err, fsread.ErrTooLarge) {
		t.Errorf("writing a cache over the limit: %v", err)
	}
}

// A cache that cannot be written changes nothing the load finds.
func TestACacheThatCannotBeWrittenCostsNothing(t *testing.T) {
	t.Parallel()
	root, f := cachedRoot(t)
	if err := os.WriteFile(filepath.Dir(f.path), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := loadCached(root, f), Load(root); !reflect.DeepEqual(got, want) {
		t.Error("the corpus differs from Load's")
	}
}

func TestOnlyABuildOfNamedSourcesIsIdentified(t *testing.T) {
	t.Parallel()
	dep := &debug.Module{Path: "example.com/dep", Version: "v1.0.0", Sum: "h1:dep"}
	vcs := func(modified string) []debug.BuildSetting {
		return []debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: "988830f"}, {Key: "vcs.modified", Value: modified}}
	}
	for _, c := range []struct {
		name string
		bi   debug.BuildInfo
		want bool
	}{
		{"a module of a released version", debug.BuildInfo{Main: debug.Module{Version: "v0.3.0", Sum: "h1:main"}, Deps: []*debug.Module{dep}}, true},
		{"a module without its checksum", debug.BuildInfo{Main: debug.Module{Version: "v0.3.0"}}, false},
		{"a checkout with nothing changed", debug.BuildInfo{Main: debug.Module{Version: "v0.0.0-20261210034256-988830fb21f7"}, Settings: vcs("false")}, true},
		{"a checkout with changes", debug.BuildInfo{Main: debug.Module{Version: "v0.0.0-20261210034256-988830fb21f7+dirty"}, Settings: vcs("true")}, false},
		{"a checkout that does not say whether it changed", debug.BuildInfo{Main: debug.Module{Version: "v0.0.0-20261210034256-988830fb21f7"}, Settings: vcs("")}, false},
		{"no version", debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, false},
		{"a dependency replaced by a directory", debug.BuildInfo{Main: debug.Module{Version: "v0.3.0", Sum: "h1:main"},
			Deps: []*debug.Module{{Path: "example.com/dep", Version: "v1.0.0", Sum: "h1:dep", Replace: &debug.Module{Path: "../dep"}}}}, false},
	} {
		if _, got := identify(&c.bi); got != c.want {
			t.Errorf("%s: identified %v, want %v", c.name, got, c.want)
		}
	}
	a, _ := identify(&debug.BuildInfo{Main: debug.Module{Version: "v0.3.0", Sum: "h1:main"}})
	b, _ := identify(&debug.BuildInfo{Main: debug.Module{Version: "v0.3.1", Sum: "h1:main"}})
	if a == b {
		t.Error("two versions are identified alike")
	}
}
