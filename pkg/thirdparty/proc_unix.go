//go:build unix

package thirdparty

import (
	"os/exec"
	"syscall"
)

// killProcessGroup starts the program in its own process group and makes
// cancellation kill the whole group, so children of e.g. a bash script
// do not outlive a timeout.
func killProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
