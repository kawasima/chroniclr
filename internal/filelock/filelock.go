// Package filelock provides an exclusive lock on a file, held by the calling
// process until released. The operating system drops the lock when the
// process exits, so a crashed writer never leaves a stale lock behind.
package filelock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// ErrUnsupported is returned on platforms without file locking.
var ErrUnsupported = errors.New("file locking is not supported on this platform")

// inProcess serializes holders within this process: fcntl locks belong to
// the process, so they do not exclude two goroutines of the same one.
var inProcess sync.Map // absolute path -> *sync.Mutex

// Lock waits until it holds an exclusive lock on path, creating the file
// if needed, and returns the function that releases it, or fails once ctx
// is done, which it checks before each try: a lock is never taken after
// the time to take it. The lock excludes other processes and other
// goroutines of this process. A process that holds the lock and stops
// answering keeps it; a waiter is bounded by ctx alone.
//
// A lock file may be removed by its holder (see session.Prune). A waiter
// that then acquires the lock on the removed file would hold a lock nobody
// else sees, so after locking, Lock checks that the file it locked is still
// the one at path, and starts over if not.
func Lock(ctx context.Context, path string) (release func(), err error) {
	return acquire(path, true, func(try func() (bool, error)) error { return wait(ctx, try) })
}

// TryLock takes the lock on path as Lock does, but tries once and does not
// wait: a lock another holder has fails with ErrHeld at once, and so does
// one whose file its holder removed or replaced meanwhile, which Lock
// would start over for.
func TryLock(path string) (release func(), err error) {
	return acquire(path, false, func(try func() (bool, error)) error {
		held, err := try()
		if err == nil && !held {
			err = ErrHeld
		}
		return err
	})
}

// acquire takes the lock on path, trying each lock it needs by take, and
// starts over when the file it locked is no longer the one at path if
// again, and fails with ErrHeld if not.
func acquire(path string, again bool, take func(try func() (bool, error)) error) (release func(), err error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	v, _ := inProcess.LoadOrStore(abs, new(sync.Mutex))
	mu := v.(*sync.Mutex)
	if err := take(func() (bool, error) { return mu.TryLock(), nil }); err != nil {
		return nil, err
	}
	for {
		f, err := os.OpenFile(abs, os.O_CREATE|os.O_RDWR, 0o644)
		if err == nil {
			if err = take(func() (bool, error) { return tryLock(f) }); err != nil {
				f.Close()
			}
		}
		if err != nil {
			mu.Unlock()
			return nil, err
		}
		lockedFile(abs)
		held, err1 := f.Stat()
		cur, err2 := os.Stat(abs)
		if err1 == nil && err2 == nil && os.SameFile(held, cur) {
			return func() {
				unlock(f)
				f.Close()
				mu.Unlock()
			}, nil
		}
		unlock(f)
		f.Close()
		if !again {
			mu.Unlock()
			return nil, ErrHeld
		}
	}
}

// RemoveHeld removes the lock file at path, whose lock release releases,
// and releases it. Where a file another process holds open can be
// removed, as on Unix, it is removed while held: removed after, it could
// be one another holder has just locked, whose lock nobody would then see
// (Lock). Where it cannot, as on Windows, it is removed after, which
// fails while any holder has it open, so a lock another holds is never
// taken from it either.
func RemoveHeld(path string, release func()) {
	if removableWhileOpen {
		os.Remove(path)
		release()
		return
	}
	release()
	os.Remove(path)
}

// lockedFile is called once acquire has locked the file at path, before
// it checks that the file is still the one there; tests use it to replace
// the file at that moment.
var lockedFile = func(path string) {}

// maxPause is the longest a waiter sleeps between two tries.
const maxPause = 50 * time.Millisecond

// ErrHeld says that a lock was held by another holder until the context
// to take it was done. The caller names the lock, as it shows names.
var ErrHeld = errors.New("held by another process")

// errLate says that the context to take a lock was done before it was
// tried: whether another holder had it is not known.
var errLate = errors.New("not tried: the time to take it was over")

// wait tries until try holds the lock or fails, sleeping a little longer
// between tries, up to maxPause. It never tries once ctx is done, so a
// lock free after the time to take it is not taken either.
func wait(ctx context.Context, try func() (bool, error)) error {
	pause := time.Millisecond
	for tried := false; ; tried = true {
		if err := ctx.Err(); err != nil {
			if tried {
				return fmt.Errorf("%w: %w", ErrHeld, err)
			}
			return fmt.Errorf("%w: %w", errLate, err)
		}
		held, err := try()
		if err != nil || held {
			return err
		}
		t := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			t.Stop()
		case <-t.C:
		}
		pause = min(2*pause, maxPause)
	}
}

// TempPrefix begins the name of the temporary file WriteAtomic writes.
const TempPrefix = ".tmp-"

// WriteAtomic replaces the file at path with data, so that a reader sees
// the old content or the new one, never a part of either: data is written
// to a temporary file beside it, which is then renamed over it. On Windows
// the rename waits a moment for a reader that holds the file open.
func WriteAtomic(path string, data []byte) error { return write(path, data, rename) }

// TryWriteAtomic is WriteAtomic for a file that may as well not be
// written: where a reader holds it open on Windows, it fails at once
// rather than waiting.
func TryWriteAtomic(path string, data []byte) error { return write(path, data, os.Rename) }

func write(path string, data []byte, rename func(from, to string) error) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), TempPrefix+"*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return rename(tmp.Name(), path)
}
