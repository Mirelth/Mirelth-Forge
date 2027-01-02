package security

import (
	"os"
	"path/filepath"
	"strings"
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
	if sb.File == "sandbox-exec" || len(sb.Args) < 2 || sb.Args[0] != sandboxWrapperArg {
		t.Fatalf("Seatbelt plan with egress allowlist must launch via wrapper to start proxy outside Seatbelt: %+v", sb)
	}
	if sb.Label() != "seatbelt+egress" {
		t.Fatalf("Seatbelt egress label=%q, want seatbelt+egress", sb.Label())
	}
	spec, err := decodeSandboxExecSpec(sb.Args[1])
	if err != nil || spec.Kind != sandboxSpecSeatbelt || !spec.EgressProxy || spec.SeatbeltProfile == "" {
		t.Fatalf("Seatbelt wrapper spec invalid: spec=%+v err=%v", spec, err)
	}
	profile := SeatbeltProfile(opts)
	if contains(profile, "(allow network*)") {
		t.Fatalf("Seatbelt profile must restrict to loopback proxy, got:\n%s", profile)
	}
	sbOffline := planSandboxForKind(SandboxSeatbelt, "echo hi", SandboxOptions{Cwd: opts.Cwd, DataDir: opts.DataDir})
	if sbOffline.Label() != "seatbelt+net-off" {
		t.Fatalf("Seatbelt offline label=%q, want seatbelt+net-off", sbOffline.Label())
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

func TestApplyPatchApprovalCoversCodexStyleHeaders(t *testing.T) {
	pol := NewPolicy(config.ApprovalNever)
	pol.Remember(ApprovalRule{Tool: "write", Pattern: "**/*_test.go", Effect: EffectDeny})
	for _, tc := range []struct {
		name  string
		patch string
		want  Decision
	}{
		{"update-test", "*** Begin Patch\n*** Update File: internal/x_test.go\n@@\n-a\n+b\n*** End Patch\n", DecisionDeny},
		{"add-test", "*** Begin Patch\n*** Add File: pkg/y_test.go\n+package pkg\n*** End Patch\n", DecisionDeny},
		{"delete-test", "*** Begin Patch\n*** Delete File: pkg/y_test.go\n*** End Patch\n", DecisionDeny},
		{"update-src", "*** Begin Patch\n*** Update File: internal/x.go\n@@\n-a\n+b\n*** End Patch\n", DecisionAllow},
	} {
		if got, _ := pol.Evaluate("apply_patch", map[string]any{"patch": tc.patch}, false); got != tc.want {
			t.Errorf("%s: apply_patch decision=%v, want %v", tc.name, got, tc.want)
		}
	}
	if got := patchTargetPaths("*** Update File: a/b.go\n+++ b/c.go\n"); len(got) != 2 || got[0] != "a/b.go" || got[1] != "c.go" {
		t.Fatalf("patchTargetPaths mixed headers = %v", got)
	}
}

func TestSensitiveReadDenyPathsDoNotExemptHomeCwd(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dirs, files := SensitiveReadDenyPaths(home, filepath.Join(home, ".forge"))
	wantDir := filepath.Join(home, ".ssh")
	foundDir := false
	for _, d := range dirs {
		if d == wantDir {
			foundDir = true
		}
	}
	if !foundDir {
		t.Fatalf("sensitive dir %s must stay denied when cwd == HOME, got %v", wantDir, dirs)
	}
	foundFile := false
	for _, f := range files {
		if strings.HasSuffix(f, "credentials.json") {
			foundFile = true
		}
	}
	if !foundFile {
		t.Fatalf("credentials.json must stay denied when cwd == HOME, got %v", files)
	}
}

func TestSeatbeltProfileNarrowsReadsAndMachLookup(t *testing.T) {
	prof := SeatbeltProfile(SandboxOptions{Cwd: t.TempDir(), DataDir: t.TempDir()})
	if strings.Contains(prof, "(allow file-read*)\n") || strings.Contains(prof, "(allow file-read*)\r\n") {
		t.Fatalf("Seatbelt profile must not keep a blanket file-read* rule:\n%s", prof)
	}
	if strings.Contains(prof, "(allow mach-lookup)\n") || strings.HasSuffix(strings.TrimSpace(prof), "(allow mach-lookup)") {
		t.Fatalf("Seatbelt profile must not keep a blanket mach-lookup rule:\n%s", prof)
	}
	if !strings.Contains(prof, "(allow file-read* (subpath \"/usr\"))") {
		t.Fatalf("Seatbelt profile must explicitly allow system read roots:\n%s", prof)
	}
	if !strings.Contains(prof, "(allow mach-lookup (global-name ") {
		t.Fatalf("Seatbelt profile must scope mach-lookup by global name:\n%s", prof)
	}
}

func TestBwrapEgressProxyHonestNote(t *testing.T) {
	opts := SandboxOptions{
		Cwd:         t.TempDir(),
		DataDir:     t.TempDir(),
		Network:     true,
		EgressAllow: []string{"api.example.com"},
	}
	plan := planSandboxForKind(SandboxBubblewrap, "echo hi", opts)
	if !plan.EgressProxy {
		t.Fatalf("bwrap plan should enable the egress proxy when an allowlist is set: %+v", plan)
	}
	enforced := plan.Seccomp && bwrapEgressEnforceable()
	if enforced {
		if !strings.Contains(plan.Note, "出口代理（强制）") || !strings.Contains(plan.Note, "仅允许连接出口代理") {
			t.Fatalf("enforced bwrap proxy note must claim enforcement: %q", plan.Note)
		}
	} else {
		if strings.Contains(plan.Note, "仅允许连接出口代理") || !strings.Contains(plan.Note, "advisory") {
			t.Fatalf("advisory bwrap proxy note must not claim only-proxy access: %q", plan.Note)
		}
	}
	if plan.Seccomp && !strings.Contains(plan.Note, "UDP") {
		t.Fatalf("bwrap proxy plan with seccomp must state UDP denial: %q", plan.Note)
	}
}
