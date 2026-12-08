package filelock

import (
	"errors"
	"os"
	"syscall"
	"time"
)

// rename retries while the file it replaces is held open by another
// process, as virus scanners and the search indexer do with a file just
// written; Windows then refuses the replacement for a moment. cmd/go does
// the same in its robustio package.
func rename(from, to string) error {
	deadline := time.Now().Add(2 * time.Second)
	for wait := time.Millisecond; ; wait = min(2*wait, 100*time.Millisecond) {
		err := os.Rename(from, to)
		if err == nil || !held(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(wait)
	}
}

// held reports whether err is Windows refusing a file another process
// has open.
func held(err error) bool {
	const sharingViolation = syscall.Errno(32) // ERROR_SHARING_VIOLATION
	return errors.Is(err, syscall.ERROR_ACCESS_DENIED) || errors.Is(err, sharingViolation)
}
