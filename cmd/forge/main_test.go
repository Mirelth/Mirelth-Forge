package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	forgeversion "github.com/Mirelth/Mirelth-Forge/internal/version"
)

func TestRunFlagsAndValidation(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want int
	}{
		{"help short", []string{"-h"}, 0},
		{"help long", []string{"--help"}, 0},
		{"version short", []string{"-v"}, 0},
		{"version long", []string{"--version"}, 0},
		{"unknown flag", []string{"--does-not-exist"}, 1},
		{"missing provider val", []string{"--provider"}, 1},
		{"invalid mode", []string{"--mode", "invalid"}, 1},
		{"invalid approval", []string{"--approval", "weird"}, 1},
		{"invalid thinking", []string{"--thinking", "ultra"}, 1},
		{"invalid context length", []string{"--context-length", "abc"}, 1},
		{"missing image val", []string{"--image"}, 1},
		{"missing agui val", []string{"--serve-agui"}, 1},
		{"bad cwd", []string{"--cwd", filepath.Join(t.TempDir(), "missing-dir"), "-p", "hi"}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := run(tc.args); got != tc.want {
				t.Fatalf("run(%v) = %d, want %d", tc.args, got, tc.want)
			}
		})
	}
}

func TestParseWorktreeFlags(t *testing.T) {
	opts, code, done := parseFlags([]string{"-w", "feature", "--worktree-base", "/tmp/wt-base", "run", "hello"})
	if done || code != 0 {
		t.Fatalf("parseFlags failed: done=%v code=%d", done, code)
	}
	if !opts.worktree || opts.worktreeName != "feature" || opts.worktreeBase != "/tmp/wt-base" {
		t.Fatalf("unexpected worktree options: %+v", opts)
	}
	if len(opts.positional) != 2 || opts.positional[0] != "run" || opts.positional[1] != "hello" {
		t.Fatalf("unexpected positional args: %v", opts.positional)
	}

	opts, _, _ = parseFlags([]string{"--worktree=spike", "--no-tui"})
	if !opts.worktree || opts.worktreeName != "spike" || !opts.noTUI {
		t.Fatalf("unexpected --worktree=name parse: %+v", opts)
	}

	opts, _, _ = parseFlags([]string{"-w", "--no-tui", "hi"})
	if !opts.worktree || opts.worktreeName != "" || len(opts.positional) != 1 {
		t.Fatalf("bare -w should not consume a flag as name: %+v", opts)
	}

	if _, code, done := parseFlags([]string{"--worktree-base"}); !done || code != 1 {
		t.Fatalf("missing --worktree-base value should be a usage error")
	}
}

func TestNormalizeWorktreeName(t *testing.T) {
	cases := map[string]string{
		"feature":       "feature",
		"forge/feature": "feature",
		"my feature":    "my-feature",
		"  ..  ":        "default",
		"":              "default",
	}
	for in, want := range cases {
		if got := normalizeWorktreeName(in); got != want {
			t.Fatalf("normalizeWorktreeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestApplyCLIWorktreeReusesExistingTUIBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	origWD, _ := os.Getwd()

	root := t.TempDir()
	// Register after t.TempDir so restoration runs before the temp tree is
	// removed (LIFO); Windows blocks deleting an open cwd.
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
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "hello.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-m", "init"}} {
		c := exec.Command("git", args...)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	// A worktree created by the old TUI id rule on branch forge/demo.
	existing, err := team.CreateWorktreeWithOptions(repo, dataDir, "tui-demo", team.WorktreeOptions{Branch: "forge/demo"})
	if err != nil || existing == nil {
		t.Fatalf("CreateWorktreeWithOptions: %v", err)
	}
	defer func() {
		_ = os.Chdir(repo)
		_ = existing.CleanupWorktree(false)
	}()

	cfg := &config.Config{Cwd: repo, DataDir: dataDir}
	wt, err := applyCLIWorktree(cfg, cliOptions{worktree: true, worktreeName: "demo"})
	if err != nil {
		t.Fatalf("applyCLIWorktree should reuse the registered forge/demo worktree: %v", err)
	}
	if !sameCleanPath(wt.Path, existing.Path) {
		t.Fatalf("CLI worktree = %q, want reused %q", wt.Path, existing.Path)
	}
	if !sameCleanPath(cfg.Cwd, wt.Path) {
		t.Fatalf("cfg.Cwd = %q, want %q", cfg.Cwd, wt.Path)
	}

	// Fresh names use the unified worktree id (no cli- prefix).
	fresh, err := applyCLIWorktree(cfg, cliOptions{worktree: true, worktreeName: "fresh"})
	if err != nil {
		t.Fatalf("applyCLIWorktree(fresh): %v", err)
	}
	defer func() {
		_ = os.Chdir(repo)
		_ = fresh.CleanupWorktree(false)
	}()
	if filepath.Base(fresh.Path) != "fresh" {
		t.Fatalf("unified worktree id should be the name, got path %q", fresh.Path)
	}
	if strings.Contains(filepath.Base(fresh.Path), "cli-") {
		t.Fatalf("legacy cli- prefix still present: %q", fresh.Path)
	}
}

func sameCleanPath(a, b string) bool {
	aa, aerr := filepath.Abs(a)
	bb, berr := filepath.Abs(b)
	if aerr != nil || berr != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	if st1, err1 := os.Stat(aa); err1 == nil {
		if st2, err2 := os.Stat(bb); err2 == nil {
			return os.SameFile(st1, st2)
		}
	}
	if ra, rerr := filepath.EvalSymlinks(aa); rerr == nil {
		aa = ra
	}
	if rb, rerr := filepath.EvalSymlinks(bb); rerr == nil {
		bb = rb
	}
	return strings.EqualFold(filepath.Clean(aa), filepath.Clean(bb))
}

func TestRunDemoPrintAndSelftest(t *testing.T) {
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	// Register Chdir restoration AFTER t.TempDir() so LIFO cleanup leaves
	// the temp directory before testing.T removes it on Windows.
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	work := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	_ = os.MkdirAll(work, 0o755)
	_ = os.MkdirAll(home, 0o755)
	t.Setenv("FORGE_HOME", home)

	if code := run([]string{"--cwd", work, "--provider", "demo", "-y", "-p", "hello"}); code != 0 {
		t.Fatalf("demo -p exited with %d", code)
	}
	if code := run([]string{"--cwd", work, "--provider=demo", "--mode=plan", "--approval=writes", "run", "inspect"}); code != 0 {
		t.Fatalf("demo run exited with %d", code)
	}
	if code := run([]string{"--selftest"}); code != 0 {
		t.Fatalf("--selftest exited with %d", code)
	}

	// --debug-log writes internal slog diagnostics to file and a demo-solvable
	// --eval case produces valid JSON without requiring a real provider.
	logPath := filepath.Join(root, "debug.log")
	evalPath := filepath.Join(root, "eval.json")
	if code := run([]string{"--cwd", work, "--provider", "demo", "--debug-log", logPath, "--eval", "--eval-suite", "smoke", "--eval-case", "read-and-explain", "--eval-json", evalPath}); code != 0 {
		t.Fatalf("--eval smoke --eval-case read-and-explain exited with %d", code)
	}
	if raw, err := os.ReadFile(evalPath); err != nil || len(raw) == 0 {
		t.Fatalf("expected eval JSON output at %s, err=%v", evalPath, err)
	}
	if _, err := os.Stat(logPath); err != nil {
		t.Fatalf("expected debug log file at %s: %v", logPath, err)
	}
	if code := run([]string{"--cwd", work, "--provider", "demo", "--eval", "--eval-suite", "nonexistent"}); code != 1 {
		t.Fatalf("expected exit 1 for unknown eval suite, got %d", code)
	}
	if code := run([]string{"--debug-log"}); code != 1 {
		t.Fatalf("expected exit 1 for missing --debug-log arg, got %d", code)
	}
}

func TestVersionMatchesInternalDefault(t *testing.T) {
	if version != forgeversion.Default {
		t.Fatalf("cmd/forge version = %q, internal/version.Default = %q", version, forgeversion.Default)
	}
	if got := forgeversion.Get(); got != version {
		t.Fatalf("internal/version.Get() = %q, want %q", got, version)
	}
}
