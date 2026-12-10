//go:build !unix && !windows

package filelock

import "os"

func tryLock(*os.File) (bool, error) { return false, ErrUnsupported }

func unlock(*os.File) {}

// removableWhileOpen is whether a file another process holds open can be
// removed (RemoveHeld).
const removableWhileOpen = true
