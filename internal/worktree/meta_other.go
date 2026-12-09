//go:build !darwin && !linux && !windows

package worktree

import (
	"os"
	"time"
)

// metadata is "" where no change time is read: without one, equal
// metadata does not prove equal content, so the content is hashed.
func metadata(string, os.FileInfo) (string, time.Time, error) { return "", time.Time{}, nil }
