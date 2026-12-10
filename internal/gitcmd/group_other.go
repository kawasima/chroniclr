//go:build !unix

package gitcmd

import "os/exec"

// group leaves cmd as it is: Git alone is killed, and the processes it
// started may outlive it.
func group(*exec.Cmd) {}
