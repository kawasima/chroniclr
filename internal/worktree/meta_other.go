//go:build !darwin && !linux

package worktree

import "os"

// metadata is "" where the platform reports no change time: without one,
// equal metadata does not prove equal content, so every comparison hashes.
func metadata(os.FileInfo) string { return "" }
