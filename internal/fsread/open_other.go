//go:build !unix

package fsread

import "os"

// Elsewhere no FIFO stands in a directory, and a file is opened as it is.
func open(path string) (*os.File, error) { return os.Open(path) }
