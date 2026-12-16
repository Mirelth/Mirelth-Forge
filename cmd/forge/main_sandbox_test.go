package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
)

func TestParseNoSandboxFlag(t *testing.T) {
	opts, code, done := parseFlags([]string{"--no-sandbox", "run", "hello"})
	if done || code != 0 {
		t.Fatalf("parseFlags failed: done=%v code=%d", done, code)
	}
	if !opts.ov.NoSandbox {
		t.Fatalf("--no-sandbox should set Overrides.NoSandbox")
	}
	if len(opts.positional) != 2 || opts.positional[0] != "run" || opts.positional[1] != "hello" {
		t.Fatalf("--no-sandbox must not consume positional args: %v", opts.positional)
	}

	opts, code, done = parseFlags([]string{"--provider", "demo", "--no-sandbox", "-w", "demo"})
	if done || code != 0 || !opts.ov.NoSandbox || !opts.worktree || opts.ov.Provider != "demo" {
		t.Fatalf("unexpected combined parse: done=%v code=%d opts=%+v", done, code, opts)
	}

	opts, _, _ = parseFlags([]string{"--provider", "demo"})
	if opts.ov.NoSandbox {
		t.Fatalf("NoSandbox should default to false")
	}
}

func TestHelpTextMentionsNoSandboxAndDefaults(t *testing.T) {
	for _, want := range []string{
		"--no-sandbox",
		"FORGE_SANDBOX=0",
		"sandbox:false",
		"默认 128",
	} {
		if !strings.Contains(helpText, want) {
			t.Fatalf("helpText missing %q", want)
		}
	}
}

func TestMaybeWarnContainerSandbox(t *testing.T) {
	inContainer := security.ContainerInfo{InContainer: true, Runtime: security.ContainerDocker, Evidence: "/.dockerenv"}
	cases := []struct {
		name     string
		opts     cliOptions
		env      string
		cfg      *config.Config
		info     security.ContainerInfo
		wantWarn bool
	}{
		{
			name:     "container with sandbox enabled warns",
			env:      "",
			cfg:      &config.Config{Sandbox: true},
			info:     inContainer,
			wantWarn: true,
		},
		{
			name:     "env FORGE_SANDBOX=1 still warns",
			env:      "1",
			cfg:      &config.Config{Sandbox: true},
			info:     inContainer,
			wantWarn: true,
		},
		{
			name:     "explicit --no-sandbox suppresses warning",
			opts:     cliOptions{ov: config.Overrides{NoSandbox: true}},
			cfg:      &config.Config{Sandbox: true},
			info:     inContainer,
			wantWarn: false,
		},
		{
			name:     "FORGE_SANDBOX=0 suppresses warning",
			env:      "0",
			cfg:      &config.Config{Sandbox: true},
			info:     inContainer,
			wantWarn: false,
		},
		{
			name:     "FORGE_SANDBOX=off suppresses warning",
			env:      " OFF ",
			cfg:      &config.Config{Sandbox: true},
			info:     inContainer,
			wantWarn: false,
		},
		{
			name:     "sandbox disabled by config.json does not warn",
			cfg:      &config.Config{Sandbox: false},
			info:     inContainer,
			wantWarn: false,
		},
		{
			name:     "non-container host does not warn",
			cfg:      &config.Config{Sandbox: true},
			info:     security.ContainerInfo{},
			wantWarn: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FORGE_SANDBOX", tc.env)
			var buf bytes.Buffer
			got := maybeWarnContainerSandbox(&buf, tc.opts, tc.cfg, tc.info)
			if got != tc.wantWarn {
				t.Fatalf("maybeWarnContainerSandbox = %v, want %v", got, tc.wantWarn)
			}
			if !tc.wantWarn {
				if buf.Len() != 0 {
					t.Fatalf("expected no warning output, got %q", buf.String())
				}
				return
			}
			out := buf.String()
			if strings.Count(out, "\n") != 1 {
				t.Fatalf("warning should be written once as a single line, got %q", out)
			}
			for _, want := range []string{"Docker", "--no-sandbox", "FORGE_SANDBOX=0", "sandbox:false"} {
				if !strings.Contains(out, want) {
					t.Fatalf("warning missing %q: %s", want, out)
				}
			}
		})
	}
}
