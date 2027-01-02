package team

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBranchTamperedTestsFlagsAddedTestFileAndSpaces(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "main.go"), "package main\nfunc main() {}\n")
	commitAll(t, repo, "init")

	wt, err := CreateWorktree(repo, dataDir, "tamper-added")
	if err != nil || wt == nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	defer wt.Cleanup()
	writeFile(t, filepath.Join(wt.Path, "cheat_test.go"), "package main\n")
	writeFile(t, filepath.Join(wt.Path, "dir with space", "x_test.go"), "package x\n")
	if err := wt.CommitAll("add tests"); err != nil {
		t.Fatal(err)
	}
	target, err := currentBranch(repo)
	if err != nil {
		t.Fatal(err)
	}
	issues, err := branchTamperedTests(wt, target)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(issues, "\n")
	if !strings.Contains(joined, "cheat_test.go") || !strings.Contains(joined, "dir with space") {
		t.Fatalf("added test files not flagged: %v", issues)
	}
}

func TestDigestTransitionFieldsPersistsMergeCommitAtomically(t *testing.T) {
	store := NewDigestStore(t.TempDir())
	if _, err := store.Add(DigestEntry{ID: "d1", Status: DigestApproved}); err != nil {
		t.Fatal(err)
	}
	got, err := store.TransitionFields("d1", []string{DigestApproved}, DigestMerged, "approved", func(e *DigestEntry) {
		e.MergeCommit = "abc123"
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != DigestMerged || got.MergeCommit != "abc123" {
		t.Fatalf("transition result = %+v", got)
	}
	entries, err := store.List()
	if err != nil || len(entries) != 1 || entries[0].MergeCommit != "abc123" || entries[0].Status != DigestMerged {
		t.Fatalf("persisted entries = %+v err=%v", entries, err)
	}
	if _, err := store.TransitionFields("d1", []string{DigestApproved}, DigestMerged, "again", nil); err == nil {
		t.Fatal("second transition from wrong status must fail")
	}
}

func TestRunVerificationSandboxStillRunsCommand(t *testing.T) {
	dir := t.TempDir()
	out, err := RunVerification(context.Background(), dir, GateOptions{VerifyCommands: []string{"echo sandbox-ok"}})
	if err != nil {
		t.Fatalf("RunVerification failed: %v", err)
	}
	if !strings.Contains(out, "sandbox-ok") {
		t.Fatalf("verification output missing marker: %q", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "nonexistent")); err == nil {
		t.Fatal("unexpected file")
	}
}
