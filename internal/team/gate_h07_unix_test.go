//go:build !windows

package team

import (
	"strconv"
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
		time.Sleep(25 * time.Millisecond)
	}
	return true
}
