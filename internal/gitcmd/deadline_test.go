package gitcmd

import (
	"context"
	"os"
	"runtime"
	"testing"
	"time"
)

// Design review of PR #27: every command run within one context shares its
// deadline: one that waits is killed at it, and one started after it does
// not run.
func TestCommandsShareTheirContextsDeadline(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	began := time.Now()
	waits := Command(ctx, t.TempDir(), "hash-object", "--stdin")
	// A pipe nothing is written to, given to Git as it is.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	waits.Stdin = r
	if err := waits.Run(); err == nil {
		t.Fatal("a command waiting for its input ended by itself")
	}
	if err := Command(ctx, "", "version").Run(); err == nil {
		t.Fatal("a command ran after the deadline")
	}
	if d := time.Since(began); d > waitDelay {
		t.Fatalf("took %s", d)
	}
}

// Design review of PR #27: a process Git starts, holding Git's output, is
// killed with it, and one that left Git's process group keeps the caller
// waiting no longer than waitDelay.
func TestACommandsChildrenDoNotKeepItsCallerWaiting(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Git's shell runs no test binary here")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		leave bool
		least time.Duration
		most  time.Duration
	}{
		{"in its group", false, 0, waitDelay / 2},
		{"left its group", true, waitDelay, waitDelay + time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			began := time.Now()
			cmd := Command(ctx, t.TempDir(), "-c", "alias.wait=!exec \"$CHILD\" -test.run=^TestChild$", "wait")
			cmd.Env = append(cmd.Env, "CHILD="+self, "GITCMD_CHILD=1")
			if c.leave {
				cmd.Env = append(cmd.Env, "GITCMD_LEAVE=1")
			}
			if _, err := cmd.Output(); err == nil {
				t.Fatal("the command ended by itself")
			}
			if d := time.Since(began); d < c.least || d > c.most {
				t.Fatalf("took %s", d)
			}
		})
	}
}

// TestChild is the process Git starts above: it holds Git's output for
// half a minute, in a process group of its own if asked.
func TestChild(t *testing.T) {
	if os.Getenv("GITCMD_CHILD") == "" {
		return
	}
	if os.Getenv("GITCMD_LEAVE") != "" {
		leave()
	}
	time.Sleep(30 * time.Second)
}
