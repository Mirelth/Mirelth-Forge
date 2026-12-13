package main

import (
	"os"
	"path/filepath"
	"testing"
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
