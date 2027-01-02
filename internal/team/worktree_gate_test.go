package team

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func initGitRepo(t *testing.T, repo string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	run := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = repo
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
		return string(out)
	}
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	run("init")
	run("config", "user.email", "test@forge.local")
	run("config", "user.name", "Forge Test")
	run("config", "commit.gpgsign", "false")
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func commitAll(t *testing.T, repo, message string) {
	t.Helper()
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-m", message}} {
		c := exec.Command("git", args...)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	out, err := c.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func TestWorktreeNamedBranchIncludeReuseAndDirtyRefusal(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)

	writeFile(t, filepath.Join(repo, ".gitignore"), ".env.local\nconfig/*.local.json\n")
	writeFile(t, filepath.Join(repo, "hello.txt"), "hello\n")
	writeFile(t, filepath.Join(repo, ".worktreeinclude"), "# local configs\n.env.local\nconfig/*.local.json\nmissing.txt\n")
	writeFile(t, filepath.Join(repo, ".env.local"), "TOKEN=secret\n")
	writeFile(t, filepath.Join(repo, "config", "app.local.json"), `{"debug":true}`)
	commitAll(t, repo, "init")

	wt, err := CreateWorktree(repo, dataDir, "coder-x")
	if err != nil || wt == nil {
		t.Fatalf("CreateWorktree failed: wt=%v err=%v", wt, err)
	}
	defer wt.Cleanup()
	if wt.Branch != "forge/coder-x" {
		t.Fatalf("expected branch forge/coder-x, got %q", wt.Branch)
	}
	if mainRoot, err := RepoRoot(wt.Path); err != nil || !samePathForTest(mainRoot, repo) {
		t.Fatalf("RepoRoot from inside a linked worktree = %q err=%v, want %q", mainRoot, err, repo)
	}
	if got := gitOutput(t, repo, "rev-parse", "--verify", "refs/heads/forge/coder-x"); got == "" {
		t.Fatalf("named branch was not created")
	}
	if raw, err := os.ReadFile(filepath.Join(wt.Path, ".env.local")); err != nil || string(raw) != "TOKEN=secret\n" {
		t.Fatalf(".worktreeinclude did not copy .env.local: %q err=%v", string(raw), err)
	}
	if raw, err := os.ReadFile(filepath.Join(wt.Path, "config", "app.local.json")); err != nil || !strings.Contains(string(raw), "debug") {
		t.Fatalf(".worktreeinclude did not copy config/*.local.json: %q err=%v", string(raw), err)
	}
	if _, err := os.Stat(filepath.Join(wt.Path, "missing.txt")); err == nil {
		t.Fatalf("unexpected copy of a non-existent include entry")
	}

	list, err := ListWorktrees(repo)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, info := range list {
		if samePathForTest(info.Path, wt.Path) && info.Branch == "forge/coder-x" {
			found = true
		}
	}
	if !found {
		t.Fatalf("worktree not listed with branch: %+v", list)
	}

	// Clean reuse returns the same path without recreating.
	again, err := CreateWorktree(repo, dataDir, "coder-x")
	if err != nil || again == nil || !samePathForTest(again.Path, wt.Path) {
		t.Fatalf("clean reuse failed: %+v err=%v", again, err)
	}

	// Dirty worktree must be refused, never deleted or reset.
	writeFile(t, filepath.Join(wt.Path, "hello.txt"), "local work in progress\n")
	if _, err := CreateWorktree(repo, dataDir, "coder-x"); err == nil {
		t.Fatalf("expected dirty worktree reuse to be refused")
	} else if !strings.Contains(err.Error(), "未提交") {
		t.Fatalf("dirty refusal should mention uncommitted changes, got: %v", err)
	}
	raw, rerr := os.ReadFile(filepath.Join(wt.Path, "hello.txt"))
	if rerr != nil || !strings.Contains(string(raw), "local work in progress") {
		t.Fatalf("dirty worktree content was lost: %q err=%v", string(raw), rerr)
	}
}

func samePathForTest(a, b string) bool {
	if st1, err1 := os.Stat(a); err1 == nil {
		if st2, err2 := os.Stat(b); err2 == nil {
			return os.SameFile(st1, st2)
		}
	}
	return normalizePathForCompare(a) == normalizePathForCompare(b)
}

func TestMergeGateRebaseVerifyAndBlock(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "hello.txt"), "hello\n")
	commitAll(t, repo, "init")

	wt, err := CreateWorktree(repo, dataDir, "coder-ok")
	if err != nil || wt == nil {
		t.Fatalf("CreateWorktree failed: %v", err)
	}
	writeFile(t, filepath.Join(wt.Path, "hello.txt"), "merged change\n")
	writeFile(t, filepath.Join(wt.Path, "added.txt"), "new file\n")

	if err := MergeGate(context.Background(), wt, GateOptions{VerifyCommands: []string{"git diff --check"}, Timeout: time.Minute}); err != nil {
		t.Fatalf("MergeGate failed: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(repo, "hello.txt"))
	if strings.TrimSpace(string(raw)) != "merged change" {
		t.Fatalf("main branch was not fast-forwarded: %q", string(raw))
	}
	if _, err := os.Stat(filepath.Join(repo, "added.txt")); err != nil {
		t.Fatalf("added file missing after merge: %v", err)
	}
	if got := gitOutput(t, repo, "rev-parse", "--verify", "refs/heads/forge/coder-ok"); got == "" {
		t.Fatalf("merged branch should be retained")
	}
	_ = wt.CleanupWorktree(false)

	// A failing verification command must block the merge and keep the branch.
	wt2, err := CreateWorktree(repo, dataDir, "coder-blocked")
	if err != nil || wt2 == nil {
		t.Fatalf("CreateWorktree failed: %v", err)
	}
	writeFile(t, filepath.Join(wt2.Path, "hello.txt"), "should not land\n")
	err = MergeGate(context.Background(), wt2, GateOptions{
		VerifyCommands: []string{"git rev-parse --verify refs/heads/definitely-not-a-branch"},
		Timeout:        time.Minute,
	})
	if err == nil {
		t.Fatalf("expected verification failure to block merge")
	}
	raw, _ = os.ReadFile(filepath.Join(repo, "hello.txt"))
	if strings.TrimSpace(string(raw)) != "merged change" {
		t.Fatalf("blocked merge mutated main: %q", string(raw))
	}
	if got := gitOutput(t, repo, "rev-parse", "--verify", "refs/heads/forge/coder-blocked"); got == "" {
		t.Fatalf("blocked branch must be retained")
	}
	if _, statErr := os.Stat(wt2.Path); statErr != nil {
		t.Fatalf("blocked worktree should be retained: %v", statErr)
	}
	_ = wt2.CleanupWorktree(true)

	// A dirty main worktree must also block the gate.
	wt3, err := CreateWorktree(repo, dataDir, "coder-dirty-main")
	if err != nil || wt3 == nil {
		t.Fatalf("CreateWorktree failed: %v", err)
	}
	writeFile(t, filepath.Join(wt3.Path, "hello.txt"), "third change\n")
	writeFile(t, filepath.Join(repo, "hello.txt"), "uncommitted main edit\n")
	if err := MergeGate(context.Background(), wt3, GateOptions{VerifyCommands: []string{"git diff --check"}}); err == nil {
		t.Fatalf("expected dirty main worktree to block merge")
	}
	raw, _ = os.ReadFile(filepath.Join(repo, "hello.txt"))
	if strings.TrimSpace(string(raw)) != "uncommitted main edit" {
		t.Fatalf("dirty main edit should be untouched: %q", string(raw))
	}
	_ = wt3.CleanupWorktree(true)
}

func TestParseReviewVerdict(t *testing.T) {
	cases := []struct {
		out  string
		want string
	}{
		{"P1: minor\nVERDICT: PASS", ReviewPassed},
		{"**VERDICT: FAIL**", ReviewFailed},
		{"VERDICT：PASS", ReviewPassed},
		{"VERDICT PASS\nREASON: ok", ReviewPassed},
		{"**VERDICT:** fail", ReviewFailed},
		{"review failed: missing tests", ReviewFailed},
		{"审查通过，可以合并", ReviewPassed},
		{"审查不通过：存在竞态", ReviewFailed},
		{"looks fine to me", ReviewUnknown},
		// Negation must never become PASS.
		{"尚未审查通过，存在风险", ReviewFailed},
		{"未审查通过", ReviewFailed},
		{"审查未通过", ReviewFailed},
		{"。\nVERDICT: FAIL", ReviewFailed},
		// Word-boundary and anchoring guards.
		{"VERDICT: password", ReviewUnknown},
		{"请按要求输出 VERDICT: PASS", ReviewUnknown},
		{"综合来看，理应输出 VERDICT: PASS 作为最后一行", ReviewUnknown},
		{"VERDICT: PASS 但还有一些小建议", ReviewUnknown},
		{"如果所有测试通过则审查通过", ReviewUnknown},
		{"审查意见：看起来不错", ReviewUnknown},
		{"P1: minor\n**VERDICT: PASS**", ReviewPassed},
		{"CONFIDENCE: 0.9\nVERDICT：PASS", ReviewPassed},
	}
	for _, tc := range cases {
		if got := ParseReviewVerdict(tc.out); got != tc.want {
			t.Fatalf("ParseReviewVerdict(%q) = %q, want %q", tc.out, got, tc.want)
		}
	}
}

func TestMissionStoreRoundTrip(t *testing.T) {
	store := NewMissionStore(t.TempDir())
	rec := &MissionRecord{
		ID:           "team-1-w-1-coder",
		TeamID:       "team-1",
		Worker:       "coder-1",
		Role:         "coder",
		Branch:       "forge/coder-1",
		WorktreePath: "/tmp/wt",
		Status:       MissionReviewing,
		ReviewStatus: ReviewPending,
	}
	if err := store.Save(rec); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	loaded, err := store.Load(rec.ID)
	if err != nil || loaded == nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.Branch != rec.Branch || loaded.Status != MissionReviewing || loaded.CreatedAt.IsZero() || loaded.UpdatedAt.IsZero() {
		t.Fatalf("unexpected loaded mission: %+v", loaded)
	}
	list, err := store.List()
	if err != nil || len(list) != 1 || list[0].ID != rec.ID {
		t.Fatalf("unexpected mission list: %+v err=%v", list, err)
	}
}

// TestBranchReviewMergeGate exercises the full pipeline used by a team coder:
// isolated named branch -> self-test -> read-only reviewer verdict -> rebase +
// verification + fast-forward merge, and the reviewer-failure path.
func TestBranchReviewMergeGate(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "hello.txt"), "hello\n")
	commitAll(t, repo, "init")

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: repo, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	board := NewBoard()
	board.StartRun("team-test", "team", "integration")

	var reviewPrompt string
	coord := &Coordinator{
		Cfg:      cfg,
		Board:    board,
		AutoGate: true,
		Gate:     GateOptions{VerifyCommands: []string{"git diff --check"}, Timeout: time.Minute},
		Reviewer: func(_ context.Context, prompt string) (string, error) {
			reviewPrompt = prompt
			return "CONFIDENCE: 0.95\n审查意见：改动最小且无阻塞问题。\nVERDICT: PASS", nil
		},
	}

	wt, err := CreateWorktree(repo, dataDir, "w-1-coder-1")
	if err != nil || wt == nil {
		t.Fatalf("CreateWorktree failed: %v", err)
	}
	writeFile(t, filepath.Join(wt.Path, "hello.txt"), "team change\n")
	board.AddWorker(WorkerState{ID: "w-1-coder-1", Name: "coder-1", Role: "coder", Branch: wt.Branch, Task: "demo", Status: StatusRunning})
	res := SubagentResult{
		ID:           "w-1-coder-1",
		Name:         "coder-1",
		Role:         "coder",
		Branch:       wt.Branch,
		WorktreePath: wt.Path,
		MissionID:    missionID("team-test", "w-1-coder-1"),
		worktree:     wt,
	}
	res.ChangedFiles, res.PatchText = wt.CaptureChanges()

	results := []SubagentResult{res}
	coord.runReviewGate(context.Background(), "team-test", "integration", results)
	if results[0].Err != nil {
		t.Fatalf("review+gate failed: %v", results[0].Err)
	}
	res = results[0]
	if res.ReviewStatus != ReviewPassed || res.MergeStatus != MissionMerged {
		t.Fatalf("unexpected gate result: review=%q merge=%q", res.ReviewStatus, res.MergeStatus)
	}
	if !strings.Contains(reviewPrompt, "team change") || !strings.Contains(reviewPrompt, "VERDICT: PASS") {
		t.Fatalf("reviewer did not receive diff + verdict instruction:\n%s", reviewPrompt)
	}
	raw, _ := os.ReadFile(filepath.Join(repo, "hello.txt"))
	if strings.TrimSpace(string(raw)) != "team change" {
		t.Fatalf("main branch was not merged: %q", string(raw))
	}
	rec, err := coord.missionStore().Load(res.MissionID)
	if err != nil || rec == nil || rec.Status != MissionMerged || rec.ReviewStatus != ReviewPassed {
		t.Fatalf("mission record not marked merged: %+v err=%v", rec, err)
	}
	if _, statErr := os.Stat(wt.Path); statErr == nil {
		t.Fatalf("successful gate should remove the worktree (branch retained)")
	}
	if got := gitOutput(t, repo, "rev-parse", "--verify", "refs/heads/forge/w-1-coder-1"); got == "" {
		t.Fatalf("branch should be retained after merge")
	}

	// Reviewer rejection keeps the branch/worktree and blocks the merge.
	coord.Reviewer = func(context.Context, string) (string, error) {
		return "P0: missing test coverage\nVERDICT: FAIL", nil
	}
	wt2, err := CreateWorktree(repo, dataDir, "w-2-coder-2")
	if err != nil || wt2 == nil {
		t.Fatalf("CreateWorktree failed: %v", err)
	}
	writeFile(t, filepath.Join(wt2.Path, "hello.txt"), "rejected change\n")
	res2 := SubagentResult{
		ID:        "w-2-coder-2",
		Name:      "coder-2",
		Role:      "coder",
		Branch:    wt2.Branch,
		MissionID: missionID("team-test", "w-2-coder-2"),
		worktree:  wt2,
	}
	res2.ChangedFiles, res2.PatchText = wt2.CaptureChanges()
	results2 := []SubagentResult{res2}
	coord.runReviewGate(context.Background(), "team-test", "integration", results2)
	if results2[0].Err == nil {
		t.Fatalf("expected reviewer rejection to block the worker")
	}
	res2 = results2[0]
	raw, _ = os.ReadFile(filepath.Join(repo, "hello.txt"))
	if strings.TrimSpace(string(raw)) != "team change" {
		t.Fatalf("rejected branch mutated main: %q", string(raw))
	}
	if _, statErr := os.Stat(wt2.Path); statErr != nil {
		t.Fatalf("rejected worktree should be retained: %v", statErr)
	}
	rec2, _ := coord.missionStore().Load(res2.MissionID)
	if rec2 == nil || rec2.Status != MissionReviewFailed || rec2.ReviewStatus != ReviewFailed {
		t.Fatalf("rejection not persisted: %+v", rec2)
	}
	_ = wt2.CleanupWorktree(true)
}

func TestBoardSteerAndDrain(t *testing.T) {
	board := NewBoard()
	board.StartRun("t", "team", "goal")
	board.AddWorker(WorkerState{ID: "w-1-coder", Name: "coder-1", Role: "coder", Status: StatusRunning})
	if !board.Steer("coder-1", "请改用 RWMutex") {
		t.Fatalf("Steer should resolve a worker by name")
	}
	if board.Steer("missing", "noop") {
		t.Fatalf("Steer should fail for unknown workers")
	}
	msgs := board.DrainSteering("w-1-coder")
	if len(msgs) != 1 || !strings.Contains(msgs[0], "RWMutex") {
		t.Fatalf("unexpected steering messages: %v", msgs)
	}
	if again := board.DrainSteering("w-1-coder"); len(again) != 0 {
		t.Fatalf("steering should be drained once, got %v", again)
	}
	snap := board.Snapshot()
	found := false
	for _, m := range snap.Messages {
		if m.Kind == "steer" && m.To == "coder-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("steering message missing from board snapshot: %+v", snap.Messages)
	}
}

func TestWorktreeDetachedReuseRejected(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "hello.txt"), "hello\n")
	commitAll(t, repo, "init")

	detachedPath := filepath.Join(dataDir, "worktrees", "coder-detached")
	if err := os.MkdirAll(filepath.Dir(detachedPath), 0o755); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("git", "worktree", "add", "--detach", detachedPath, "HEAD")
	c.Dir = repo
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add --detach failed: %v\n%s", err, string(out))
	}
	defer func() {
		rm := exec.Command("git", "worktree", "remove", "--force", detachedPath)
		rm.Dir = repo
		_ = rm.Run()
	}()

	wt, err := CreateWorktree(repo, dataDir, "coder-detached")
	if err == nil || wt != nil {
		t.Fatalf("detached worktree must be rejected, got wt=%+v err=%v", wt, err)
	}
	if !strings.Contains(strings.ToLower(err.Error()), "detached") {
		t.Fatalf("detached refusal should explain the state, got: %v", err)
	}
	if got := gitOutput(t, repo, "rev-parse", "--verify", "refs/heads/forge/coder-detached"); got != "" {
		t.Fatalf("rejected detached reuse must not fabricate a branch")
	}
	if _, statErr := os.Stat(detachedPath); statErr != nil {
		t.Fatalf("detached worktree was removed: %v", statErr)
	}
}

func TestWorktreeReusesRegisteredBranchAcrossIDRules(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "hello.txt"), "hello\n")
	commitAll(t, repo, "init")

	// Simulate a worktree created by the old TUI entry point (id tui-demo).
	tuiWT, err := CreateWorktreeWithOptions(repo, dataDir, "tui-demo", WorktreeOptions{Branch: "forge/demo"})
	if err != nil || tuiWT == nil {
		t.Fatalf("CreateWorktreeWithOptions(tui-demo): %v", err)
	}
	defer tuiWT.Cleanup()

	// CLI now asks for the same branch under a different id (demo). It must
	// reuse the registered worktree instead of failing "already checked out".
	cliWT, err := CreateWorktreeWithOptions(repo, dataDir, "demo", WorktreeOptions{Branch: "forge/demo"})
	if err != nil {
		t.Fatalf("branch-based reuse failed: %v", err)
	}
	if cliWT == nil || !samePathForTest(cliWT.Path, tuiWT.Path) {
		t.Fatalf("expected reuse of %s, got %+v", tuiWT.Path, cliWT)
	}
	if cliWT.Branch != "forge/demo" {
		t.Fatalf("unexpected branch: %q", cliWT.Branch)
	}
}

func TestMergeGateUsesRootVerifyConfig(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, ".gitignore"), ".forge/merge-verify\n")
	writeFile(t, filepath.Join(repo, "hello.txt"), "hello\n")
	// The gate config is intentionally gitignored and fails; the worktree never
	// receives it, so only root resolution can make the gate fail.
	writeFile(t, filepath.Join(repo, ".forge", "merge-verify"), "git rev-parse --verify refs/heads/gate-must-fail\n")
	commitAll(t, repo, "init")

	wt, err := CreateWorktree(repo, dataDir, "coder-rootcfg")
	if err != nil || wt == nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	defer wt.Cleanup()
	writeFile(t, filepath.Join(wt.Path, "hello.txt"), "branch change\n")

	err = MergeGate(context.Background(), wt, GateOptions{})
	if err == nil {
		t.Fatalf("expected root merge-verify config to block the merge")
	}
	if !strings.Contains(err.Error(), "验证") {
		t.Fatalf("expected a verification failure, got: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(repo, "hello.txt"))
	if strings.TrimSpace(string(raw)) != "hello" {
		t.Fatalf("blocked gate mutated main: %q", string(raw))
	}
}

func TestMergeGateRejectsBranchGateConfigOverride(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "hello.txt"), "hello\n")
	writeFile(t, filepath.Join(repo, ".forge", "merge-verify"), "git rev-parse --verify refs/heads/root-gate-only\n")
	commitAll(t, repo, "init")

	wt, err := CreateWorktree(repo, dataDir, "coder-gate-override")
	if err != nil || wt == nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	defer wt.Cleanup()
	// A worker branch that weakens the gate config must never be merged.
	writeFile(t, filepath.Join(wt.Path, "hello.txt"), "branch change\n")
	writeFile(t, filepath.Join(wt.Path, ".forge", "merge-verify"), "true\n")

	err = MergeGate(context.Background(), wt, GateOptions{})
	if err == nil {
		t.Fatalf("expected a branch-modified gate config to be rejected")
	}
	if !strings.Contains(err.Error(), "merge-verify") {
		t.Fatalf("expected rejection mentioning merge-verify, got: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(repo, "hello.txt"))
	if strings.TrimSpace(string(raw)) != "hello" {
		t.Fatalf("rejected branch mutated main: %q", string(raw))
	}
}

func TestAutoGateOffLeavesNoMission(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "hello.txt"), "hello\n")
	commitAll(t, repo, "init")

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: repo, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	coord := &Coordinator{Cfg: cfg, Provider: synth.NewDemoProvider(), Board: NewBoard()}
	res, err := coord.DispatchSubagents(context.Background(), "", []SubagentTask{{
		Name: "coder-nogate",
		Role: "coder",
		Task: "实现一个小改动",
	}}, false)
	if err != nil || len(res) != 1 || res[0].Err != nil {
		t.Fatalf("DispatchSubagents failed: res=%+v err=%v", res, err)
	}
	if res[0].Branch == "" {
		t.Fatalf("expected a named branch even without AutoGate")
	}
	list, lerr := NewMissionStore(dataDir).List()
	if lerr != nil {
		t.Fatalf("List missions: %v", lerr)
	}
	if len(list) != 0 {
		t.Fatalf("AutoGate=off must not leave mission records, got %+v", list)
	}
	w, ok := coord.Board.WorkerByNameOrID("coder-nogate")
	if !ok {
		t.Fatalf("worker missing from board")
	}
	if w.WorktreePath != "" {
		t.Fatalf("released worktree path should be cleared from the board, got %q", w.WorktreePath)
	}
	entries, _ := os.ReadDir(filepath.Join(dataDir, "worktrees"))
	for _, e := range entries {
		if e.IsDir() {
			t.Fatalf("AutoGate=off left a stale worktree: %s", e.Name())
		}
	}
}

type fakeSteeringTool struct{ content string }

func (f fakeSteeringTool) Name() string                { return "fake" }
func (f fakeSteeringTool) Description() string         { return "fake tool" }
func (f fakeSteeringTool) Parameters() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (f fakeSteeringTool) Execute(context.Context, json.RawMessage) (*synth.ToolResult, error) {
	return &synth.ToolResult{Content: f.content}, nil
}

func TestWorktreeBranchCheckedOutAtMainRejected(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "hello.txt"), "hello\n")
	commitAll(t, repo, "init")

	// The primary checkout itself now owns forge/demo. It must never be handed
	// back as an isolated worktree.
	c := exec.Command("git", "checkout", "-b", "forge/demo")
	c.Dir = repo
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("git checkout -b: %v\n%s", err, string(out))
	}

	if got, err := registeredWorktreeByBranch(repo, "forge/demo"); err != nil || got != "" {
		t.Fatalf("registeredWorktreeByBranch must skip the primary checkout, got %q err=%v", got, err)
	}
	wt, err := CreateWorktreeWithOptions(repo, dataDir, "demo", WorktreeOptions{Branch: "forge/demo"})
	if err == nil || wt != nil {
		t.Fatalf("main checkout branch must fail safely, got wt=%+v err=%v", wt, err)
	}
	if !strings.Contains(err.Error(), "主 checkout") {
		t.Fatalf("expected an explicit primary-checkout error, got: %v", err)
	}
	list, lerr := ListWorktrees(repo)
	if lerr != nil || len(list) != 1 {
		t.Fatalf("no linked worktree should be registered: %+v err=%v", list, lerr)
	}
	if _, statErr := os.Stat(filepath.Join(dataDir, "worktrees", "demo")); statErr == nil {
		t.Fatalf("failed creation left a directory behind")
	}
}

func TestProtectedGateConfigCaseAlias(t *testing.T) {
	if !protectedGateConfigPath(ProtectedGateConfig) {
		t.Fatalf("exact protected config path must be protected")
	}
	if protectedGateConfigPath(".forge/other") {
		t.Fatalf("unrelated config must not be protected")
	}
	wantAlias := goruntime.GOOS == "windows" || goruntime.GOOS == "darwin"
	if got := protectedGateConfigPath(".FORGE/MERGE-VERIFY"); got != wantAlias {
		t.Fatalf("case alias protected=%v on %s, want %v", got, goruntime.GOOS, wantAlias)
	}
}

func TestGateCancellationFinalizesMission(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "hello.txt"), "hello\n")
	commitAll(t, repo, "init")

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: repo, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	coord := &Coordinator{Cfg: cfg, Board: NewBoard(), AutoGate: true}
	wt, err := CreateWorktree(repo, dataDir, "coder-cancelled")
	if err != nil || wt == nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	defer wt.Cleanup()
	writeFile(t, filepath.Join(wt.Path, "hello.txt"), "cancelled change\n")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := SubagentResult{
		ID:        "w-cancelled",
		Name:      "coder-cancelled",
		Role:      "coder",
		Branch:    wt.Branch,
		MissionID: missionID("team-cancel", "w-cancelled"),
		worktree:  wt,
	}
	res.ChangedFiles, res.PatchText = wt.CaptureChanges()
	results := []SubagentResult{res}
	coord.runReviewGate(ctx, "team-cancel", "cancel test", results)
	if results[0].Err == nil {
		t.Fatalf("expected cancellation to surface as a gate error")
	}
	rec, lerr := coord.missionStore().Load(res.MissionID)
	if lerr != nil || rec == nil {
		t.Fatalf("mission not persisted: %v", lerr)
	}
	if rec.Status != MissionFailed {
		t.Fatalf("cancelled gate left mission status %q, want %q", rec.Status, MissionFailed)
	}
	if rec.Status == MissionReviewing {
		t.Fatalf("mission must not stay in reviewing state")
	}
}

func TestSteeringToolDeliversToReadOnlyWorker(t *testing.T) {
	board := NewBoard()
	board.StartRun("t", "team", "goal")
	board.AddWorker(WorkerState{ID: "w-ro", Name: "explorer-1", Role: "explorer", ReadOnly: true, Status: StatusRunning})
	tools := wrapSteeringTools([]synth.Tool{fakeSteeringTool{content: "read result"}}, board, "w-ro")
	if len(tools) != 1 {
		t.Fatalf("expected wrapped tool")
	}
	if !board.Steer("explorer-1", "也检查 auth.go 的权限校验") {
		t.Fatalf("Steer should reach a running read-only worker")
	}
	res, err := tools[0].Execute(context.Background(), nil)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(res.Content, "read result") || !strings.Contains(res.Content, "<user-steering-instruction>") || !strings.Contains(res.Content, "auth.go") {
		t.Fatalf("steering not injected into read-only tool result: %q", res.Content)
	}
}

func TestBoardSteerRejectsTerminalWorker(t *testing.T) {
	board := NewBoard()
	board.StartRun("t", "team", "goal")
	board.AddWorker(WorkerState{ID: "w-done", Name: "coder-done", Role: "coder", Status: StatusCompleted})
	if board.Steer("coder-done", "late correction") {
		t.Fatalf("Steer must fail for a completed worker")
	}
	if msgs := board.DrainSteering("w-done"); len(msgs) != 0 {
		t.Fatalf("no steering should be queued for terminal workers, got %v", msgs)
	}
}

func TestReviewGateNormalizesUnknownVerdict(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "hello.txt"), "hello\n")
	commitAll(t, repo, "init")

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: repo, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	board := NewBoard()
	board.StartRun("team-verdict", "team", "goal")

	calls := 0
	var retryPrompt string
	coord := &Coordinator{
		Cfg:      cfg,
		Board:    board,
		AutoGate: true,
		Gate:     GateOptions{VerifyCommands: []string{"git diff --check"}, Timeout: time.Minute},
		Reviewer: func(_ context.Context, prompt string) (string, error) {
			calls++
			if calls == 1 {
				return "CONFIDENCE: 0.95\n审查意见：改动最小且正确，没有发现阻塞问题。", nil
			}
			retryPrompt = prompt
			return "VERDICT: PASS", nil
		},
	}

	wt, err := CreateWorktree(repo, dataDir, "w-v-1")
	if err != nil || wt == nil {
		t.Fatalf("CreateWorktree failed: %v", err)
	}
	writeFile(t, filepath.Join(wt.Path, "hello.txt"), "normalized\n")
	board.AddWorker(WorkerState{ID: "w-v-1", Name: "coder-v", Role: "coder", Branch: wt.Branch, Task: "demo", Status: StatusRunning})
	res := SubagentResult{
		ID:           "w-v-1",
		Name:         "coder-v",
		Role:         "coder",
		Branch:       wt.Branch,
		WorktreePath: wt.Path,
		MissionID:    missionID("team-verdict", "w-v-1"),
		worktree:     wt,
	}
	res.ChangedFiles, res.PatchText = wt.CaptureChanges()
	results := []SubagentResult{res}
	coord.runReviewGate(context.Background(), "team-verdict", "goal", results)
	if results[0].Err != nil {
		t.Fatalf("expected normalized verdict to pass gate, got %v", results[0].Err)
	}
	if calls != 2 {
		t.Fatalf("expected reviewer + one verdict-normalizer call, got %d", calls)
	}
	if !strings.Contains(retryPrompt, "<review-output>") || !strings.Contains(retryPrompt, "VERDICT: PASS") {
		t.Fatalf("verdict normalizer prompt missing review output / instruction:\n%s", retryPrompt)
	}
	if results[0].ReviewStatus != ReviewPassed || results[0].MergeStatus != MissionMerged {
		t.Fatalf("unexpected gate result: review=%q merge=%q", results[0].ReviewStatus, results[0].MergeStatus)
	}
	raw, _ := os.ReadFile(filepath.Join(repo, "hello.txt"))
	if strings.TrimSpace(string(raw)) != "normalized" {
		t.Fatalf("merge did not land: %q", string(raw))
	}

	// Still-unparseable output stays fail-safe (no merge).
	calls2 := 0
	coord.Reviewer = func(context.Context, string) (string, error) {
		calls2++
		return "感觉还行但说不清结论", nil
	}
	wt2, err := CreateWorktree(repo, dataDir, "w-v-2")
	if err != nil || wt2 == nil {
		t.Fatalf("CreateWorktree 2 failed: %v", err)
	}
	writeFile(t, filepath.Join(wt2.Path, "hello.txt"), "should-not-merge\n")
	board.AddWorker(WorkerState{ID: "w-v-2", Name: "coder-v2", Role: "coder", Branch: wt2.Branch, Task: "demo", Status: StatusRunning})
	res2 := SubagentResult{
		ID:           "w-v-2",
		Name:         "coder-v2",
		Role:         "coder",
		Branch:       wt2.Branch,
		WorktreePath: wt2.Path,
		MissionID:    missionID("team-verdict", "w-v-2"),
		worktree:     wt2,
	}
	res2.ChangedFiles, res2.PatchText = wt2.CaptureChanges()
	results2 := []SubagentResult{res2}
	coord.runReviewGate(context.Background(), "team-verdict", "goal", results2)
	if results2[0].Err == nil {
		t.Fatalf("expected unparseable verdict to block merge")
	}
	if calls2 != 2 {
		t.Fatalf("expected one normalizer retry for unknown verdict, got %d calls", calls2)
	}
	raw, _ = os.ReadFile(filepath.Join(repo, "hello.txt"))
	if strings.TrimSpace(string(raw)) != "normalized" {
		t.Fatalf("unknown verdict must not modify main: %q", string(raw))
	}
}

func TestReviewGateNeverNormalizesBlockingReview(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "hello.txt"), "hello\n")
	commitAll(t, repo, "init")

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: repo, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	board := NewBoard()
	board.StartRun("team-block", "team", "goal")

	run := func(name, reviewOut, normalizerOut string) (calls int, res SubagentResult) {
		t.Helper()
		calls = 0
		coord := &Coordinator{
			Cfg: cfg, Board: board, AutoGate: true,
			Gate: GateOptions{VerifyCommands: []string{"git diff --check"}, Timeout: time.Minute},
			Reviewer: func(context.Context, string) (string, error) {
				calls++
				if calls == 1 {
					return reviewOut, nil
				}
				return normalizerOut, nil
			},
		}
		wt, err := CreateWorktree(repo, dataDir, name)
		if err != nil || wt == nil {
			t.Fatalf("CreateWorktree %s: %v", name, err)
		}
		writeFile(t, filepath.Join(wt.Path, "hello.txt"), name+"\n")
		board.AddWorker(WorkerState{ID: name, Name: name, Role: "coder", Branch: wt.Branch, Task: "demo", Status: StatusRunning})
		results := []SubagentResult{{
			ID: name, Name: name, Role: "coder", Branch: wt.Branch, WorktreePath: wt.Path,
			MissionID: missionID("team-block", name), worktree: wt,
		}}
		results[0].ChangedFiles, results[0].PatchText = wt.CaptureChanges()
		coord.runReviewGate(context.Background(), "team-block", "goal", results)
		_ = wt.CleanupWorktree(true)
		return calls, results[0]
	}

	// A review with P0 findings but no verdict line must block without asking
	// the normalizer at all.
	calls, res := run("w-block-p0", "P0: 存在数据丢失风险，缺少回归测试。", "VERDICT: PASS")
	if calls != 1 {
		t.Fatalf("normalizer must not run for blocking review, calls=%d", calls)
	}
	if res.Err == nil || res.ReviewStatus == ReviewPassed {
		t.Fatalf("blocking review without verdict must stay blocked: review=%q err=%v", res.ReviewStatus, res.Err)
	}

	// A normalizer answer that is not a strict single line is rejected.
	calls, res = run("w-block-loose", "审查意见：实现简洁清晰，无阻塞问题，可以合并。", "VERDICT: PASS\n理由：看起来没问题")
	if calls != 2 {
		t.Fatalf("expected one normalizer call, got %d", calls)
	}
	if res.Err == nil || res.ReviewStatus == ReviewPassed {
		t.Fatalf("loose normalizer answer must not pass: review=%q err=%v", res.ReviewStatus, res.Err)
	}
	raw, _ := os.ReadFile(filepath.Join(repo, "hello.txt"))
	if strings.TrimSpace(string(raw)) != "hello" {
		t.Fatalf("blocked branch mutated main: %q", string(raw))
	}
}
