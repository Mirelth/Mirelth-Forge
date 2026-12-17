package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/telemetry"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	"github.com/Mirelth/Mirelth-Forge/internal/tui"
)

// markHeadlessMode flags non-interactive CLI modes so tools default to
// headless behavior even when stdin is attached to a terminal.
func markHeadlessMode(opts cliOptions) {
	if cliHeadlessMode(opts) {
		tools.MarkHeadlessMode()
	}
}

// cliHeadlessMode reports whether the selected CLI mode is non-interactive
// regardless of stdin: print/run one-shots, eval, MCP stdio, and RPC/ACP/AGUI
// servers.
func cliHeadlessMode(opts cliOptions) bool {
	if opts.printMode || opts.rpcMode || opts.acpMode || opts.serveAGUI != "" || opts.evalMode {
		return true
	}
	if len(opts.positional) > 0 {
		switch opts.positional[0] {
		case "run", "mcp":
			return true
		}
	}
	return false
}

// runPrompt implements the default (non-headless) modes: `forge run`, one-shot
// print mode, line-mode REPL, and the full-screen TUI.
func runPrompt(ctx context.Context, cfg config.Config, opts cliOptions) int {
	positional := opts.positional
	printMode := opts.printMode
	if len(positional) > 0 && positional[0] == "run" {
		positional = positional[1:]
		printMode = true
	}
	prompt := strings.TrimSpace(strings.Join(positional, " "))

	stat, _ := os.Stdin.Stat()
	isTTY := stat != nil && (stat.Mode()&os.ModeCharDevice) != 0

	// First-run opt-in question for the local-only telemetry counters. It is
	// only shown on an interactive terminal with no initial prompt, and the
	// answer is persisted either way so it is never asked twice.
	if isTTY && !printMode && prompt == "" && cfg.DataDir != "" {
		telemetry.AskFirstRun(os.Stdin, os.Stdout, cfg.DataDir)
	}

	if printMode || !isTTY {
		if prompt == "" && !isTTY {
			raw, _ := io.ReadAll(os.Stdin)
			prompt = strings.TrimSpace(string(raw))
		}
		if prompt == "" {
			fmt.Fprintln(os.Stderr, "非交互模式需要问题文本。用法见 forge --help")
			return 1
		}
		return runtime.RunOnce(ctx, cfg, prompt, opts.images)
	}

	if opts.noTUI {
		return runtime.RunInteractive(ctx, cfg, prompt, opts.images)
	}
	return tui.Run(ctx, cfg, prompt, opts.images, version, opts.openSetup)
}
