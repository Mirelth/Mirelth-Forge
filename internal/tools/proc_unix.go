//go:build !windows

package tools

import (
	"os/exec"
	"syscall"
	"time"
)

// configureProcessTree places the command in its own process group so timeout
// or cancellation terminates all descendant processes cleanly.
func configureProcessTree(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err == nil {
			return nil
		}
		return cmd.Process.Kill()
	}
}

// AssignProcessToKillJob is a no-op on non-Windows platforms where Setpgid handles tree teardown.
func AssignProcessToKillJob(_ int) func() { return func() {} }
