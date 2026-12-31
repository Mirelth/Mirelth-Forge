package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestUXPolishSubcommandFlagsAndHelpers(t *testing.T) {
	// --older-than, --min-count, --note, --json must parse cleanly.
	opts, code, done := parseFlags([]string{"gc", "--older-than", "3d", "--json"})
	if done || code != 0 || opts.gcOlderThan != "3d" || !opts.importJSON {
		t.Fatalf("gc parse failed: opts=%+v code=%d done=%v", opts, code, done)
	}
	opts, code, done = parseFlags([]string{"permissions", "suggest", "--min-count", "5", "--json"})
	if done || code != 0 || opts.minCount != 5 || !opts.importJSON {
		t.Fatalf("permissions parse failed: opts=%+v code=%d done=%v", opts, code, done)
	}
	opts, code, done = parseFlags([]string{"digest", "rollback", "d1", "--note", "bad diff"})
	if done || code != 0 || opts.digestNote != "bad diff" {
		t.Fatalf("digest parse failed: opts=%+v code=%d done=%v", opts, code, done)
	}

	// -- end-of-flags separator passes literal dashed prompt through.
	opts, code, done = parseFlags([]string{"run", "--", "- fix header"})
	if done || code != 0 || len(opts.positional) != 2 || opts.positional[1] != "- fix header" {
		t.Fatalf("-- separator failed: pos=%v code=%d done=%v", opts.positional, code, done)
	}

	// Greedy optional-arg flags must not eat prompts with spaces or subcommands.
	opts, code, done = parseFlags([]string{"-w", "run", "hello"})
	if done || code != 0 || !opts.worktree || opts.worktreeName != "" || len(opts.positional) != 2 {
		t.Fatalf("-w greedy guard failed: wt=%v name=%q pos=%v", opts.worktree, opts.worktreeName, opts.positional)
	}
	opts, code, done = parseFlags([]string{"-w", "fix login bug"})
	if done || code != 0 || !opts.worktree || opts.worktreeName != "" || opts.positional[0] != "fix login bug" {
		t.Fatalf("-w space prompt guard failed: wt=%v name=%q pos=%v", opts.worktree, opts.worktreeName, opts.positional)
	}

	// Unknown flag suggestion and unknown provider suggestion.
	if got := suggestFlag("--modle"); got != "--model" {
		t.Fatalf("suggestFlag(--modle) = %q, want --model", got)
	}
	_, code, done = parseFlags([]string{"--provider", "claude"})
	if !done || code == 0 {
		t.Fatalf("expected unknown provider alias without --base-url to return usage error")
	}

	// Subcommand-specific help detection.
	if sub := findHelpSubcommand([]string{"permissions", "--help"}); sub != "permissions" {
		t.Fatalf("findHelpSubcommand = %q", sub)
	}
	if !strings.Contains(subcommandUsage("doctor"), "doctor") {
		t.Fatalf("unexpected doctor usage: %q", subcommandUsage("doctor"))
	}
}

func TestUXPolishEnvAutoDetectProvider(t *testing.T) {
	for _, k := range []string{
		"FORGE_PROVIDER", "FORGE_BASE_URL", "SYNTH_LLM_BASE_URL",
		"FORGE_API_KEY", "SYNTH_LLM_API_KEY", "OPENAI_API_KEY",
		"ANTHROPIC_API_KEY", "DEEPSEEK_API_KEY", "GEMINI_API_KEY",
		"DASHSCOPE_API_KEY", "ZHIPU_API_KEY", "OPENROUTER_API_KEY",
		"MISTRAL_API_KEY", "COHERE_API_KEY", "AZURE_OPENAI_API_KEY",
	} {
		t.Setenv(k, "")
	}
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-test")
	dir := t.TempDir()
	cfg := config.Load(config.Overrides{Cwd: dir, DataDir: filepath.Join(dir, "data")})
	if cfg.Provider != "anthropic" {
		t.Fatalf("expected auto-detected anthropic, got %q", cfg.Provider)
	}
	if cfg.APIKey != "sk-ant-test" {
		t.Fatalf("expected apiKey picked up, got %q", cfg.APIKey)
	}
	// Multiple provider keys should not guess.
	t.Setenv("DEEPSEEK_API_KEY", "sk-ds-test")
	cfg = config.Load(config.Overrides{Cwd: dir, DataDir: filepath.Join(dir, "data")})
	if cfg.Provider != "openai" {
		t.Fatalf("expected fallback openai when multiple keys set, got %q", cfg.Provider)
	}
	// `forge doctor` works without an API key or network.
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("DEEPSEEK_API_KEY", "")
	dataDir := filepath.Join(dir, "doctor-data")
	_ = os.MkdirAll(dataDir, 0o700)
	if rc := runDoctor(t.Context(), config.Load(config.Overrides{Provider: "demo", Cwd: dir, DataDir: dataDir})); rc != 0 {
		t.Fatalf("runDoctor rc = %d, want 0", rc)
	}
}
