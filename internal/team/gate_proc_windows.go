//go:build windows

package team

import (
	"os/exec"
	"strconv"
	"time"
)

func configureShellCmd(cmd *exec.Cmd) {
	// Windows taskkill /T terminates the tree; default CommandContext already
	// kills cmd.exe itself.
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
		_ = kill.Run()
		return cmd.Process.Kill()
	}
}
