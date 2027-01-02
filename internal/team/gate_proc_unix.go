//go:build !windows

package team

import (
	"os/exec"
	"syscall"
	"time"
)

// configureShellCmd puts the shell command in its own process group and makes
// context cancellation kill the entire group, so a timed-out `sh -c` cannot
// leave background children running.
func configureShellCmd(cmd *exec.Cmd) {
	cmd.WaitDelay = 2 * time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
