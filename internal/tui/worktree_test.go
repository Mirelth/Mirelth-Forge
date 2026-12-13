package tui

import (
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
	foundBranch, foundNew := false, false
	for _, item := range p.Items {
		if item.ID == wt.Path || strings.Contains(item.Label, "forge/tui-panel") {
			foundBranch = true
		}
		if item.ID == "__new__" {
			foundNew = true
		}
	}
	if !foundBranch || !foundNew {
		t.Fatalf("picker missing worktree/new entries: %+v", p.Items)
	}

	m := NewModel(80, 24)
	if requestQuit(eng, m) {
		t.Fatalf("requestQuit should prompt before quitting inside a worktree")
	}
	if m.Picker == nil || m.Picker.Kind != "exit_worktree" || len(m.Picker.Items) != 3 {
		t.Fatalf("unexpected exit prompt: %+v", m.Picker)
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
