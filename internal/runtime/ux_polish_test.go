package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestUXPolishFormatUserError(t *testing.T) {
	cfg := config.Config{Provider: "anthropic", Model: "claude-sonnet", Cwd: "/ws", MaxCostUSD: 0.5}

	cancel := FormatUserError(context.Canceled, cfg)
	if !cancel.IsCancel || cancel.Retryable {
		t.Fatalf("cancel error mismatch: %+v", cancel)
	}

	auth := FormatUserError(errors.New("provider stream HTTP 401: invalid api key"), cfg)
	if auth.Retryable || !strings.Contains(auth.Hint, "ANTHROPIC_API_KEY") {
		t.Fatalf("auth error mismatch: %+v", auth)
	}

	rate := FormatUserError(errors.New("HTTP 429 too many requests"), cfg)
	if !rate.Retryable || !strings.Contains(rate.Hint, "429") {
		t.Fatalf("rate error mismatch: %+v", rate)
	}

	budget := FormatUserError(errors.New("已达到最大费用上限"), cfg)
	if budget.Retryable || !strings.Contains(budget.Hint, "--max-cost-usd") {
		t.Fatalf("budget error mismatch: %+v", budget)
	}

	sandbox := FormatUserError(errors.New("路径超出工作目录，已拒绝"), cfg)
	if sandbox.Retryable || !strings.Contains(sandbox.Hint, "/ws") {
		t.Fatalf("sandbox error mismatch: %+v", sandbox)
	}
}

func TestUXPolishDoctorAndNewSlashCommands(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: dir, DataDir: dir})
	eng, err := NewEngine(t.Context(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	for _, cmd := range []string{"/doctor", "/digest list", "/permissions suggest", "/lsp"} {
		out, quit := ExecuteSlash(t.Context(), eng, cmd, nil)
		if quit {
			t.Fatalf("cmd %s unexpectedly quit", cmd)
		}
		if strings.Contains(out, "未知命令") || strings.TrimSpace(out) == "" {
			t.Fatalf("cmd %s failed: %q", cmd, out)
		}
	}
}
