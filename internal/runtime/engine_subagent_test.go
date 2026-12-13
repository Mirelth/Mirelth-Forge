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

func runGitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return string(out)
}

// TestRunTeamIsolatesWriterBranchAndCleansUp verifies the engine-level team
// workflow: writers run on a named forge/<id> branch and a writer that produces
// no changes leaves neither a dirty main workspace nor a stale worktree.
func TestRunTeamIsolatesWriterBranchAndCleansUp(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	ctx := context.Background()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitT(t, repo, "init")
	runGitT(t, repo, "config", "user.email", "test@forge.local")
	runGitT(t, repo, "config", "user.name", "Forge Test")
	runGitT(t, repo, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(repo, "hello.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitT(t, repo, "add", "-A")
	runGitT(t, repo, "commit", "-m", "init")

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: repo, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	cfg.AutoMemory = false
	eng, err := NewEngine(ctx, cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	report, err := eng.RunTeam(ctx, "评估缓存架构")
	if err != nil {
		t.Fatalf("RunTeam: %v", err)
	}
	if !strings.Contains(report, "coder-1") {
		t.Fatalf("expected coder-1 in report:\n%s", report)
	}

	coder, ok := eng.TeamBoard.WorkerByNameOrID("coder-1")
	if !ok {
		t.Fatalf("coder-1 missing from board: %+v", eng.TeamBoard.Snapshot())
	}
	if coder.Branch == "" || !strings.HasPrefix(coder.Branch, "forge/") {
		t.Fatalf("writer should run on a named forge branch, got %q", coder.Branch)
	}
	if coder.MissionState != "no-changes" {
		t.Fatalf("expected no-changes mission for an idle demo coder, got %q", coder.MissionState)
	}

	entries, rerr := os.ReadDir(filepath.Join(dataDir, "worktrees"))
	if rerr == nil {
		for _, e := range entries {
			if e.IsDir() {
				t.Fatalf("stale worktree left behind: %s", e.Name())
			}
		}
	}
	if status := runGitT(t, repo, "status", "--porcelain", "--untracked-files=no"); strings.TrimSpace(status) != "" {
		t.Fatalf("main workspace was mutated: %s", status)
	}
	if out := runGitT(t, repo, "rev-parse", "--verify", "refs/heads/"+coder.Branch); strings.TrimSpace(out) == "" {
		t.Fatalf("named branch %s should survive worktree cleanup", coder.Branch)
	}
}
