package team

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestH07DefaultVerifyUsesGoTest(t *testing.T) {
	t.Setenv("FORGE_MERGE_VERIFY", "")
	repo := t.TempDir()
	writeFile(t, filepath.Join(repo, "go.mod"), "module example.com/x\n\ngo 1.22\n")
	cmds := DefaultVerifyCommands(repo)
	if len(cmds) != 1 || cmds[0] != "go test ./..." {
		t.Fatalf("DefaultVerifyCommands = %v, want [go test ./...]", cmds)
	}
}

func TestH07MergeGateBlocksTestTampering(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "main.go"), "package main\nfunc main() {}\n")
	writeFile(t, filepath.Join(repo, "main_test.go"), "package main\nimport \"testing\"\nfunc TestA(t *testing.T) {}\n")
	commitAll(t, repo, "init")

	wt, err := CreateWorktree(repo, dataDir, "coder-tamper")
	if err != nil || wt == nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	defer wt.Cleanup()
	// Worker weakens the test to force a green gate.
	writeFile(t, filepath.Join(wt.Path, "main_test.go"), "package main\nimport \"testing\"\nfunc TestA(t *testing.T) { t.Skip(\"broken\") }\n")

	err = MergeGate(context.Background(), wt, GateOptions{VerifyCommands: []string{"git diff --check"}})
	if err == nil || !strings.Contains(err.Error(), "测试") {
		t.Fatalf("expected test tampering rejection, got %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(repo, "main_test.go"))
	if !strings.Contains(string(raw), "func TestA(t *testing.T) {}") {
		t.Fatalf("blocked merge mutated main test: %s", raw)
	}

	// Explicitly authorized tester edits are allowed through.
	if err := MergeGate(context.Background(), wt, GateOptions{VerifyCommands: []string{"git diff --check"}, AllowTestEdits: true}); err != nil {
		t.Fatalf("AllowTestEdits should permit tester change: %v", err)
	}
}

func TestH07RunShellCommandTimeoutKillsProcessGroup(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	command := "sleep 30 & echo $! > child.pid; wait"
	if runtime.GOOS == "windows" {
		// cmd.exe has no sleep/background &; a long ping keeps the child tree
		// alive long enough for the timeout path to kill it.
		command = "ping -n 30 127.0.0.1 >nul"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := runShellCommand(ctx, dir, command)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("timeout took too long: %v", elapsed)
	}
	if runtime.GOOS == "windows" {
		return
	}
	raw, rerr := os.ReadFile(pidFile)
	if rerr == nil {
		pidText := strings.TrimSpace(string(raw))
		if pidText != "" && processAlive(pidText) {
			t.Fatalf("child process %s survived timeout kill", pidText)
		}
	}
}
