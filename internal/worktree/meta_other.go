//go:build !darwin && !linux && !windows

package worktree

import (
	"os"
	"time"
)

// describe reads no change time here: without one, equal metadata does not
// prove equal content, so the content is hashed.
func describe(_ string, fi os.FileInfo) (os.FileInfo, string, time.Time, error) {
	return fi, "", time.Time{}, nil
}
