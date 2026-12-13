package runtime

import (
	"context"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
)

func TestApplyConfigAppliesLiveManagedPolicy(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{
		Provider: "demo",
		Model:    "synth-demo",
		Cwd:      tmp,
		DataDir:  tmp,
		Yes:      true,
	})
	eng, err := NewEngine(ctx, cfg, EngineOptions{})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	live := &config.ManagedPolicy{
		Present:       true,
		ApprovalFloor: config.ApprovalAll,
		Rules:         []config.ManagedRule{{Tool: "bash", Pattern: "rm *", Effect: "deny"}},
	}
	next := eng.Cfg
	next.Managed = live
	next.Approval = config.ApprovalNever
	next.Sandbox = false
	if err := eng.ApplyConfig(next, false, false); err != nil {
		t.Fatalf("ApplyConfig with live managed policy failed: %v", err)
	}
	if eng.Policy.Mode() != config.ApprovalAll {
		t.Fatalf("live policy floor not applied to Policy: %q", eng.Policy.Mode())
	}
	if dec, _ := eng.Policy.Evaluate("bash", map[string]any{"command": "rm -rf build"}, false); dec != security.DecisionDeny {
		t.Fatalf("live managed rule not applied to Policy: %v", dec)
	}
	if eng.Cfg.Managed != live || eng.Guard.Cfg.Managed != live {
		t.Fatal("live managed policy not propagated to config/guard")
	}
}

func TestApplyConfigRevalidatesManagedPolicy(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{
		Provider: "demo",
		Model:    "synth-demo",
		Cwd:      tmp,
		DataDir:  tmp,
		Yes:      true,
	})
	eng, err := NewEngine(ctx, cfg, EngineOptions{})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	managed := &config.ManagedPolicy{
		Present:       true,
		ApprovalFloor: config.ApprovalAll,
		ForceSandbox:  true,
		Models:        config.ManagedToolList{Deny: []string{"forbidden-*"}},
	}
	eng.Cfg.Managed = managed
	originalModel := eng.Cfg.Model
	originalApproval := eng.Cfg.Approval

	// /model <denied> and provider switches funnel through SetProviderAndModel
	// -> ApplyConfig and must be rejected without touching the live model.
	if err := eng.SetProviderAndModel("", "forbidden-model"); err == nil {
		t.Fatal("managed-denied model was activated at runtime")
	} else if !strings.Contains(err.Error(), "forbidden-model") || !strings.Contains(err.Error(), originalModel) {
		t.Fatalf("error should name the denied and the retained model: %v", err)
	}
	if eng.Cfg.Model != originalModel {
		t.Fatalf("live model changed after rejected switch: %q -> %q", originalModel, eng.Cfg.Model)
	}
	if eng.Cfg.Approval != originalApproval {
		t.Fatalf("live approval changed after rejected switch: %q -> %q", originalApproval, eng.Cfg.Approval)
	}

	// A non-model switch must still re-apply the managed floor and forced
	// sandbox, so /setup and /context cannot loosen policy.
	next := eng.Cfg
	next.Approval = config.ApprovalNever
	next.Sandbox = false
	if err := eng.ApplyConfig(next, false, false); err != nil {
		t.Fatalf("ApplyConfig with allowed model failed: %v", err)
	}
	if eng.Cfg.Approval != config.ApprovalAll {
		t.Fatalf("runtime approval bypassed managed floor: %q", eng.Cfg.Approval)
	}
	if !eng.Cfg.Sandbox {
		t.Fatal("runtime switch disabled forced sandbox")
	}
	if eng.Cfg.Managed != managed {
		t.Fatal("managed policy snapshot was dropped by ApplyConfig")
	}
}
