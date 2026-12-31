package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAuditCLIFlagsDistillDigestGC(t *testing.T) {
	opts, code, done := parseFlags([]string{"distill", "--min-evidence", "3", "--dry-run"})
	if done || code != 0 {
		t.Fatalf("parseFlags distill failed: code=%d done=%v", code, done)
	}
	if opts.distillMinEvidence != 3 || !opts.importDryRun {
		t.Fatalf("distill flags = minEv:%d dryRun:%v, want 3/true", opts.distillMinEvidence, opts.importDryRun)
	}

	dataDir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dataDir, "team"), 0o700)
	dcode, dout := captureStdout(t, func() int { return runDigest([]string{"list"}, dataDir, false) })
	if dcode != 0 || !strings.Contains(dout, "Morning Digest") {
		t.Fatalf("digest list code=%d out=%q", dcode, dout)
	}

	gcode, gout := captureStdout(t, func() int { return runGC([]string{"--older-than", "7d", "--json"}, dataDir, false) })
	if gcode != 0 || !strings.Contains(gout, `"worktreeRemoved"`) {
		t.Fatalf("gc json code=%d out=%q", gcode, gout)
	}
}
