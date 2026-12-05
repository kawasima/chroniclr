package session

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"
)

// lockExclusive takes the lock by creating path exclusively, where flock is not
// available (Windows, Solaris, AIX, ...). A lock older than staleAfter is
// taken to be left by a crashed hook and removed.
func lockExclusive(path string) (func(), error) {
	const (
		retry      = 5 * time.Millisecond
		giveUp     = 5 * time.Second
		staleAfter = 30 * time.Second
	)
	path += ".excl"
	deadline := time.Now().Add(giveUp)
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			f.Close()
			return func() { os.Remove(path) }, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		if fi, err := os.Stat(path); err == nil && time.Since(fi.ModTime()) > staleAfter {
			os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for %s", path)
		}
		time.Sleep(retry)
	}
}
