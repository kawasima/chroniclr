//go:build !windows

package session

import "os"

func rename(from, to string) error { return os.Rename(from, to) }
