package security

import (
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func bashArgs(cmd string) map[string]any {
	return map[string]any{"command": cmd}
}

func TestManagedRulesCannotBeForgottenOrDowngraded(t *testing.T) {
	pol := &Policy{mode: config.ApprovalNever}
	pol.ApplyManaged(&config.ManagedPolicy{
		Present:       true,
		ApprovalFloor: config.ApprovalNever,
		Rules: []config.ManagedRule{
			{Tool: "bash", Pattern: "rm *", Effect: "deny"},
			{Tool: "bash", Pattern: "git push*", Effect: "ask"},
		},
	})

	dec, rule := pol.Evaluate("bash", bashArgs("rm -rf build"), false)
	if dec != DecisionDeny || rule == nil || rule.Scope != ScopeManaged {
		t.Fatalf("managed deny not enforced: dec=%v rule=%+v", dec, rule)
	}

	// A user allow rule must not soften a managed ask.
	pol.Remember(ApprovalRule{Tool: "bash", Pattern: "git push*", Label: "bash:git push*", Effect: EffectAllow})
	dec, ask := pol.Evaluate("bash", bashArgs("git push origin main"), false)
	if dec != DecisionAsk || ask == nil || ask.Scope != ScopeManaged {
		t.Fatalf("managed ask was downgraded: dec=%v rule=%+v", dec, ask)
	}
	if !pol.Forget("bash:git push*") {
		t.Fatal("user rule should be forgettable")
	}
	if dec, _ := pol.Evaluate("bash", bashArgs("git push origin main"), false); dec != DecisionAsk {
		t.Fatalf("forgetting the user allow removed managed ask: %v", dec)
	}

	// Managed rules are not listed as user rules and cannot be removed by
	// clearing session state.
	if len(pol.List()) != 0 {
		t.Fatalf("managed rules leaked into user rule list: %+v", pol.List())
	}
	if len(pol.ManagedRules()) != 2 {
		t.Fatalf("expected two managed rules, got %+v", pol.ManagedRules())
	}
}

func TestManagedApprovalFloorClampsRuntimeMode(t *testing.T) {
	pol := &Policy{mode: config.ApprovalNever}
	pol.ApplyManaged(&config.ManagedPolicy{Present: true, ApprovalFloor: config.ApprovalWrites})
	if pol.Mode() != config.ApprovalWrites {
		t.Fatalf("initial mode not clamped: %q", pol.Mode())
	}
	pol.SetMode(config.ApprovalNever)
	if pol.Mode() != config.ApprovalWrites {
		t.Fatalf("SetMode bypassed floor: %q", pol.Mode())
	}
	pol.SetMode(config.ApprovalAll)
	if pol.Mode() != config.ApprovalAll {
		t.Fatalf("stricter mode should be kept: %q", pol.Mode())
	}
	if dec, _ := pol.Evaluate("write_file", map[string]any{"path": "a.txt", "content": "x"}, false); dec != DecisionAsk {
		t.Fatalf("floor=writes should still ask for writes, got %v", dec)
	}
}

func TestManagedFailClosedForcesStrictestPolicy(t *testing.T) {
	pol := &Policy{mode: config.ApprovalNever}
	pol.ApplyManaged(&config.ManagedPolicy{Present: true, FailClosed: true})
	if pol.Mode() != config.ApprovalAll {
		t.Fatalf("fail-closed mode not applied: %q", pol.Mode())
	}
	if dec, _ := pol.Evaluate("read_file", map[string]any{"path": "a.txt"}, true); dec != DecisionAsk {
		t.Fatalf("fail-closed must ask even for read-only tools, got %v", dec)
	}
	pol.SetMode(config.ApprovalNever)
	if pol.Mode() != config.ApprovalAll {
		t.Fatal("fail-closed floor was bypassed by SetMode")
	}
}

func TestManagedAllowStillLosesToUserDeny(t *testing.T) {
	pol := &Policy{mode: config.ApprovalNever}
	pol.ApplyManaged(&config.ManagedPolicy{
		Present: true,
		Rules:   []config.ManagedRule{{Tool: "bash", Pattern: "git status*", Effect: "allow"}},
	})
	pol.Remember(ApprovalRule{Tool: "bash", Pattern: "git status*", Label: "bash:git status*", Effect: EffectDeny})
	dec, rule := pol.Evaluate("bash", bashArgs("git status"), false)
	if dec != DecisionDeny || rule == nil || rule.Scope == ScopeManaged || rule.Label != "bash:git status*" {
		t.Fatalf("user deny must win over managed allow: dec=%v rule=%+v", dec, rule)
	}
}

func TestApplyManagedIgnoresEmptyRules(t *testing.T) {
	pol := &Policy{mode: config.ApprovalWrites}
	pol.ApplyManaged(&config.ManagedPolicy{
		Present: true,
		Rules: []config.ManagedRule{
			{Tool: "", Pattern: "*"},
			{Tool: "bash", Pattern: ""},
		},
	})
	if len(pol.ManagedRules()) != 0 {
		t.Fatalf("empty managed rules should be ignored: %+v", pol.ManagedRules())
	}
	// Applying a nil policy clears the managed set but keeps user rules.
	pol.Remember(ApprovalRule{Tool: "bash", Pattern: "git status*", Label: "bash:git status*"})
	pol.ApplyManaged(nil)
	if len(pol.ManagedRules()) != 0 || len(pol.List()) != 1 {
		t.Fatalf("nil apply must only clear managed state: managed=%+v user=%+v", pol.ManagedRules(), pol.List())
	}
}

func TestApplyManagedUnknownEffectFailsClosedToDeny(t *testing.T) {
	pol := &Policy{mode: config.ApprovalNever}
	pol.ApplyManaged(&config.ManagedPolicy{
		Present: true,
		Rules: []config.ManagedRule{
			{Tool: "bash", Pattern: "curl **", Effect: "bogus"},
			{Tool: "bash", Pattern: "wget **", Effect: ""},
		},
	})
	for _, cmd := range []string{"curl https://example.com", "wget https://example.com"} {
		dec, rule := pol.Evaluate("bash", bashArgs(cmd), false)
		if dec != DecisionDeny || rule == nil || rule.Effect != EffectDeny {
			t.Fatalf("%q: unknown/empty managed effect must fail closed to deny, got dec=%v rule=%+v", cmd, dec, rule)
		}
	}
}
