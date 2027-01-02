package runtime

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func initBestOfNGitRepo(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module bonfixture\n\ngo 1.21\n")
	write("verify.go", `package main

import (
	"os"
	"strings"
)

func main() {
	raw, err := os.ReadFile("impl.txt")
	if err != nil || !strings.Contains(string(raw), "good") {
		os.Exit(1)
	}
}
`)
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	run("add", "-A")
	run("commit", "-m", "init")
	return root
}

func bestOfNRunnerForTest(t *testing.T) func(context.Context, config.Config, string, []string) (*TurnOutput, error) {
	t.Helper()
	return func(_ context.Context, cfg config.Config, _ string, _ []string) (*TurnOutput, error) {
		base := filepath.Base(cfg.Cwd)
		content := "bad\n"
		switch base {
		case "cand-0":
			content = "bad\n"
		case "cand-1":
			content = "good\n"
		case "cand-2":
			content = "good\nextra line 1\nextra line 2\n"
		}
		if err := os.WriteFile(filepath.Join(cfg.Cwd, "impl.txt"), []byte(content), 0o644); err != nil {
			return nil, err
		}
		return &TurnOutput{Answer: "answer from " + base}, nil
	}
}

func TestBestOfNFiltersVerifiesReranksMinimalChangeAndApplies(t *testing.T) {
	root := initBestOfNGitRepo(t)
	dataDir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: root, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	res, err := RunBestOfNOptions(context.Background(), cfg, "implement", nil, BestOfNOptions{
		Count:          3,
		VerifyCommands: []string{"go run verify.go"},
		Runner:         bestOfNRunnerForTest(t),
	})
	if err != nil {
		t.Fatalf("RunBestOfNOptions: %v", err)
	}
	if len(res.Candidates) != 3 {
		t.Fatalf("candidates = %d, want 3", len(res.Candidates))
	}
	if res.Candidates[0].Passed {
		t.Fatalf("cand-0 should fail verification: %+v", res.Candidates[0])
	}
	if !res.Candidates[1].Passed || !res.Candidates[2].Passed {
		t.Fatalf("candidates 1/2 should pass: %+v / %+v", res.Candidates[1], res.Candidates[2])
	}
	if res.Selected != 1 {
		t.Fatalf("selected = %d, want 1 (minimal diff)", res.Selected)
	}
	if !res.Applied {
		t.Fatal("selected candidate was not applied to main workspace")
	}
	raw, err := os.ReadFile(filepath.Join(root, "impl.txt"))
	if err != nil {
		t.Fatalf("impl.txt missing after apply: %v", err)
	}
	if got := strings.ReplaceAll(string(raw), "\r\n", "\n"); got != "good\n" {
		t.Fatalf("impl.txt = %q, want good\\n", string(raw))
	}
	// Worktrees/branches are cleaned up after selection.
	if _, err := os.Stat(res.Candidates[1].Path); err == nil {
		t.Fatalf("candidate worktree should be cleaned up: %s", res.Candidates[1].Path)
	}
}

func TestBestOfNNoPassingCandidateDoesNotApply(t *testing.T) {
	root := initBestOfNGitRepo(t)
	dataDir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: root, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	runner := func(_ context.Context, cfg config.Config, _ string, _ []string) (*TurnOutput, error) {
		return &TurnOutput{Answer: "no changes"}, nil
	}
	res, err := RunBestOfNOptions(context.Background(), cfg, "implement", nil, BestOfNOptions{
		Count:          2,
		VerifyCommands: []string{"go run verify.go"},
		Runner:         runner,
	})
	if err == nil {
		t.Fatal("expected error when no candidate passes verification")
	}
	if res == nil || res.Applied {
		t.Fatalf("result = %+v, want not applied", res)
	}
	if _, statErr := os.Stat(filepath.Join(root, "impl.txt")); statErr == nil {
		t.Fatal("impl.txt should not exist in main workspace")
	}
}

func TestBestOfNRequiresGitAndValidCount(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Yes: true})
	if _, err := RunBestOfNOptions(context.Background(), cfg, "x", nil, BestOfNOptions{Count: 1}); err == nil || !strings.Contains(err.Error(), "N >= 2") {
		t.Fatalf("count=1 err = %v", err)
	}
	if _, err := RunBestOfNOptions(context.Background(), cfg, "x", nil, BestOfNOptions{Count: 2}); err == nil || !strings.Contains(err.Error(), "git") {
		t.Fatalf("non-git err = %v", err)
	}
}
