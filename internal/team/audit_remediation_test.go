package team

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAuditGarbageCollectWorktreesPreservesActiveNested(t *testing.T) {
	dataDir := t.TempDir()
	activeWT := filepath.Join(dataDir, "worktrees", "autonomous", "run-active")
	expiredWT := filepath.Join(dataDir, "worktrees", "autonomous", "run-expired")
	_ = os.MkdirAll(activeWT, 0o755)
	_ = os.MkdirAll(expiredWT, 0o755)
	_ = os.WriteFile(filepath.Join(activeWT, ".git"), []byte("gitdir: /tmp/fake"), 0o644)
	_ = os.WriteFile(filepath.Join(expiredWT, ".git"), []byte("gitdir: /tmp/fake"), 0o644)

	old := time.Now().Add(-48 * time.Hour)
	_ = os.Chtimes(filepath.Join(dataDir, "worktrees", "autonomous"), old, old)
	_ = os.Chtimes(activeWT, old, old)
	_ = os.Chtimes(expiredWT, old, old)

	if err := NewMissionStore(dataDir).Save(&MissionRecord{
		ID:           "run-active",
		Status:       MissionRunning,
		WorktreePath: activeWT,
	}); err != nil {
		t.Fatal(err)
	}

	removed, err := GarbageCollectWorktrees(dataDir, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(activeWT); err != nil {
		t.Fatalf("active nested worktree must not be deleted: %v", err)
	}
	if _, err := os.Stat(expiredWT); !os.IsNotExist(err) {
		t.Fatalf("expired sibling worktree should be deleted, removed=%v", removed)
	}
}
