//go:build !windows

package team

import (
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func processAlive(pidText string) bool {
	pid, err := strconv.Atoi(pidText)
	if err != nil || pid <= 0 {
		return false
	}
	// Give the kernel a brief moment to reap the killed process.
	for i := 0; i < 20; i++ {
		if err := syscall.Kill(pid, 0); err != nil {
			return false
		}
		// In containers without a prompt subreaper, killed children can sit as
		// zombies ('Z') or dead ('X') while kill(pid, 0) still returns 0.
		if stat, rerr := os.ReadFile("/proc/" + pidText + "/stat"); rerr == nil {
			if idx := strings.LastIndexByte(string(stat), ')'); idx >= 0 && idx+2 < len(stat) {
				state := strings.TrimSpace(string(stat[idx+1:]))
				if strings.HasPrefix(state, "Z") || strings.HasPrefix(state, "X") {
					return false
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	return true
}
