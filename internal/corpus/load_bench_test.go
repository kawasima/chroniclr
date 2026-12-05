package corpus

import (
	"os"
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
		if _, err := Load(root); err != nil {
			b.Fatal(err)
		}
	}
}
