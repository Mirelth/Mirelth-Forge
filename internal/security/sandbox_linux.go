//go:build linux

package security

import "syscall"

// DetectLandlockABI probes the running Linux kernel for Landlock LSM support
// using a zero-CGO raw syscall (SYS_landlock_create_ruleset = 444 on amd64/arm64).
// Returns the supported ABI version (>= 1) or 0 if unavailable.
func DetectLandlockABI() int {
	const (
		sysLandlockCreateRuleset     = 444
		landlockCreateRulesetVersion = 1 << 0
	)
	r1, _, errno := syscall.Syscall(sysLandlockCreateRuleset, 0, 0, landlockCreateRulesetVersion)
	if errno != 0 || int(r1) < 1 {
		return 0
	}
	return int(r1)
}
