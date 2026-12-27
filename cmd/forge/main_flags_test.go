package main

import (
	"strings"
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
	if cfg := load(opts); cfg.ToolProfile != config.ToolProfileFull || !cfg.DeferTools {
		t.Fatalf("interactive default: profile=%q defer=%v, want full/true", cfg.ToolProfile, cfg.DeferTools)
	}

	opts, _, _ = parseFlags([]string{"--no-defer-tools", "hello"})
	if cfg := load(opts); cfg.DeferTools {
		t.Fatalf("--no-defer-tools must disable DeferTools, got true")
	}

	opts, _, _ = parseFlags([]string{"--tool-profile", "full", "-p", "hi"})
	if cfg := load(opts); cfg.ToolProfile != config.ToolProfileFull || !cfg.DeferTools {
		t.Fatalf("explicit full with -p: profile=%q defer=%v, want full/true", cfg.ToolProfile, cfg.DeferTools)
	}

	t.Setenv("FORGE_TOOL_PROFILE", "coding")
	opts, _, _ = parseFlags([]string{"-p", "hi"})
	if cfg := load(opts); cfg.ToolProfile != config.ToolProfileCoding {
		t.Fatalf("env profile with -p = %q, want coding", cfg.ToolProfile)
	}
}

func TestParseBrowserAllowLoopbackFlag(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FORGE_BROWSER", "")
	t.Setenv("FORGE_BROWSER_ALLOW_LOOPBACK", "")
	opts, code, done := parseFlags([]string{"--browser", "--browser-allow-loopback", "hi"})
	if done || code != 0 {
		t.Fatalf("parseFlags returned done=%v code=%d", done, code)
	}
	if !opts.ov.BrowserUse || !opts.ov.BrowserAllowLoopback {
		t.Fatalf("flags not recorded: browser=%v loopback=%v", opts.ov.BrowserUse, opts.ov.BrowserAllowLoopback)
	}
	opts.ov.Provider = "demo"
	opts.ov.Cwd = dir
	opts.ov.DataDir = dir
	opts.ov.Yes = true
	cfg := config.Load(opts.ov)
	if !cfg.BrowserUse || !cfg.BrowserAllowLoopback {
		t.Fatalf("config = browserUse:%v allowLoopback:%v, want both true", cfg.BrowserUse, cfg.BrowserAllowLoopback)
	}
	opts2, code2, done2 := parseFlags([]string{"hi"})
	if done2 || code2 != 0 {
		t.Fatalf("parseFlags plain returned done=%v code=%d", done2, code2)
	}
	if opts2.ov.BrowserAllowLoopback {
		t.Fatal("--browser-allow-loopback should default off")
	}
	if !strings.Contains(helpText, "--browser-allow-loopback") {
		t.Fatal("help text missing --browser-allow-loopback")
	}
}

func TestRenderHelpTextBilingual(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FORGE_LANG", "en")
	en := renderHelpText(dir)
	if !strings.Contains(en, "Usage:") || !strings.Contains(en, "minimal") {
		t.Fatalf("expected English help mentioning minimal, got:\n%s", en)
	}
	t.Setenv("FORGE_LANG", "zh")
	zh := renderHelpText(dir)
	if !strings.Contains(zh, "用法：") || !strings.Contains(zh, "minimal") {
		t.Fatalf("expected Chinese help mentioning minimal, got:\n%s", zh)
	}
}

func TestParseSurfaceFlag(t *testing.T) {
	t.Setenv("FORGE_TERN_SURFACE", "")
	opts, code, done := parseFlags([]string{"--surface"})
	if done || code != 0 {
		t.Fatalf("parseFlags(--surface) = done %v code %d, want accepted", done, code)
	}
	if !opts.surface {
		t.Fatal("--surface not recorded in options")
	}
	// Unknown flags must still fail with a usage error.
	if _, code, done := parseFlags([]string{"--nope"}); !done || code != 1 {
		t.Fatalf("parseFlags(--nope) = done %v code %d, want usage error", done, code)
	}
}

func TestSurfaceEnabled(t *testing.T) {
	cases := []struct {
		name string
		args []string
		env  string
		want bool
	}{
		{"default interactive uses TSP", nil, "", true},
		{"no-surface disables", []string{"--no-surface"}, "", false},
		{"explicit surface with default", []string{"--surface"}, "", true},
		{"surface wins over no-surface", []string{"--no-surface", "--surface"}, "", true},
		{"env enables", nil, "1", true},
		{"env wins over no-surface", []string{"--no-surface"}, "1", true},
		{"env 0 falls back to default", nil, "0", true},
		{"env 0 with no-surface", []string{"--no-surface"}, "0", false},
		{"env padded 1", nil, " 1 ", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FORGE_TERN_SURFACE", tc.env)
			opts, code, done := parseFlags(tc.args)
			if done || code != 0 {
				t.Fatalf("parseFlags(%v) = done %v code %d", tc.args, done, code)
			}
			if got := surfaceEnabled(opts); got != tc.want {
				t.Fatalf("surfaceEnabled(args=%v env=%q) = %v, want %v", tc.args, tc.env, got, tc.want)
			}
		})
	}
}
