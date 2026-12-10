package corpus

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"testing"
)

// cachedRoot returns a corpus of two decisions and a file that cannot be
// read as a record, and where its record cache goes.
func cachedRoot(t *testing.T) (root, cache string) {
	t.Helper()
	root = newRoot(t)
	mustCreate(t, root, sampleDecision("D-7K3F9Q2M8X4C", "a/**"))
	mustCreate(t, root, sampleDecision("D-0000000000A1", "b/**"))
	broken := filepath.Join(root, DirName, KindDir('D'), "D-0000000000B2.yaml")
	if err := os.WriteFile(broken, []byte("id: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(t.TempDir(), "records", "c.cache")
}

var thisBuild = sha256.Sum256([]byte("this build"))

func TestALoadFromTheCacheIsTheLoad(t *testing.T) {
	t.Parallel()
	root, cache := cachedRoot(t)
	want := Load(root)
	for _, when := range []string{"without a cache", "from the cache"} {
		if got := loadCached(root, cache, thisBuild); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the corpus differs from Load's", when)
		}
	}
	c := readRecordCache(cache, thisBuild)
	if c == nil || len(c.keys) != 2 {
		t.Fatalf("the cache holds %v, want the two valid records", c)
	}
}

// edit replaces the statement of decision D-7K3F9Q2M8X4C in the cache at
// path with s, keeping the cache whole, and returns what the file holds.
func edit(t *testing.T, path, s string) []byte {
	t.Helper()
	c := readRecordCache(path, thisBuild)
	if c == nil {
		t.Fatal("no cache of this build")
	}
	for _, k := range c.keys {
		raw := c.raw[k]
		if bytes.Contains(raw, []byte(`"D-7K3F9Q2M8X4C"`)) {
			c.raw[k] = bytes.Replace(raw, []byte("statement of D-7K3F9Q2M8X4C"), []byte(s), 1)
		}
	}
	if err := writeRecordCache(path, thisBuild, c); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func statement(c *Corpus) string { return c.Decisions["D-7K3F9Q2M8X4C"].Statement }

func TestTheCacheServesOnlyTheContentAndBuildItWasCheckedFor(t *testing.T) {
	t.Parallel()
	root, cache := cachedRoot(t)
	loadCached(root, cache, thisBuild)

	// The cache is what is read: a record taken from it is not parsed
	// again, and a cache holding the records found is not written again.
	data := edit(t, cache, "from the cache")
	if got := statement(loadCached(root, cache, thisBuild)); got != "from the cache" {
		t.Errorf("statement %q, want the cache's", got)
	}
	if after, _ := os.ReadFile(cache); !bytes.Equal(after, data) {
		t.Error("a cache holding every record found was written again")
	}

	if got := statement(loadCached(root, cache, sha256.Sum256([]byte("another build")))); got != "statement of D-7K3F9Q2M8X4C" {
		t.Errorf("another build took statement %q from the cache", got)
	}

	loadCached(root, cache, thisBuild)
	edit(t, cache, "from the cache")
	data, _ = os.ReadFile(cache)
	i := bytes.Index(data, []byte("from the cache"))
	data[i] = 'F'
	if err := os.WriteFile(cache, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := statement(loadCached(root, cache, thisBuild)); got != "statement of D-7K3F9Q2M8X4C" {
		t.Errorf("a damaged cache gave statement %q", got)
	}

	edit(t, cache, "from the cache")
	d := sampleDecision("D-7K3F9Q2M8X4C", "a/**")
	d.Statement = "edited"
	mustCreate(t, root, d)
	if got := statement(loadCached(root, cache, thisBuild)); got != "edited" {
		t.Errorf("an edited record gave statement %q", got)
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
