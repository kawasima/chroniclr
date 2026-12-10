//go:build unix

package gitcmd

import "syscall"

func leave() { syscall.Setpgid(0, 0) }
