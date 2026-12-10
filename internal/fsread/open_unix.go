//go:build unix

package fsread

import (
	"os"
	"syscall"
)

// open opens path to read without waiting: a FIFO opens at once, and is
// then refused for its kind or identity. With noFollow, a link at the
// path's last name fails to open.
func open(path string, noFollow bool) (*os.File, error) {
	flag := os.O_RDONLY | syscall.O_NONBLOCK
	if noFollow {
		flag |= syscall.O_NOFOLLOW
	}
	return os.OpenFile(path, flag, 0)
}
