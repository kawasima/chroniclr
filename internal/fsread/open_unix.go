//go:build unix

package fsread

import (
	"os"
	"syscall"
)

// open opens path to read without waiting: a FIFO opens at once, and is
// then refused for its kind or identity.
func open(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
