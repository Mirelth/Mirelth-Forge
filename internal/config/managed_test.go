package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func useManagedRoot(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := managedPolicyRootOverride
	managedPolicyRootOverride = root
	t.Cleanup(func() { managedPolicyRootOverride = old })
	return root
}

func TestLoadManagedPolicyAbsent(t *testing.T) {
	old := managedPolicyRootOverride
	managedPolicyRootOverride = filepath.Join(t.TempDir(), "missing")
	t.Cleanup(func() { managedPolicyRootOverride = old })
	if pol := LoadManagedPolicy(); pol != nil {
		t.Fatalf("missing root should load no policy, got %+v", pol)
	}
}

func TestLoadManagedPolicyMergesDocuments(t *testing.T) {
	useManagedRoot(t, map[string]string{
		managedPolicyFile: `{
			"approvalFloor": "writes",
			"forceSandbox": false,
			"tools": {"allow": ["read_*", "bash", "mcp__ok__*"], "deny": ["bash"]},
			"models": {"deny": ["gpt-4*"]},
			"mcp": {"deny": ["evil-*"]},
			"plugins": {"deny": ["sketchy"]},
			"rules": [{"tool": "bash", "pattern": "rm -rf *", "effect": "deny"}],
			"hooks": {"PreToolUse": [{"matcher": "bash", "command": "echo managed-1"}]}
		}`,
		managedPolicyFile2: `{
			"approvalFloor": "all",
			"forceSandbox": true,
			"tools": {"allow": ["read_*", "bash"], "deny": ["write_file"]},
			"rules": [{"tool": "write_file", "pattern": "*", "effect": "ask"}],
			"hooks": {"preToolUse": [{"matcher": "write_file", "command": "echo managed-2"}]}
		}`,
	})
	pol := LoadManagedPolicy()
	if pol == nil || !pol.Present || pol.FailClosed {
		t.Fatalf("unexpected policy: %+v", pol)
	}
	if pol.ApprovalFloor != ApprovalAll {
		t.Fatalf("expected strictest floor all, got %q", pol.ApprovalFloor)
	}
	if !pol.ForceSandbox {
		t.Fatal("forceSandbox must be sticky across documents")
	}
	if len(pol.Sources) != 2 {
		t.Fatalf("expected both sources, got %v", pol.Sources)
	}
	if len(pol.Tools.Allow) != 2 { // intersection
		t.Fatalf("allow lists should intersect, got %v", pol.Tools.Allow)
	}
	if len(pol.Tools.Deny) != 2 { // union
		t.Fatalf("deny lists should union, got %v", pol.Tools.Deny)
	}
	if pol.ToolAllowed("bash") || pol.ToolAllowed("write_file") || pol.ToolAllowed("grep") {
		t.Fatalf("deny/allowlist not enforced: %+v", pol.Tools)
	}
	if !pol.ToolAllowed("read_file") {
		t.Fatal("read_file should remain allowed")
	}
	if pol.ModelAllowed("gpt-4o") {
		t.Fatal("model deny list not enforced")
	}
	if !pol.ModelAllowed("claude-sonnet") {
		t.Fatal("unlisted model should be allowed")
	}
	if pol.MCPAllowed("mcp__evil-1__echo") {
		t.Fatal("MCP server deny list not enforced")
	}
	if !pol.MCPAllowed("mcp__ok__echo") {
		t.Fatal("allowed MCP server should pass")
	}
	if pol.PluginAllowed("sketchy") || !pol.PluginAllowed("review") {
		t.Fatal("plugin list not enforced")
	}
	if len(pol.Rules) != 2 {
		t.Fatalf("expected merged rules, got %+v", pol.Rules)
	}
	pre := pol.Hooks["PreToolUse"]
	if len(pre) != 2 || pre[0].Command != "echo managed-1" || pre[1].Command != "echo managed-2" {
		t.Fatalf("managed hooks not merged/canonicalized: %+v", pol.Hooks)
	}
}

func TestLoadManagedPolicyFailClosed(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
	}{
		{"invalid json", map[string]string{managedPolicyFile: `{"approvalFloor":`}},
		{"bad floor", map[string]string{managedPolicyFile: `{"approvalFloor":"sometimes"}`}},
		{"bad rule effect", map[string]string{managedPolicyFile: `{"rules":[{"tool":"bash","pattern":"*","effect":"maybe"}]}`}},
		{"bad hook event", map[string]string{managedPolicyFile: `{"hooks":{"OnEverything":[{"command":"echo x"}]}`}},
		{"empty hook command", map[string]string{managedPolicyFile: `{"hooks":{"PreToolUse":[{"matcher":"bash"}]}}`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			useManagedRoot(t, tc.files)
			pol := LoadManagedPolicy()
			if pol == nil || !pol.Present || !pol.FailClosed {
				t.Fatalf("expected fail-closed policy, got %+v", pol)
			}
			if pol.ApprovalFloor != ApprovalAll || !pol.ForceSandbox {
				t.Fatalf("fail-closed must be strictest: %+v", pol)
			}
		})
	}
}

func TestLoadManagedPolicyRejectsUnsafePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not expose POSIX directory modes")
	}
	root := useManagedRoot(t, map[string]string{managedPolicyFile: `{"approvalFloor":"all"}`})
	if err := os.Chmod(root, 0o777); err != nil {
		t.Fatal(err)
	}
	pol := LoadManagedPolicy()
	if pol == nil || !pol.FailClosed {
		t.Fatalf("world-writable root must fail closed, got %+v", pol)
	}
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, managedPolicyFile), 0o666); err != nil {
		t.Fatal(err)
	}
	pol = LoadManagedPolicy()
	if pol == nil || !pol.FailClosed {
		t.Fatalf("group/other-writable file must fail closed, got %+v", pol)
	}
}

func TestLoadManagedPolicyRejectsSymlinkedFile(t *testing.T) {
	root := useManagedRoot(t, nil)
	real := filepath.Join(t.TempDir(), "real-policy.json")
	if err := os.WriteFile(real, []byte(`{"approvalFloor":"all"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(root, managedPolicyFile)); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	pol := LoadManagedPolicy()
	if pol == nil || !pol.FailClosed || !strings.Contains(strings.Join(pol.Errors, " "), "符号链接") {
		t.Fatalf("symlinked policy must fail closed, got %+v", pol)
	}
}

func TestConfigLoadCannotBypassManagedPolicy(t *testing.T) {
	useManagedRoot(t, map[string]string{
		managedPolicyFile: `{
			"approvalFloor": "all",
			"forceSandbox": true,
			"models": {"deny": ["scripted-*"]}
		}`,
	})
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "home")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Local configuration tries to loosen both settings.
	if err := os.WriteFile(filepath.Join(dataDir, "config.json"), []byte(`{"approval":"never","sandbox":false,"model":"scripted-eval"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := Load(Overrides{
		Provider: "demo",
		Cwd:      cwd,
		DataDir:  dataDir,
		Approval: ApprovalNever,
		Yes:      true,
	})
	if cfg.Approval != ApprovalAll {
		t.Fatalf("--yes/approval=never bypassed managed floor: %q", cfg.Approval)
	}
	if !cfg.Sandbox {
		t.Fatal("config sandbox=false bypassed forceSandbox")
	}
	if cfg.Managed == nil || !cfg.Managed.Present {
		t.Fatal("managed policy missing from config")
	}
	if cfg.Model != "" || !strings.Contains(cfg.ManagedViolation, "scripted-eval") {
		t.Fatalf("denied model was not blocked: model=%q violation=%q", cfg.Model, cfg.ManagedViolation)
	}

	// A model outside the deny list is untouched.
	cfg2 := Load(Overrides{Provider: "demo", Model: "synth-demo", Cwd: cwd, DataDir: dataDir})
	if cfg2.Model != "synth-demo" || cfg2.ManagedViolation != "" {
		t.Fatalf("unrelated model should not be blocked: %q / %q", cfg2.Model, cfg2.ManagedViolation)
	}
}

func TestManagedFailClosedForcesStrictConfig(t *testing.T) {
	useManagedRoot(t, map[string]string{managedPolicyFile: `not json`})
	root := t.TempDir()
	cfg := Load(Overrides{Provider: "demo", Cwd: root, DataDir: root, Yes: true})
	if cfg.Approval != ApprovalAll || !cfg.Sandbox {
		t.Fatalf("fail-closed policy must force all+sandbox: approval=%q sandbox=%v", cfg.Approval, cfg.Sandbox)
	}
	if cfg.Managed == nil || !cfg.Managed.FailClosed {
		t.Fatal("fail-closed marker lost")
	}
}

func TestManagedPolicyNilSafety(t *testing.T) {
	var pol *ManagedPolicy
	for _, ok := range []bool{pol.ToolAllowed("bash"), pol.ModelAllowed("x"), pol.MCPAllowed("mcp__a__b"), pol.PluginAllowed("p")} {
		if !ok {
			t.Fatal("nil managed policy must allow")
		}
	}
	if pol.HasHooks() {
		t.Fatal("nil policy has no hooks")
	}
}

func TestManagedDisjointAllowlistsDenyAll(t *testing.T) {
	useManagedRoot(t, map[string]string{
		managedPolicyFile: `{
			"tools": {"allow": ["read_file"]},
			"models": {"allow": ["gpt-4o"]}
		}`,
		managedPolicyFile2: `{
			"tools": {"allow": ["grep"]},
			"models": {"allow": ["claude-sonnet-4-5"]}
		}`,
	})
	pol := LoadManagedPolicy()
	if pol == nil || !pol.Present || pol.FailClosed {
		t.Fatalf("unexpected policy: %+v", pol)
	}
	if pol.ToolAllowed("read_file") || pol.ToolAllowed("grep") || pol.ToolAllowed("bash") {
		t.Fatalf("disjoint tool allowlists must deny all, got %+v", pol.Tools)
	}
	if pol.ModelAllowed("gpt-4o") || pol.ModelAllowed("claude-sonnet-4-5") || pol.ModelAllowed("anything") {
		t.Fatalf("disjoint model allowlists must deny all, got %+v", pol.Models)
	}
}
