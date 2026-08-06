//go:build !windows

package repocache

import (
	"os/exec"
	"syscall"
)

// configureGitCommandCancellation puts Git and its credential/transport
// helpers in one process group. Canceling a checkout must stop the whole
// remote operation, not only the top-level git process.
func configureGitCommandCancellation(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
