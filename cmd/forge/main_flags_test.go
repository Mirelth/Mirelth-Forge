package main

import (
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestParseToolProfileFlag(t *testing.T) {
	t.Setenv("FORGE_TOOL_PROFILE", "")
	opts, code, done := parseFlags([]string{"--tool-profile", "desktop", "--tool-profile=full"})
	if done || code != 0 {
		t.Fatalf("parseFlags returned done=%v code=%d", done, code)
	}
	if opts.ov.ToolProfile != config.ToolProfileFull {
		t.Fatalf("ToolProfile = %q, want full", opts.ov.ToolProfile)
	}
	for _, bad := range [][]string{
		{"--tool-profile", "bogus"},
		{"--tool-profile"},
	} {
		if _, code, done := parseFlags(bad); !done || code == 0 {
			t.Fatalf("parseFlags(%v) = done %v code %d, want usage error", bad, done, code)
		}
	}
}

func TestPrintModeDefaultsToHeadlessProfile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FORGE_TOOL_PROFILE", "")
	t.Setenv("FORGE_DEFER_TOOLS", "")
	load := func(opts cliOptions) config.Config {
		opts.ov.Provider = "demo"
		opts.ov.Cwd = dir
		opts.ov.DataDir = dir
		opts.ov.Yes = true
		return config.Load(opts.ov)
	}

	for _, args := range [][]string{
		{"-p", "fix the bug"},
		{"--print", "fix the bug"},
		{"run", "fix the bug"},
	} {
		opts, code, done := parseFlags(args)
		if done || code != 0 {
			t.Fatalf("parseFlags(%v) = done %v code %d", args, done, code)
		}
		for _, envProfile := range []string{""} {
			t.Setenv("FORGE_TOOL_PROFILE", envProfile)
			cfg := load(opts)
			if cfg.ToolProfile != config.ToolProfileHeadless {
				t.Fatalf("%v profile = %q, want headless", args, cfg.ToolProfile)
			}
			if !cfg.DeferTools {
				t.Fatalf("%v should enable DeferTools", args)
			}
		}
	}

	opts, _, _ := parseFlags([]string{"hello"})
	if cfg := load(opts); cfg.ToolProfile != config.ToolProfileFull || cfg.DeferTools {
		t.Fatalf("interactive default: profile=%q defer=%v, want full/false", cfg.ToolProfile, cfg.DeferTools)
	}

	opts, _, _ = parseFlags([]string{"--tool-profile", "full", "-p", "hi"})
	if cfg := load(opts); cfg.ToolProfile != config.ToolProfileFull || cfg.DeferTools {
		t.Fatalf("explicit full with -p: profile=%q defer=%v", cfg.ToolProfile, cfg.DeferTools)
	}

	t.Setenv("FORGE_TOOL_PROFILE", "coding")
	opts, _, _ = parseFlags([]string{"-p", "hi"})
	if cfg := load(opts); cfg.ToolProfile != config.ToolProfileCoding {
		t.Fatalf("env profile with -p = %q, want coding", cfg.ToolProfile)
	}
}
