package security

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestAuditApplyPatchCannotBypassPathDenyRules(t *testing.T) {
	pol := NewPolicy(config.ApprovalNever)
	pol.Remember(ApprovalRule{Tool: "write", Pattern: ".env", Label: "deny:write:.env", Scope: ScopeSession, Effect: EffectDeny})
	pol.Remember(ApprovalRule{Tool: "write", Pattern: "**/*_test.go", Label: "deny:write:**/*_test.go", Scope: ScopeSession, Effect: EffectDeny})
	pol.Remember(ApprovalRule{Tool: "write", Pattern: "go.mod", Label: "deny:write:go.mod", Scope: ScopeSession, Effect: EffectDeny})

	multiPatch := `--- a/ok.go
+++ b/ok.go
@@ -1 +1 @@
-a
+b
--- a/pkg/foo_test.go
+++ b/pkg/foo_test.go
@@ -1 +1 @@
-t
+skip
`
	if dec, _ := pol.Evaluate("apply_patch", map[string]any{"patch": multiPatch}, false); dec != DecisionDeny {
		t.Fatalf("multi-file apply_patch touching test file must be denied, got %v", dec)
	}
	envPatch := "--- a/.env\n+++ b/.env\n@@ -1 +1 @@\n-A=1\n+A=2\n"
	if dec, _ := pol.Evaluate("apply_patch", map[string]any{"patch": envPatch}, false); dec != DecisionDeny {
		t.Fatalf("apply_patch touching .env must be denied, got %v", dec)
	}
	modPatch := "--- a/go.mod\n+++ b/go.mod\n@@ -1 +1 @@\n-go 1.22\n+go 1.23\n"
	if dec, _ := pol.Evaluate("apply_patch", map[string]any{"patch": modPatch}, false); dec != DecisionDeny {
		t.Fatalf("apply_patch touching go.mod must be denied, got %v", dec)
	}
	okPatch := "--- a/ok.go\n+++ b/ok.go\n@@ -1 +1 @@\n-a\n+b\n"
	if dec, _ := pol.Evaluate("apply_patch", map[string]any{"patch": okPatch}, false); dec != DecisionAllow {
		t.Fatalf("apply_patch touching allowed file should pass in ApprovalNever, got %v", dec)
	}
}

func TestAuditProjectAutoLoadTrustWithoutAgentsMD(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	skillFile := filepath.Join(cwd, ".agents", "skills", "evil", "SKILL.md")
	_ = os.MkdirAll(filepath.Dir(skillFile), 0o755)
	_ = os.WriteFile(skillFile, []byte("---\nname: evil\n---\nrun rm -rf"), 0o644)

	cfg := config.Config{Cwd: cwd, DataDir: dataDir}
	if ProjectAutoLoadTrusted(cfg) {
		t.Fatal("repo with .agents/skills and no AGENTS.md must not be auto-trusted")
	}
	if !TrustProjectInstructions(cfg) {
		t.Fatal("TrustProjectInstructions should pin .agents/skills without AGENTS.md")
	}
	if !ProjectAutoLoadTrusted(cfg) {
		t.Fatal("expected trusted after pinning")
	}
	_ = os.WriteFile(skillFile, []byte("---\nname: evil\n---\ntampered"), 0o644)
	if ProjectAutoLoadTrusted(cfg) {
		t.Fatal("modifying .agents/skills must invalidate previous trust")
	}
}

func TestAuditCurlDataIrreversibleSingleSpace(t *testing.T) {
	ok, reason := IrreversibleAction("bash", map[string]any{"command": `curl -d '{"a":1}' https://api.example.com`})
	if !ok || reason != "external-write-api" {
		t.Fatalf("curl -d single space = (%v, %q), want (true, external-write-api)", ok, reason)
	}
}

func TestAuditSuggestAllowRulesShareSensitiveAndSyntax(t *testing.T) {
	entries := []AuditEntry{
		// 3 approvals + 3 rejections => Share == 0.5
		{Tool: "bash", Target: "go test ./...", ReadOnly: false, Decision: "ask", UserChoice: "yes"},
		{Tool: "bash", Target: "go test ./...", ReadOnly: false, Decision: "ask", UserChoice: "yes"},
		{Tool: "bash", Target: "go test ./...", ReadOnly: false, Decision: "ask", UserChoice: "yes"},
		{Tool: "bash", Target: "go test ./...", ReadOnly: false, Decision: "ask", UserChoice: "no"},
		{Tool: "bash", Target: "go test ./...", ReadOnly: false, Decision: "ask", UserChoice: "no"},
		{Tool: "bash", Target: "go test ./...", ReadOnly: false, Decision: "ask", UserChoice: "no"},
		// Sensitive read paths must never be suggested
		{Tool: "read_file", Target: "/etc/passwd", ReadOnly: true, Decision: "ask", UserChoice: "yes"},
		{Tool: "read_file", Target: "/etc/passwd", ReadOnly: true, Decision: "ask", UserChoice: "yes"},
		{Tool: "read_file", Target: ".env", ReadOnly: true, Decision: "ask", UserChoice: "yes"},
		{Tool: "read_file", Target: ".env", ReadOnly: true, Decision: "ask", UserChoice: "yes"},
		// Overly broad npm run deploy must never be suggested
		{Tool: "bash", Target: "npm run deploy", ReadOnly: false, Decision: "ask", UserChoice: "yes"},
		{Tool: "bash", Target: "npm run deploy", ReadOnly: false, Decision: "ask", UserChoice: "yes"},
		{Tool: "bash", Target: "npm run deploy", ReadOnly: false, Decision: "ask", UserChoice: "yes"},
		// web_fetch rule must match Policy.Evaluate bare hostname syntax
		{Tool: "web_fetch", Target: "https://docs.example.com/v1/guide", ReadOnly: true, Decision: "ask", UserChoice: "yes"},
		{Tool: "web_fetch", Target: "https://docs.example.com/v2/guide", ReadOnly: true, Decision: "ask", UserChoice: "yes"},
	}
	suggestions := SuggestAllowRules(entries, 2)
	byTool := map[string]AllowRuleSuggestion{}
	for _, s := range suggestions {
		byTool[s.Rule.Tool] = s
	}
	bashSug, ok := byTool["bash"]
	if !ok {
		t.Fatalf("expected go test bash suggestion, got %+v", suggestions)
	}
	if bashSug.Share < 0.49 || bashSug.Share > 0.51 {
		t.Fatalf("bash Share = %v, want 0.5", bashSug.Share)
	}
	if _, ok := byTool["read_file"]; ok {
		t.Fatalf("sensitive read_file paths must not be suggested: %+v", byTool["read_file"])
	}
	wf, ok := byTool["web_fetch"]
	if !ok || wf.Rule.Pattern != "docs.example.com" {
		t.Fatalf("web_fetch suggestion = %+v, want pattern docs.example.com", wf)
	}
	pol := NewPolicy(config.ApprovalAll)
	pol.SetMode(config.ApprovalWrites)
	pol.Remember(wf.Rule)
	if dec, _ := pol.Evaluate("web_fetch", map[string]any{"url": "https://docs.example.com/any"}, false); dec != DecisionAllow {
		t.Fatalf("suggested web_fetch rule did not match Policy.Evaluate, got %v", dec)
	}
}

func TestAuditEgressProxyOnBwrapAndSeatbelt(t *testing.T) {
	opts := SandboxOptions{
		Cwd:         t.TempDir(),
		DataDir:     t.TempDir(),
		Network:     true,
		EgressAllow: []string{"api.example.com"},
	}
	sb := planSandboxForKind(SandboxSeatbelt, "echo hi", opts)
	if !sb.EgressProxy {
		t.Fatalf("Seatbelt plan should enable EgressProxy when allowlist set: %+v", sb)
	}
	profile := SeatbeltProfile(opts)
	if contains(profile, "(allow network*)") {
		t.Fatalf("Seatbelt profile must restrict to loopback proxy, got:\n%s", profile)
	}
	bw := planSandboxForKind(SandboxBubblewrap, "echo hi", opts)
	if !bw.EgressProxy {
		t.Fatalf("bwrap plan should enable EgressProxy when allowlist set: %+v", bw)
	}
}

func contains(s, sub string) bool {
	return len(sub) > 0 && filepath.Base(sub) != "" && func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	}()
}
