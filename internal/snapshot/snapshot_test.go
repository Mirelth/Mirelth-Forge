package snapshot

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGitAndCopySnapshots(t *testing.T) {
	// 1. Copy snapshot mode (non-git)
	nonGit := t.TempDir()
	home1 := t.TempDir()
	f := filepath.Join(nonGit, "a.txt")
	_ = os.WriteFile(f, []byte("v1"), 0o644)

	store1 := NewStore(nonGit, home1, "sess-1")
	if store1.IsGit() {
		t.Fatal("expected non-git dir")
	}
	s1, err := store1.Create("before write")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(f, []byte("v2"), 0o644)
	_ = os.WriteFile(filepath.Join(nonGit, "extra.txt"), []byte("new"), 0o644)

	msg, err := store1.Restore(s1.ID)
	if err != nil {
		t.Fatalf("restoreCopy: %v", err)
	}
	if !strings.Contains(msg, "删除 1 个") {
		t.Fatalf("expected extra file deleted, got %s", msg)
	}
	got, _ := os.ReadFile(f)
	if string(got) != "v1" {
		t.Fatalf("expected v1, got %q", string(got))
	}
	if _, err := os.Stat(filepath.Join(nonGit, "extra.txt")); !os.IsNotExist(err) {
		t.Fatal("extra.txt should be deleted")
	}

	// 2. Git shadow ref mode
	repo := t.TempDir()
	home2 := t.TempDir()
	gitRun := func(args ...string) string {
		c := exec.Command("git", args...)
		c.Dir = repo
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
		return string(out)
	}
	gitRun("init")
	gitRun("config", "user.email", "test@example.com")
	gitRun("config", "user.name", "Test")
	_ = os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(".env\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "app.go"), []byte("package main\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, ".env"), []byte("KEY=v1\r\n"), 0o644)
	gitRun("add", ".gitignore", "app.go")
	gitRun("commit", "-m", "init")

	logBefore := gitRun("log", "--oneline")

	store2 := NewStore(repo, home2, "sess-2")
	if !store2.IsGit() {
		t.Fatal("expected git repo")
	}
	gs, err := store2.Create("edit app")
	if err != nil {
		t.Fatalf("createGit: %v", err)
	}
	_ = os.WriteFile(filepath.Join(repo, "app.go"), []byte("broken\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, ".env"), []byte("KEY=broken\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repo, "junk.go"), []byte("junk\n"), 0o644)

	msg2, err := store2.Restore(gs.ID)
	if err != nil {
		t.Fatalf("restoreGit: %v", err)
	}
	if !strings.Contains(msg2, "已回到快照") {
		t.Fatalf("unexpected msg: %s", msg2)
	}
	appBytes, _ := os.ReadFile(filepath.Join(repo, "app.go"))
	if string(appBytes) != "package main\n" {
		t.Fatalf("expected restored app.go, got %q", string(appBytes))
	}
	envBytes, _ := os.ReadFile(filepath.Join(repo, ".env"))
	if string(envBytes) != "KEY=v1\r\n" {
		t.Fatalf("expected CRLF-faithful .env, got %q", string(envBytes))
	}
	if _, err := os.Stat(filepath.Join(repo, "junk.go")); !os.IsNotExist(err) {
		t.Fatal("junk.go should be deleted")
	}
	if gitRun("log", "--oneline") != logBefore {
		t.Fatal("git log must remain unpolluted")
	}
}

func TestGitSnapshotSessionIsolation(t *testing.T) {
	repo := t.TempDir()
	home := t.TempDir()
	gitRun := func(args ...string) {
		c := exec.Command("git", args...)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	gitRun("init")
	gitRun("config", "user.email", "test@example.com")
	gitRun("config", "user.name", "Test")
	target := filepath.Join(repo, "file.txt")
	_ = os.WriteFile(target, []byte("base\n"), 0o644)
	gitRun("add", "file.txt")
	gitRun("commit", "-m", "init")

	storeA := NewStore(repo, home, "sess-A")
	storeB := NewStore(repo, home, "sess-B")

	_ = os.WriteFile(target, []byte("state-A\n"), 0o644)
	snapA, err := storeA.Create("snap A")
	if err != nil {
		t.Fatalf("storeA.Create: %v", err)
	}

	_ = os.WriteFile(target, []byte("state-B\n"), 0o644)
	snapB, err := storeB.Create("snap B")
	if err != nil {
		t.Fatalf("storeB.Create: %v", err)
	}
	if snapA.ID != 1 || snapB.ID != 1 {
		t.Fatalf("expected independent per-session IDs (1,1), got (%d,%d)", snapA.ID, snapB.ID)
	}

	// Restoring session A must recover state-A, never overwritten by session B.
	if _, err := storeA.Restore(snapA.ID); err != nil {
		t.Fatalf("storeA.Restore: %v", err)
	}
	gotA, _ := os.ReadFile(target)
	if string(gotA) != "state-A\n" {
		t.Fatalf("storeA restored %q, want state-A", string(gotA))
	}

	// Restoring session B must recover state-B.
	if _, err := storeB.Restore(snapB.ID); err != nil {
		t.Fatalf("storeB.Restore: %v", err)
	}
	gotB, _ := os.ReadFile(target)
	if string(gotB) != "state-B\n" {
		t.Fatalf("storeB restored %q, want state-B", string(gotB))
	}
}

func TestCopySnapshotRefusesSymlinkTarget(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	home := t.TempDir()
	f := filepath.Join(ws, "target.txt")
	_ = os.WriteFile(f, []byte("v1"), 0o644)
	ext := filepath.Join(outside, "victim.txt")
	_ = os.WriteFile(ext, []byte("untouched"), 0o644)

	store := NewStore(ws, home, "sess-sym")
	s, err := store.Create("snap")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(f)
	if err := os.Symlink(ext, f); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	_, _ = store.Restore(s.ID)
	got, _ := os.ReadFile(ext)
	if string(got) != "untouched" {
		t.Fatalf("restoreCopy wrote through symlink! outside file=%q", string(got))
	}
}
