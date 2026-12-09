//go:build !unix && !windows

package fsread

import "os"

// Elsewhere no FIFO stands in a directory, and a file is opened as it is:
// a link at the path is followed, and refused only when it does not lead
// to the file examined.
func open(path string, _ bool) (*os.File, error) { return os.Open(path) }
