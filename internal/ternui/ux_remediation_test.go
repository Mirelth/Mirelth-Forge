package ternui

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

func TestTernCacheBadge(t *testing.T) {
	if got := ternCacheBadge(runtime.UsageStats{}); got != "" {
		t.Fatalf("empty usage badge = %q", got)
	}
	if got := ternCacheBadge(runtime.UsageStats{InputTokens: 1000, CacheReadTokens: 500}); got != "cache 50%" {
		t.Fatalf("normal cache badge = %q", got)
	}
	if got := ternCacheBadge(runtime.UsageStats{InputTokens: 10000, CacheReadTokens: 0}); !strings.Contains(got, "cache") || !strings.Contains(got, "⚠") {
		t.Fatalf("low cache badge = %q, want warning", got)
	}
}

func TestTernStatusBadgesRenderSandboxTaintBudgetDigest(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: dir, DataDir: dir})
	cfg.MaxCostUSD = 2.0
	eng, err := runtime.NewEngine(context.Background(), cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	eng.Tree = session.NewTree(dir)
	if eng.Guard != nil {
		eng.Guard.MarkTainted("test")
	}
	a := &chatApp{ctx: context.Background(), eng: eng}
	v := a.view()
	var segs []ui.Seg
	findAll[ui.Seg](v.Dock, &segs)
	var parts []string
	for _, s := range segs {
		parts = append(parts, s.Text)
	}
	raw := strings.Join(parts, " | ")
	for _, want := range []string{"sb:", "[TAINTED]", "$0.0000/$2.00"} {
		if !strings.Contains(raw, want) {
			t.Fatalf("status bar missing %q in %q", want, raw)
		}
	}
}

func TestSwitchModeRefusedWhileBusy(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: dir, DataDir: dir})
	eng, err := runtime.NewEngine(context.Background(), cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	a := &chatApp{ctx: context.Background(), eng: eng, busy: true}
	before := eng.Cfg.Mode
	a.switchMode(config.ModePlan)
	if eng.Cfg.Mode != before {
		t.Fatalf("mode mutated while busy: %s -> %s", before, eng.Cfg.Mode)
	}
	if !strings.Contains(a.notice, "回合进行中") {
		t.Fatalf("expected busy notice, got %q", a.notice)
	}
}

func TestHandleHoldVoiceRunsAsync(t *testing.T) {
	t.Setenv("FORGE_VOICE_CMD", "echo forge-voice")
	a := &chatApp{ctx: context.Background()}
	start := time.Now()
	a.handleHold("space", false)
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("handleHold blocked event loop for %v", elapsed)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		draft := string(a.draft)
		a.mu.Unlock()
		if strings.Contains(draft, "forge-voice") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("async voice command never inserted text")
}

func TestCachedCompletionGhostCachesByDraft(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(dir+string(os.PathSeparator)+"readme.txt", []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := &chatApp{}
	if got := a.cachedCompletionGhost("@readme", dir); got != ".txt" {
		t.Fatalf("ghost = %q", got)
	}
	if got := a.cachedCompletionGhost("@readme", dir); got != ".txt" {
		t.Fatalf("cached ghost = %q", got)
	}
}
