package corpus

import (
	"os"
	"path/filepath"
	"testing"
)

// BenchmarkLoad profiles Load on a corpus made by `go run ./tests/bench -generate N`;
// set BENCH_ROOT to its path.
func BenchmarkLoad(b *testing.B) {
	root := os.Getenv("BENCH_ROOT")
	if root == "" {
		b.Skip()
	}
	for b.Loop() {
		Load(root)
	}
}

// BenchmarkLoadCached is BenchmarkLoad with a record cache that holds every
// record, as it does at a hook after another.
func BenchmarkLoadCached(b *testing.B) {
	root := os.Getenv("BENCH_ROOT")
	if root == "" {
		b.Skip()
	}
	f := cacheFile{filepath.Join(b.TempDir(), "records.cache"), thisBuild, recordCacheLimit}
	loadCached(root, f)
	for b.Loop() {
		loadCached(root, f)
	}
}
