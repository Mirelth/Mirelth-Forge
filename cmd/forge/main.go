package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	forgeversion "github.com/Mirelth/Mirelth-Forge/internal/version"
)

// version can be overridden at link time via -ldflags "-X main.version=X.Y.Z".
var version = "1.2.0"

func init() {
	// Propagate the link-time version into runtime packages (ACP, MCP, HTTP
	// user agents) so metadata never disagrees with --version.
	forgeversion.Set(version)
}

const synthVersionLabel = "Mirelth-Synth v8.0"

func main() {
	os.Exit(run(os.Args[1:]))
}

func cliDataDir(ov config.Overrides) string {
	if v := strings.TrimSpace(ov.DataDir); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("FORGE_HOME")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".forge"
	}
	return filepath.Join(home, ".forge")
}

// maybeWarnContainerSandbox prints the container sandbox advisory once when the
// sandbox stays enabled inside a container and the user did not opt out via
// --no-sandbox or FORGE_SANDBOX=0. It reports whether a warning was written.
func maybeWarnContainerSandbox(w io.Writer, opts cliOptions, cfg *config.Config, info security.ContainerInfo) bool {
	if !info.InContainer || cfg == nil || !cfg.Sandbox {
		return false
	}
	if opts.ov.NoSandbox || sandboxDisabledByEnv() {
		return false
	}
	fmt.Fprintln(w, security.ContainerSandboxAdvisory(info))
	return true
}

// sandboxDisabledByEnv mirrors the config-level FORGE_SANDBOX=0 switches.
func sandboxDisabledByEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_SANDBOX"))) {
	case "0", "off", "false", "no":
		return true
	}
	return false
}

func run(args []string) int {
	opts, exitCode, done := parseFlags(args)
	if done {
		return exitCode
	}
	i18n.Init(cliDataDir(opts.ov))
	markHeadlessMode(opts)
	ov := opts.ov
	// The sandbox egress allowlist is process-wide: the TUI badge, the tool
	// descriptions and every sandbox plan read the same value.
	security.SetEgressAllowlist(opts.sandboxEgress)

	logCleanup, logErr := runtime.ConfigureLogging(opts.debugLogPath)
	if logErr != nil {
		fmt.Fprintf(os.Stderr, "初始化调试日志失败：%v\n", logErr)
		return 1
	}
	defer logCleanup()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if opts.selftest {
		return runtime.RunSelftest(ctx)
	}

	if len(opts.positional) > 0 && opts.positional[0] == "upgrade" {
		return runUpgrade(ctx, ov.Yes, opts.upgradeCheck)
	}

	if len(opts.positional) > 0 && opts.positional[0] == "skills" {
		return runSkills(ov, opts.positional[1:], opts.skillsProject, opts.skillsForce)
	}

	if len(opts.positional) > 0 && opts.positional[0] == "media" {
		return runMedia(ctx, opts.positional[1:], opts.mediaOut, opts.mediaSize, opts.mediaLanguage)
	}

	if len(opts.positional) > 0 && opts.positional[0] == "telemetry" {
		return runTelemetry(opts.positional[1:], cliDataDir(ov), opts.mediaOut, ov.Yes)
	}

	if len(opts.positional) > 0 && opts.positional[0] == "language" {
		return runLanguage(opts.positional[1:], cliDataDir(ov))
	}

	if len(opts.positional) > 0 && opts.positional[0] == "plugin" {
		cwd := ov.Cwd
		if cwd == "" {
			cwd, _ = os.Getwd()
		}
		return runPlugin(ctx, opts.positional[1:], cliDataDir(ov), cwd, opts.pluginIndex, opts.pluginKey, opts.pluginTrust, opts.skillsProject, opts.skillsForce)
	}

	if len(opts.positional) > 0 && opts.positional[0] == "models" {
		return runModels(ctx, ov, opts.positional[1:], opts.modelsLimit, surfaceEnabled(opts))
	}

	if len(opts.positional) > 0 && opts.positional[0] == "import-sessions" {
		return runImportSessions(opts.positional[1:], cliDataDir(ov), opts)
	}

	if len(opts.positional) > 0 && opts.positional[0] == "replay-diff" {
		return runReplayDiff(opts.positional[1:], opts.importJSON)
	}

	if len(opts.positional) > 0 && opts.positional[0] == "permissions" {
		permArgs := opts.positional[1:]
		if opts.importJSON {
			permArgs = append(permArgs, "--json")
		}
		if opts.minCount > 0 {
			permArgs = append(permArgs, "--min-count", fmt.Sprintf("%d", opts.minCount))
		}
		return runPermissions(permArgs, cliDataDir(ov))
	}

	if len(opts.positional) > 0 && opts.positional[0] == "distill" {
		cwd := ov.Cwd
		if cwd == "" {
			cwd, _ = os.Getwd()
		}
		apply := opts.distillApply
		if opts.importDryRun {
			apply = false
		}
		return runDistill(opts.positional[1:], cliDataDir(ov), cwd, apply, opts.distillMinEvidence, opts.importJSON)
	}

	if len(opts.positional) > 0 && opts.positional[0] == "digest" {
		digestArgs := opts.positional[1:]
		if opts.digestNote != "" {
			digestArgs = append(digestArgs, "--note", opts.digestNote)
		}
		return runDigest(digestArgs, cliDataDir(ov), opts.importJSON)
	}

	if len(opts.positional) > 0 && opts.positional[0] == "gc" {
		gcArgs := opts.positional[1:]
		if opts.gcOlderThan != "" {
			gcArgs = append(gcArgs, "--older-than", opts.gcOlderThan)
		}
		return runGC(gcArgs, cliDataDir(ov), opts.importJSON)
	}

	if ov.Cwd != "" {
		if err := os.Chdir(ov.Cwd); err != nil {
			fmt.Fprintf(os.Stderr, "无法进入工作目录 %s：%v\n", ov.Cwd, err)
			return 1
		}
	}

	if opts.evalCompare[0] != "" && opts.evalCompare[1] != "" {
		return runEvalCompare(ctx, opts.evalCompare[0], opts.evalCompare[1], opts)
	}

	cfg := config.Load(ov)
	maybeWarnContainerSandbox(os.Stderr, opts, &cfg, security.DetectContainer())

	if len(opts.positional) > 0 && opts.positional[0] == "doctor" {
		return runDoctor(ctx, cfg)
	}

	if len(opts.positional) > 0 && opts.positional[0] == "mcp" {
		return runMCP(ctx, cfg, opts.positional, ov.Yes)
	}

	if len(opts.positional) > 0 && opts.positional[0] == "tree" {
		return runTree(ctx, cfg, opts.positional[1:], surfaceEnabled(opts))
	}

	if opts.evalMode {
		return runEval(ctx, cfg, opts)
	}
	if code, ok := runServe(ctx, cfg, opts); ok {
		return code
	}

	if opts.worktree {
		wt, werr := applyCLIWorktree(&cfg, opts)
		if werr != nil {
			fmt.Fprintf(os.Stderr, "worktree 启动失败：%v\n", werr)
			return 1
		}
		if wt != nil {
			// The native TSP status bar names the worktree branch.
			opts.worktreeBranch = wt.Branch
		}
	}

	return runPrompt(ctx, cfg, opts)
}
