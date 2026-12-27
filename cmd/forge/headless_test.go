package main

import (
	"os"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

func TestP13HeadlessModeForPrintAndServeModes(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want bool
	}{
		{"short print", []string{"-p", "hello"}, true},
		{"long print", []string{"--print", "hello"}, true},
		{"run subcommand", []string{"run", "hello"}, true},
		{"rpc server", []string{"--rpc"}, true},
		{"acp server", []string{"--acp"}, true},
		{"agui server", []string{"--serve-agui", "127.0.0.1:8090"}, true},
		{"eval mode", []string{"--eval"}, true},
		{"mcp stdio", []string{"mcp", "serve"}, true},
		{"interactive tui", []string{}, false},
		{"line repl", []string{"--no-tui"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts, _, done := parseFlags(tc.args)
			if done {
				t.Fatalf("parseFlags(%v) unexpectedly finished", tc.args)
			}
			if got := cliHeadlessMode(opts); got != tc.want {
				t.Fatalf("cliHeadlessMode(%v) = %v, want %v", tc.args, got, tc.want)
			}
		})
	}
}

func TestP13MarkHeadlessModeSetsMarkerForHeadlessOnly(t *testing.T) {
	t.Run("print mode sets marker", func(t *testing.T) {
		t.Setenv(tools.HeadlessModeEnv, "")
		markHeadlessMode(cliOptions{printMode: true})
		if got := os.Getenv(tools.HeadlessModeEnv); got != "1" {
			t.Fatalf("%s = %q, want 1", tools.HeadlessModeEnv, got)
		}
	})
	t.Run("serve mode sets marker", func(t *testing.T) {
		t.Setenv(tools.HeadlessModeEnv, "")
		markHeadlessMode(cliOptions{serveAGUI: "127.0.0.1:8090"})
		if got := os.Getenv(tools.HeadlessModeEnv); got != "1" {
			t.Fatalf("%s = %q, want 1", tools.HeadlessModeEnv, got)
		}
	})
	t.Run("explicit off preserved", func(t *testing.T) {
		t.Setenv(tools.HeadlessModeEnv, "0")
		markHeadlessMode(cliOptions{printMode: true})
		if got := os.Getenv(tools.HeadlessModeEnv); got != "0" {
			t.Fatalf("%s = %q, want 0", tools.HeadlessModeEnv, got)
		}
	})
	t.Run("interactive leaves marker unset", func(t *testing.T) {
		t.Setenv(tools.HeadlessModeEnv, "")
		markHeadlessMode(cliOptions{noTUI: true})
		if got := os.Getenv(tools.HeadlessModeEnv); got != "" {
			t.Fatalf("%s = %q, want empty", tools.HeadlessModeEnv, got)
		}
	})
}
