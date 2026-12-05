//go:build !(darwin || linux || freebsd || netbsd || openbsd || dragonfly)

package session

// lockFile uses an exclusively created lock file where flock is not available.
func lockFile(path string) (func(), error) { return lockExclusive(path) }
