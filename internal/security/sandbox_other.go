//go:build !linux

package security

// DetectLandlockABI returns 0 on non-Linux platforms.
func DetectLandlockABI() int { return 0 }
