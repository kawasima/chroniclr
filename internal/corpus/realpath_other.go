//go:build !darwin

package corpus

// storedResolved returns the path of an existing directory as the file
// system stores it, symbolic links resolved, where the platform gives it in
// one call. Elsewhere the directories are listed (listings.storedPath).
func storedResolved(string) (string, bool) { return "", false }
