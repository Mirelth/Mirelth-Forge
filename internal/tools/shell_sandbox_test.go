package tools

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// TestBashToolRunsWithSandboxEnabled is the integration check the rework asked
// for: with the default sandbox enabled the bash tool must still run ordinary
// commands. On Windows the token sandbox is not applied to shell commands (Git
// Bash/MSYS crash under it), so the plan must be launcher-free.
func TestBashToolRunsWithSandboxEnabled(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: dir, DataDir: dir, Mode: config.ModeBuild, Approval: config.ApprovalAll})
	if !cfg.Sandbox {
		t.Fatal("expected the sandbox to be enabled by default")
	}
	guard := &Guard{Cfg: &cfg, Policy: security.NewPolicy(cfg.Approval), Locks: synth.NewFileLockManager()}
	tool := newBashTool(&cfg, guard)
	raw, _ := json.Marshal(map[string]any{"command": "echo sandbox-integration-ok"})
	res, err := tool.Execute(context.Background(), raw)
	if err != nil || res == nil {
		t.Fatalf("bash tool failed: err=%v res=%v", err, res)
	}
	if res.IsError || !strings.Contains(res.Content, "sandbox-integration-ok") {
		t.Fatalf("sandboxed bash command did not run: %+v", res)
	}
	plan := security.PlanSandbox("echo sandbox-integration-ok", security.SandboxOptions{Cwd: dir})
	if runtime.GOOS == "windows" {
		if plan.File != "" || plan.HasRealIsolation() || plan.WriteIsolated() {
			t.Fatalf("Windows shell plan must degrade to jobobject-only: %+v", plan)
		}
		if !strings.Contains(plan.Note, "无文件系统与网络隔离") {
			t.Fatalf("Windows shell plan note must be honest: %q", plan.Note)
		}
	}
}
