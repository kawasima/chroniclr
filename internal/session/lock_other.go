//go:build !unix

package session

// lockFile is a no-op where flock is unavailable; concurrent hooks may then
// lose an update, which only causes a repeated notice.
func lockFile(string) (func(), error) { return func() {}, nil }
