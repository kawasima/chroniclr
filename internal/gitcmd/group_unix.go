//go:build unix

package gitcmd

import (
	"os/exec"
	"syscall"
)

// group starts cmd in a process group of its own, which is killed whole
// when the command is: the processes Git starts, such as filters, are in
// it unless they leave it.
func group(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
