package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/telemetry"
	"github.com/Mirelth/Mirelth-Forge/internal/ternui"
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
	if opts.printMode || opts.rpcMode || opts.acpMode || opts.serveAGUI != "" || opts.evalMode || opts.bestOfN > 1 || opts.autonomous {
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

	if opts.autonomous {
		if prompt == "" && opts.briefPath == "" && !isTTY {
			raw, _ := io.ReadAll(os.Stdin)
			prompt = strings.TrimSpace(string(raw))
		}
		return runtime.RunAutonomousCLI(ctx, cfg, opts.briefPath, prompt, opts.autonomousWallSec)
	}
	if printMode || !isTTY || opts.bestOfN > 1 {
		if prompt == "" && (!isTTY || opts.bestOfN > 1) {
			raw, _ := io.ReadAll(os.Stdin)
			prompt = strings.TrimSpace(string(raw))
		}
		if prompt == "" {
			fmt.Fprintln(os.Stderr, "非交互模式需要问题文本。用法见 forge --help")
			return 1
		}
		if opts.bestOfN > 1 {
			return runtime.RunBestOfN(ctx, cfg, prompt, opts.images, opts.bestOfN)
		}
		return runtime.RunOnce(ctx, cfg, prompt, opts.images)
	}

	if opts.noTUI {
		if prompt == "" && cfg.DataDir != "" {
			telemetry.AskFirstRun(os.Stdin, os.Stdout, cfg.DataDir)
		}
		return runtime.RunInteractive(ctx, cfg, prompt, opts.images)
	}
	// Try Forge's native Go TSP surface first (like omp) before touching stdin
	// for telemetry opt-in, so Tern's hello reply is never consumed.
	if surfaceEnabled(opts) {
		if ran, code := ternui.RunChat(ctx, cfg, prompt, opts.images, version, opts.openSetup, opts.worktreeBranch); ran {
			return code
		}
	}
	if prompt == "" && cfg.DataDir != "" {
		telemetry.AskFirstRun(os.Stdin, os.Stdout, cfg.DataDir)
	}
	return tui.Run(ctx, cfg, prompt, opts.images, version, opts.openSetup)
}

// runTree implements `forge tree [sessionID]`.
func runTree(ctx context.Context, cfg config.Config, args []string, allowSurface bool) int {
	sessionID := ""
	if len(args) > 0 {
		sessionID = strings.TrimSpace(args[0])
	}
	if allowSurface {
		if ran, code := ternui.RunTree(ctx, cfg, sessionID, version); ran {
			return code
		}
	}
	var (
		tree *session.Tree
		err  error
	)
	if sessionID != "" {
		tree, err = session.Load(cfg.DataDir, sessionID)
	} else {
		tree, err = session.LatestSession(cfg.DataDir, cfg.Cwd)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "未找到会话：%v\n", err)
		return 1
	}
	fmt.Println(tree.RenderTree())
	return 0
}
