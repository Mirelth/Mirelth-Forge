package tui

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
)

func TestWorktreePickerAndExitPrompt(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init"},
		{"config", "user.email", "test@forge.local"},
		{"config", "user.name", "Forge Test"},
		{"config", "commit.gpgsign", "false"},
	} {
		c := exec.Command("git", args...)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "hello.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-m", "init"}} {
		c := exec.Command("git", args...)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}

	wt, err := team.CreateWorktree(repo, dataDir, "tui-panel")
	if err != nil || wt == nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	defer wt.Cleanup()

	eng := &runtime.Engine{Cfg: config.Config{Cwd: wt.Path, DataDir: dataDir}}
	info, ok := currentWorktree(eng)
	if !ok || info.Branch != "forge/tui-panel" {
		t.Fatalf("currentWorktree = %+v ok=%v", info, ok)
	}
	p := buildWorktreePicker(eng)
	if p.Kind != "worktree" || len(p.Items) == 0 {
		t.Fatalf("unexpected picker: %+v", p)
	}
	foundBranch, foundNew, foundMain := false, false, false
	for _, item := range p.Items {
		if item.ID == wt.Path || strings.Contains(item.Label, "forge/tui-panel") {
			foundBranch = true
		}
		if item.ID == "__new__" {
			foundNew = true
		}
		if samePath(item.ID, repo) && strings.Contains(item.Label, "主 checkout") {
			foundMain = true
		}
	}
	if !foundBranch || !foundNew || !foundMain {
		t.Fatalf("picker missing worktree/new/main entries: %+v", p.Items)
	}
	listed := renderWorktreeList(eng)
	realRepo := repo
	if r, rerr := filepath.EvalSymlinks(repo); rerr == nil {
		realRepo = r
	}
	if !strings.Contains(listed, "主 checkout") || (!strings.Contains(listed, repo) && !strings.Contains(listed, realRepo)) {
		t.Fatalf("worktree list should include the main checkout:\n%s", listed)
	}

	m := NewModel(80, 24)
	if requestQuit(eng, m) {
		t.Fatalf("requestQuit should prompt before quitting inside a worktree")
	}
	if m.Picker == nil || m.Picker.Kind != "exit_worktree" || len(m.Picker.Items) != 3 {
		t.Fatalf("unexpected exit prompt: %+v", m.Picker)
	}
}

func TestSwitchBackToMainCheckout(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	origWD, _ := os.Getwd()

	root := t.TempDir()
	// Register the chdir restoration after t.TempDir so it runs before the
	// temp tree is removed (LIFO), including on Windows where an open cwd
	// blocks deletion.
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init"},
		{"config", "user.email", "test@forge.local"},
		{"config", "user.name", "Forge Test"},
		{"config", "commit.gpgsign", "false"},
	} {
		c := exec.Command("git", args...)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "hello.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-m", "init"}} {
		c := exec.Command("git", args...)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	wt, err := team.CreateWorktree(repo, dataDir, "panel-switch")
	if err != nil || wt == nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	defer wt.Cleanup()

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: wt.Path, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	cfg.AutoMemory = false
	eng, err := runtime.NewEngine(context.Background(), cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	if err := switchActiveWorktree(eng, repo); err != nil {
		t.Fatalf("switch back to main checkout failed: %v", err)
	}
	if !samePath(eng.Cfg.Cwd, repo) {
		t.Fatalf("engine cwd = %q, want main checkout %q", eng.Cfg.Cwd, repo)
	}
	if wd, err := os.Getwd(); err != nil || !samePath(wd, repo) {
		t.Fatalf("process cwd = %q err=%v, want %q", wd, err, repo)
	}
}

func TestSanitizeTUIWorktreeName(t *testing.T) {
	cases := map[string]string{
		"feature":       "feature",
		"forge/feature": "feature",
		"my feature":    "my-feature",
		"":              "default",
	}
	for in, want := range cases {
		if got := sanitizeTUIWorktreeName(in); got != want {
			t.Fatalf("sanitizeTUIWorktreeName(%q) = %q, want %q", in, got, want)
		}
	}
}
