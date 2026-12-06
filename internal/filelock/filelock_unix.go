//go:build unix

package filelock

import (
	"os"

	"golang.org/x/sys/unix"
)

// fcntl record locks exist on every Unix, unlike flock.
func lock(f *os.File) error {
	lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0}
	for {
		err := unix.FcntlFlock(f.Fd(), unix.F_SETLKW, &lk)
		if err != unix.EINTR {
			return err
		}
	}
}

func unlock(f *os.File) {
	lk := unix.Flock_t{Type: unix.F_UNLCK, Whence: 0}
	unix.FcntlFlock(f.Fd(), unix.F_SETLK, &lk)
}
