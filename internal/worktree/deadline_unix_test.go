//go:build unix

package worktree

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// Design review of PR #27: Git waiting on a FIFO in a nested repository
// fails the observation once its time is over, whose snapshot would
// otherwise keep the repository as one Git could not read.
func TestANestedRepositoryGitWaitsInFailsTheSnapshot(t *testing.T) {
	t.Parallel()
	top := repo(t)
	mod := filepath.Join(top, "mod")
	put(t, filepath.Join(mod, "a"), "1\n")
	run(t, mod, "init", "-q", "--template=")
	if err := unix.Mkfifo(filepath.Join(mod, ".gitignore"), 0o644); err != nil {
		t.Skipf("no FIFO here: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if s, err := Take(ctx, top, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("took %+v: %v", s, err)
	}
}

// Design review of PR #27: Git waiting on a filter while comparing a
// nested repository fails the comparison once its time is over, which
// would otherwise report the repository as one Git failed to compare.
func TestANestedRepositoryGitWaitsToCompareFailsTheComparison(t *testing.T) {
	t.Parallel()
	top := repo(t)
	mod := filepath.Join(top, "mod")
	put(t, filepath.Join(mod, "a"), "1\n")
	put(t, filepath.Join(mod, ".gitattributes"), "a filter=wait\n")
	run(t, mod, "init", "-q", "--template=")
	run(t, mod, "add", ".")
	run(t, mod, "commit", "-qm", "1")
	before, err := Take(t.Context(), top, nil)
	if err != nil {
		t.Fatal(err)
	}
	// HEAD moves, so the file, dirty now and clean before, is compared by
	// Git with the earlier commit, which filters it, as it does not to
	// tell it is dirty, its size having changed.
	put(t, filepath.Join(mod, "b"), "1\n")
	run(t, mod, "add", "b")
	run(t, mod, "commit", "-qm", "2")
	run(t, mod, "config", "filter.wait.clean", "sleep 30")
	put(t, filepath.Join(mod, "a"), "22\n")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if changed, _, err := Since(ctx, top, before); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v: %v", changed, err)
	}
}
