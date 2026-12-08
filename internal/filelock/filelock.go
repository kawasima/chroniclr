// Package filelock provides an exclusive lock on a file, held by the calling
// process until released. The operating system drops the lock when the
// process exits, so a crashed writer never leaves a stale lock behind.
package filelock

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// ErrUnsupported is returned on platforms without file locking.
var ErrUnsupported = errors.New("file locking is not supported on this platform")

// inProcess serializes holders within this process: fcntl locks belong to
// the process, so they do not exclude two goroutines of the same one.
var inProcess sync.Map // absolute path -> *sync.Mutex

// Lock blocks until it holds an exclusive lock on path, creating the file if
// needed, and returns the function that releases it. The lock excludes
// other processes and other goroutines of this process.
//
// A lock file may be removed by its holder (see session.Prune). A waiter
// that then acquires the lock on the removed file would hold a lock nobody
// else sees, so after locking, Lock checks that the file it locked is still
// the one at path, and starts over if not.
func Lock(path string) (release func(), err error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	mu, _ := inProcess.LoadOrStore(abs, new(sync.Mutex))
	mu.(*sync.Mutex).Lock()
	for {
		f, err := os.OpenFile(abs, os.O_CREATE|os.O_RDWR, 0o644)
		if err == nil {
			if err = lock(f); err != nil {
				f.Close()
			}
		}
		if err != nil {
			mu.(*sync.Mutex).Unlock()
			return nil, err
		}
		held, err1 := f.Stat()
		cur, err2 := os.Stat(abs)
		if err1 == nil && err2 == nil && os.SameFile(held, cur) {
			return func() {
				unlock(f)
				f.Close()
				mu.(*sync.Mutex).Unlock()
			}, nil
		}
		unlock(f)
		f.Close()
	}
}

// TempPrefix begins the name of the temporary file WriteAtomic writes.
const TempPrefix = ".tmp-"

// WriteAtomic replaces the file at path with data, so that a reader sees
// the old content or the new one, never a part of either: data is written
// to a temporary file beside it, which is then renamed over it. On Windows
// the rename waits a moment for a reader that holds the file open.
func WriteAtomic(path string, data []byte) error {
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
