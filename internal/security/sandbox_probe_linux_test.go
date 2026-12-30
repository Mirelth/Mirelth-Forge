//go:build linux

package security

import (
	"sync"
	"testing"
)

func TestH04DetectSandboxFallsBackToLandlockWhenBwrapUnusable(t *testing.T) {
	origProbe := probeBubblewrap
	origOnce := bwrapProbeOnce
	origUsable := bwrapUsable
	t.Cleanup(func() {
		probeBubblewrap = origProbe
		bwrapProbeOnce = origOnce
		bwrapUsable = origUsable
	})
	probeBubblewrap = func() bool { return false }
	bwrapProbeOnce = sync.Once{}
	bwrapUsable = false
	got := detectSandboxKind()
	if got == SandboxBubblewrap {
		t.Fatal("unusable bwrap must not be reported as bubblewrap")
	}
	if landlockABI() >= 1 && got != SandboxLandlock {
		t.Fatalf("expected Landlock fallback, got %s", got)
	}
	if landlockABI() < 1 && got != SandboxUnsupported {
		t.Fatalf("expected unsupported fallback, got %s", got)
	}
}
