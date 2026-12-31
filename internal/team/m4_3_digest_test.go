package team

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestM43ReviewRiskTiers(t *testing.T) {
	cases := []struct {
		files []string
		diff  string
		want  ReviewTier
	}{
		{[]string{"README.md", "docs/guide.md"}, "", Tier0},
		{[]string{"internal/server/server.go"}, "+func x() {}", Tier1},
		{[]string{"internal/auth/session.go"}, "", Tier2},
		{[]string{"internal/security/guard.go"}, "", Tier2},
		{[]string{"db/migrations/001_init.sql"}, "", Tier2},
		{[]string{".github/workflows/ci.yml"}, "", Tier2},
		{[]string{"internal/api/handler_test.go"}, "", Tier2},
		{[]string{"go.mod", "go.sum"}, "", Tier2},
		{[]string{"internal/server/server.go"}, strings.Repeat("+line\n", Tier2DiffLines+1), Tier2},
	}
	for _, tc := range cases {
		got, reason := ClassifyReviewRisk(tc.files, tc.diff)
		if got != tc.want {
			t.Errorf("files=%v diffLines=%d tier=%v want=%v reason=%q", tc.files, countDiffLines(tc.diff), got, tc.want, reason)
		}
	}
	// More than Tier2Files regular files escalates too.
	many := make([]string, Tier2Files+1)
	for i := range many {
		many[i] = "internal/pkg/file" + string(rune('a'+i%26)) + ".go"
	}
	if got, _ := ClassifyReviewRisk(many, ""); got != Tier2 {
		t.Errorf("large file count tier=%v want Tier2", got)
	}
}

func TestM43ReviewPromptKeepsFullDiffAndConfidence(t *testing.T) {
	big := strings.Repeat("+this is a changed line that should never be silently dropped\n", 400)
	r := &SubagentResult{Name: "coder", Role: "coder", Branch: "forge/x", PatchText: "--- a/x\n+++ b/x\n@@\n" + big + "+TAIL_MARKER_END\n"}
	got := buildReviewPrompt("goal", r, "ok", nil)
	if !strings.Contains(got, "TAIL_MARKER_END") {
		t.Fatal("review prompt silently truncated large diff")
	}
	if strings.Contains(got, "diff truncated") {
		t.Fatal("review prompt still advertises truncation")
	}
	for _, out := range []string{"CONFIDENCE: 0.4\nVERDICT: PASS", "confidence: 50%\nVERDICT: PASS", "低置信度\nVERDICT: PASS", "VERDICT: PASS"} {
		if !ReviewConfidenceLow(out) {
			t.Errorf("expected low confidence for %q", out)
		}
	}
	for _, out := range []string{"CONFIDENCE: 0.9\nVERDICT: PASS", "CONFIDENCE: 0.7\nVERDICT: PASS"} {
		if ReviewConfidenceLow(out) {
			t.Errorf("unexpected low confidence for %q", out)
		}
	}
}

func TestM43MorningDigestPersistenceAndTransitions(t *testing.T) {
	dir := t.TempDir()
	store := NewDigestStore(dir)
	e, err := store.Add(DigestEntry{
		ID: "mission-1", Worker: "coder-1", TeamID: "team-1", Goal: "g",
		Branch: "forge/coder-1", RepoRoot: "/repo", WorktreePath: "/wt",
		Tier: "tier2", Reason: "sensitive paths: internal/auth/x.go",
		ChangedFiles: []string{"internal/auth/x.go"}, Status: DigestPending,
	})
	if err != nil || e.Status != DigestPending {
		t.Fatalf("add: %+v err=%v", e, err)
	}
	// A new store instance reads the same persisted queue.
	reloaded := NewDigestStore(dir)
	pending, err := reloaded.Pending()
	if err != nil || len(pending) != 1 || pending[0].ID != "mission-1" {
		t.Fatalf("pending after reload: %+v err=%v", pending, err)
	}
	if md := RenderMorningDigest(pending); !strings.Contains(md, "mission-1") || !strings.Contains(md, "tier2") {
		t.Fatalf("digest render missing entry:\n%s", md)
	}
	updated, err := reloaded.Update("mission-1", DigestRolledBack, "rejected by user")
	if err != nil || updated.Status != DigestRolledBack || updated.DecisionNote != "rejected by user" {
		t.Fatalf("update: %+v err=%v", updated, err)
	}
	if pending, _ := reloaded.Pending(); len(pending) != 0 {
		t.Fatalf("non-pending entry still in pending: %+v", pending)
	}
}

func TestM43Tier2BranchQueuedNotMerged(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "internal", "auth", "auth.go"), "package auth\n\nfunc Allow() bool { return false }\n")
	commitAll(t, repo, "init")

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: repo, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	board := NewBoard()
	board.StartRun("team-tier2", "team", "harden auth")
	coord := &Coordinator{
		Cfg: cfg, Board: board, AutoGate: true,
		Gate:     GateOptions{VerifyCommands: []string{"git diff --check"}, Timeout: time.Minute},
		Reviewer: func(context.Context, string) (string, error) { return "CONFIDENCE: 0.95\nVERDICT: PASS", nil },
	}
	wt, err := CreateWorktree(repo, dataDir, "w-tier2")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wt.Path, "internal", "auth", "auth.go"), "package auth\n\nfunc Allow() bool { return true }\n")
	board.AddWorker(WorkerState{ID: "w-tier2", Name: "coder-tier2", Role: "coder", Branch: wt.Branch, Status: StatusRunning})
	res := SubagentResult{ID: "w-tier2", Name: "coder-tier2", Role: "coder", Branch: wt.Branch, WorktreePath: wt.Path, MissionID: missionID("team-tier2", "w-tier2"), worktree: wt}
	res.ChangedFiles, res.PatchText = wt.CaptureChanges()
	results := []SubagentResult{res}
	coord.runReviewGate(context.Background(), "team-tier2", "harden auth", results)
	if results[0].Err != nil {
		t.Fatalf("gate returned error: %v", results[0].Err)
	}
	if results[0].MergeStatus != MissionAwaitingHuman {
		t.Fatalf("tier2 branch merge status=%q, want awaiting-human", results[0].MergeStatus)
	}
	raw, _ := os.ReadFile(filepath.Join(repo, "internal", "auth", "auth.go"))
	if strings.Contains(string(raw), "return true") {
		t.Fatalf("tier2 branch was auto-merged:\n%s", raw)
	}
	pending, err := NewDigestStore(dataDir).Pending()
	if err != nil || len(pending) != 1 || !strings.Contains(pending[0].Reason, "sensitive paths") {
		t.Fatalf("digest not persisted: %+v err=%v", pending, err)
	}
	rec, _ := coord.missionStore().Load(results[0].MissionID)
	if rec == nil || rec.Status != MissionAwaitingHuman {
		t.Fatalf("mission status not awaiting-human: %+v", rec)
	}
	_ = wt.CleanupWorktree(true)

	// Low-confidence Tier1 review also lands in the digest instead of merging.
	wt2, err := CreateWorktree(repo, dataDir, "w-lowconf")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wt2.Path, "internal", "auth", "auth.go"), "package auth\n\nfunc Allow() bool { return false }\n// tweak\n")
	coord.Reviewer = func(context.Context, string) (string, error) {
		return "CONFIDENCE: 0.3\nVERDICT: PASS", nil
	}
	res2 := SubagentResult{ID: "w-lowconf", Name: "coder-lowconf", Role: "coder", Branch: wt2.Branch, WorktreePath: wt2.Path, MissionID: missionID("team-low", "w-lowconf"), worktree: wt2}
	res2.ChangedFiles, res2.PatchText = wt2.CaptureChanges()
	results2 := []SubagentResult{res2}
	coord.runReviewGate(context.Background(), "team-low", "goal", results2)
	if results2[0].MergeStatus != MissionAwaitingHuman {
		t.Fatalf("low-confidence merge status=%q, want awaiting-human", results2[0].MergeStatus)
	}
	_ = wt2.CleanupWorktree(true)
}
