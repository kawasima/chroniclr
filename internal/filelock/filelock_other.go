//go:build !unix && !windows

package filelock

import "os"

func lock(*os.File) error { return ErrUnsupported }

func unlock(*os.File) {}
