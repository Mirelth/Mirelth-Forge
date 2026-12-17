package main

import (
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestVerifyFlagParsing(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--verify", "off"}, config.VerifyOff},
		{[]string{"--verify", "auto"}, config.VerifyAuto},
		{[]string{"--verify", "always"}, config.VerifyAlways},
		{[]string{"--verify=always"}, config.VerifyAlways},
		{[]string{"run", "--verify", "Always", "fix bug"}, config.VerifyAlways},
	} {
		opts, code, done := parseFlags(tc.args)
		if done || code != 0 {
			t.Fatalf("parseFlags(%v) = done %v code %d", tc.args, done, code)
		}
		if opts.ov.AutoVerify != tc.want {
			t.Fatalf("parseFlags(%v) AutoVerify = %q, want %q", tc.args, opts.ov.AutoVerify, tc.want)
		}
	}
	for _, bad := range [][]string{
		{"--verify", "bogus"},
		{"--verify"},
		{"--verify="},
	} {
		if _, code, done := parseFlags(bad); !done || code == 0 {
			t.Fatalf("parseFlags(%v) = done %v code %d, want usage error", bad, done, code)
		}
	}
}

func TestVerifyFlagResolvesIntoConfig(t *testing.T) {
	t.Setenv("FORGE_VERIFY", "")
	t.Setenv("FORGE_AUTO_VERIFY", "")
	t.Setenv("FORGE_TOOL_PROFILE", "")
	dir := t.TempDir()
	load := func(args []string) config.Config {
		opts, code, done := parseFlags(args)
		if done || code != 0 {
			t.Fatalf("parseFlags(%v) = done %v code %d", args, done, code)
		}
		opts.ov.Provider = "demo"
		opts.ov.Cwd = dir
		opts.ov.DataDir = dir
		opts.ov.Yes = true
		return config.Load(opts.ov)
	}
	if cfg := load([]string{"-p", "hi"}); cfg.AutoVerify != config.VerifyAuto {
		t.Fatalf("default AutoVerify = %q, want auto", cfg.AutoVerify)
	}
	if cfg := load([]string{"--verify", "always", "-p", "hi"}); cfg.AutoVerify != config.VerifyAlways {
		t.Fatalf("--verify always AutoVerify = %q", cfg.AutoVerify)
	}
	if cfg := load([]string{"--verify", "off", "-p", "hi"}); cfg.AutoVerify != config.VerifyOff {
		t.Fatalf("--verify off AutoVerify = %q", cfg.AutoVerify)
	}
}
