package filelock

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fcntl locks are held per process, so mutual exclusion is checked across
// processes. The order of events is set by marker files, not by sleeping:
// a holder keeps the lock until the test releases it, and the others are
// started while it holds it. Each child appends its start and end marks
// while holding the lock, and no two intervals may interleave.
func TestLockExcludesOtherProcesses(t *testing.T) {
	if child(t) {
		return
	}
	l := newLocks(t)
	l.holder(false)
	l.waiter("b")
	l.waiter("c")
	l.release()
	l.check(3)
}

// Review P2-5 (second round): a holder may remove the lock file. A process
// already waiting on the removed file must not take a lock nobody else
// sees, which one that starts after the removal, on a new file, would not
// exclude.
func TestLockExcludesAfterTheHolderRemovesTheFile(t *testing.T) {
	if child(t) {
		return
	}
	l := newLocks(t)
	l.holder(true)
	l.waiter("b") // waits on the file that is about to go
	l.release()
	removed := filepath.Join(l.dir, "removed")
	l.await(func() bool { _, err := os.Stat(removed); return err == nil })
	if msg, _ := os.ReadFile(removed); len(msg) > 0 {
		// Windows does not remove a file others have open, so the case
		// does not arise there; the lock must still exclude.
		t.Logf("the holder could not remove the file: %s", msg)
	}
	l.waiter("c") // finds a new file
	l.check(3)
}

// locks runs child processes of one test against one lock file.
type locks struct {
	t              *testing.T
	dir, path, log string
	wg             sync.WaitGroup
}

func newLocks(t *testing.T) *locks {
	dir := t.TempDir()
	l := &locks{t: t, dir: dir, path: filepath.Join(dir, "lock"), log: filepath.Join(dir, "log")}
	os.WriteFile(l.log, nil, 0o644)
	return l
}

// holder starts a child that takes the lock and holds it until release,
// then removes the file if remove, and returns once it holds it.
func (l *locks) holder(remove bool) {
	env := []string{"FILELOCK_ROLE=hold"}
	if remove {
		env = append(env, "FILELOCK_REMOVE=1")
	}
	l.start("a", env)
	l.await(func() bool { b, _ := os.ReadFile(l.log); return len(b) > 0 })
}

// waiter starts a child that takes the lock, and returns once it is about
// to wait for it.
func (l *locks) waiter(name string) {
	l.start(name, []string{"FILELOCK_ROLE=wait"})
	l.await(func() bool { _, err := os.Stat(filepath.Join(l.dir, name+".ready")); return err == nil })
	// The child is now at most a system call away from waiting.
	time.Sleep(2 * time.Millisecond)
}

func (l *locks) release() { os.WriteFile(filepath.Join(l.dir, "release"), nil, 0o644) }

func (l *locks) start(name string, env []string) {
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		cmd := exec.Command(os.Args[0], "-test.run=^"+l.t.Name()+"$")
		cmd.Env = append(append(os.Environ(), "FILELOCK_CHILD="+name, "FILELOCK_DIR="+l.dir), env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			l.t.Errorf("child %s: %v\n%s", name, err, out)
		}
	}()
}

func (l *locks) await(cond func() bool) {
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			l.t.Fatal("timed out")
		}
		time.Sleep(time.Millisecond)
	}
}

func (l *locks) check(n int) {
	l.wg.Wait()
	got, _ := os.ReadFile(l.log)
	if string(got) != strings.Repeat("<>", n) {
		l.t.Fatalf("critical sections overlapped or went missing: %s", got)
	}
}

// child runs the part of a child process, if this is one.
func child(t *testing.T) bool {
	name := os.Getenv("FILELOCK_CHILD")
	if name == "" {
		return false
	}
	dir := os.Getenv("FILELOCK_DIR")
	path := filepath.Join(dir, "lock")
	if os.Getenv("FILELOCK_ROLE") == "wait" {
		os.WriteFile(filepath.Join(dir, name+".ready"), nil, 0o644)
	}
	unlock, err := Lock(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	log, _ := os.OpenFile(filepath.Join(dir, "log"), os.O_APPEND|os.O_WRONLY, 0)
	log.WriteString("<")
	if os.Getenv("FILELOCK_ROLE") == "hold" {
		for {
			if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
				break
			}
			time.Sleep(time.Millisecond)
		}
	} else {
		// Long enough for a process started meanwhile to reach the lock.
		time.Sleep(30 * time.Millisecond)
	}
	log.WriteString(">")
	log.Close()
	if os.Getenv("FILELOCK_REMOVE") != "" {
		// Remove the lock file while holding it, as session.Prune does, and
		// say how that went.
		msg := ""
		if err := os.Remove(path); err != nil {
			msg = err.Error()
		}
		os.WriteFile(filepath.Join(dir, "removed"), []byte(msg), 0o644)
	}
	unlock()
	return true
}

func TestLockExcludesGoroutinesOfOneProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	var mu sync.Mutex
	inside, most := 0, 0
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := Lock(t.Context(), path)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			inside++
			most = max(most, inside)
			mu.Unlock()
			time.Sleep(time.Millisecond)
			mu.Lock()
			inside--
			mu.Unlock()
			release()
		}()
	}
	wg.Wait()
	if most != 1 {
		t.Fatalf("%d holders at once", most)
	}
}

// Design review of PR #27: a waiter gives up once its context is done,
// whether another process or another goroutine holds the lock, and the
// holder keeps it.
func TestLockGivesUpWhenItsContextIsDone(t *testing.T) {
	if child(t) {
		return
	}
	l := newLocks(t)
	l.holder(false)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if release, err := Lock(ctx, l.path); !errors.Is(err, context.DeadlineExceeded) {
		if err == nil {
			release()
		}
		t.Fatalf("took a lock another process holds: %v", err)
	}
	l.release()
	l.check(1)

	release, err := Lock(t.Context(), l.path)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel = context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if again, err := Lock(ctx, l.path); !errors.Is(err, context.DeadlineExceeded) {
		if err == nil {
			again()
		}
		t.Fatalf("took a lock this process holds: %v", err)
	}
}

// A waiter whose context is done says whether it tried the lock, held by
// another, or was too late to try, and that its context is done either
// way; which one does not depend on how soon it came to the lock.
func TestWaitSaysWhetherItTried(t *testing.T) {
	t.Parallel()
	for _, before := range []int{0, 1, 3} {
		ctx, cancel := context.WithCancel(t.Context())
		if before == 0 {
			cancel()
		}
		tries := 0
		err := wait(ctx, func() (bool, error) {
			if tries++; tries == before {
				cancel()
			}
			return false, nil
		})
		cancel()
		if tries != before || !errors.Is(err, context.Canceled) || errors.Is(err, ErrHeld) != (before > 0) || errors.Is(err, errLate) != (before == 0) {
			t.Errorf("done after %d tries: %v after %d tries", before, err, tries)
		}
	}
}

// A lock is not taken once the time to take it is over, though nobody
// holds it, and no lock file is made for it.
func TestALockIsNeverTakenOnceItsContextIsDone(t *testing.T) {
	t.Parallel()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	for name, ctx := range map[string]context.Context{"canceled": canceled, "expired": expired} {
		path := filepath.Join(t.TempDir(), "lock")
		release, err := Lock(ctx, path)
		if err == nil {
			release()
		}
		if !errors.Is(err, ctx.Err()) || errors.Is(err, ErrHeld) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: a lock file was made: %v", name, err)
		}
	}
}

// TryLock tries once: a file removed by its holder after TryLock locked
// it fails with ErrHeld, where Lock would start over. Where a file held
// open cannot be removed, the file cannot change under the lock either.
func TestTryLockTriesOnceWhenItsFileIsReplaced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "l")
	tries := 0
	var removed error
	lockedFile = func(p string) { tries++; removed = os.Remove(p) }
	defer func() { lockedFile = func(string) {} }()
	release, err := TryLock(path)
	if !removableWhileOpen {
		if removed == nil {
			t.Fatal("a file held open was removed")
		}
		release()
		return
	}
	if !errors.Is(err, ErrHeld) || tries != 1 {
		t.Fatalf("err %v after %d tries, want ErrHeld after 1", err, tries)
	}
}
