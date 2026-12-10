//go:build unix

package filelock

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// tryLock takes an fcntl record lock on f, which every Unix has, unlike
// flock, and reports false without waiting where another process holds it.
func tryLock(f *os.File) (bool, error) {
	lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0}
	switch err := unix.FcntlFlock(f.Fd(), unix.F_SETLK, &lk); {
	case err == nil:
		return true, nil
	case errors.Is(err, unix.EAGAIN), errors.Is(err, unix.EACCES), errors.Is(err, unix.EINTR):
		return false, nil
	default:
		return false, err
	}
}

func unlock(f *os.File) {
	lk := unix.Flock_t{Type: unix.F_UNLCK, Whence: 0}
	unix.FcntlFlock(f.Fd(), unix.F_SETLK, &lk)
}

// removableWhileOpen is whether a file another process holds open can be
// removed (RemoveHeld).
const removableWhileOpen = true
