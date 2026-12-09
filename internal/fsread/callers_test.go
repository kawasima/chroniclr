package fsread

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The packages that read the working tree and the corpus in it read paths
// only through this package: a file of theirs that opens a path itself
// could wait on a FIFO again.
func TestTheWorkingTreeIsReadOnlyHere(t *testing.T) {
	t.Parallel()
	direct := regexp.MustCompile(`\bos\.(Open|ReadFile|ReadDir)\(|\.Readdirnames\(`)
	for _, dir := range []string{"../worktree", "../corpus"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no files in %s: %v", dir, err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for i, line := range strings.Split(string(data), "\n") {
				if code, _, _ := strings.Cut(line, "//"); direct.MatchString(code) {
					t.Errorf("%s:%d reads a path itself: %s", file, i+1, strings.TrimSpace(line))
				}
			}
		}
	}
}
