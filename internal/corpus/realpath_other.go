//go:build !darwin

package corpus

// diskPath returns the path of an existing file as the file system stores
// it, where that can differ from the path that opens it. Elsewhere it does
// not: on Windows filepath.EvalSymlinks already returns the stored case.
func diskPath(string) (string, bool) { return "", false }
