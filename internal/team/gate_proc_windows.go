//go:build windows

package team

import (
	"os/exec"
	"strconv"
)

func configureShellCmd(cmd *exec.Cmd) {
	// Windows taskkill /T terminates the tree; default CommandContext already
	// kills cmd.exe itself.
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
		_ = kill.Run()
		return cmd.Process.Kill()
	}
}
