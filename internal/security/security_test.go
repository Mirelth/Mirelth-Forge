package security

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestResolveWithin(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	outside := filepath.Join(root, "secret.txt")
	if err := os.MkdirAll(filepath.Join(cwd, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveWithin(cwd, "../secret.txt"); err == nil {
		t.Fatal("expected ../ escape to fail")
	}
	if _, err := ResolveWithin(cwd, outside); err == nil {
		t.Fatal("expected absolute escape to fail")
	}
	p, err := ResolveWithin(cwd, "sub/newfile.txt")
	if err != nil {
		t.Fatalf("expected valid path, got %v", err)
	}
	if !strings.HasSuffix(p, filepath.Join("sub", "newfile.txt")) {
		t.Fatalf("unexpected resolved path: %s", p)
	}
}

func TestResolveWithinCanonicalAbsolutePath(t *testing.T) {
	root := t.TempDir()
	realWork := filepath.Join(root, "real-work")
	outside := filepath.Join(root, "outside.txt")
	if err := os.MkdirAll(filepath.Join(realWork, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkWork := filepath.Join(root, "link-work")
	if err := os.Symlink(realWork, linkWork); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	got, err := ResolveWithin(linkWork, filepath.Join(realWork, "sub", "new.txt"))
	if err != nil {
		t.Fatalf("expected canonical absolute path inside cwd to succeed: %v", err)
	}
	want := filepath.Join(linkWork, "sub", "new.txt")
	if got != want {
		t.Fatalf("ResolveWithin = %q, want %q", got, want)
	}
	if _, err := ResolveWithin(linkWork, outside); err == nil {
		t.Fatal("expected absolute path outside real cwd to fail")
	}
}

func TestShellParseAndReadOnly(t *testing.T) {
	if !AnalyzeCommand(`echo "$(rm -rf .)"`, "linux").HasOperators {
		t.Fatal("expected POSIX $(...) inside double quotes to be detected as operator")
	}
	if !BashNeedsSnapshot("git diff --output=out.patch") {
		t.Fatal("expected git diff --output to require snapshot")
	}
	if !BashNeedsSnapshot("env FOO=1 rm -rf x") {
		t.Fatal("expected env to require snapshot")
	}
	if !BashNeedsSnapshot("fd -x rm") {
		t.Fatal("expected fd -x to require snapshot")
	}
	if BashNeedsSnapshot("git -C . status --short") {
		t.Fatal("expected git -C . status to be read-only")
	}
	if AnalyzeCommand("echo '& calc'", "windows").HasOperators == false {
		t.Fatal("expected cmd.exe single quote to not shield &")
	}

	cwd := t.TempDir()
	_ = os.WriteFile(filepath.Join(cwd, "main.go"), []byte("package main\n"), 0o644)
	if !BashReadOnlyInCwd("cat main.go", cwd) {
		t.Fatal("expected relative cat main.go inside cwd to be read-only")
	}
	if !BashReadOnlyInCwd("git -C . status", cwd) {
		t.Fatal("expected git -C . status inside cwd to be read-only")
	}
	for _, escapeCmd := range []string{
		"cat ../secret.txt",
		"cat /etc/passwd",
		"cat ~/.ssh/id_rsa",
		"git -C .. status",
		`cat C:\Windows\win.ini`,
		"rg -f /etc/passwd foo",
		"rg --file=/etc/passwd foo",
		"rg --ignore-file=/etc/passwd foo",
		"rg -e foo /etc/passwd",
		"file -f /etc/passwd",
		"wc --files0-from=/etc/passwd",
		"git diff --no-index /etc/passwd /dev/null",
		"git show HEAD:../../../etc/passwd",
	} {
		if BashReadOnlyInCwd(escapeCmd, cwd) {
			t.Fatalf("expected %q outside cwd to NOT be read-only", escapeCmd)
		}
	}
	for _, safeCmd := range []string{
		`rg "/api/v1" main.go`,
		`rg "a..b" main.go`,
		`rg -e "foo" main.go`,
		`head -n 20 main.go`,
		`git -C . status`,
	} {
		if !BashReadOnlyInCwd(safeCmd, cwd) {
			t.Fatalf("expected %q inside cwd to be read-only", safeCmd)
		}
	}
}

func TestPersistentApprovalAndTrust(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "home")
	_ = os.MkdirAll(filepath.Join(cwd, ".forge"), 0o755)
	_ = os.MkdirAll(dataDir, 0o755)
	cfg := config.Config{Cwd: cwd, DataDir: dataDir, Approval: config.ApprovalWrites}

	if RuleFor("apply_patch", map[string]any{"path": "a.go"}) != nil {
		t.Fatal("apply_patch should never produce memorizable rule")
	}
	if r := RuleFor("git", map[string]any{}); r == nil {
		// ok
	}
	if r := RuleFor("bash", map[string]any{"command": "git -C . status"}); r == nil || r.Pattern != "git -C . status" {
		t.Fatalf("expected exact git rule with option, got %+v", r)
	}
	if r := RuleFor("bash", map[string]any{"command": `python -c "print(1)"`}); r == nil || r.Pattern != `python -c "print(1)"` {
		t.Fatalf("expected exact rule for flagged interpreter command, got %+v", r)
	}
	if r := RuleFor("bash", map[string]any{"command": "python -c print(1)"}); r != nil {
		t.Fatalf("unquoted cmd grouping parens should not produce memorizable rule, got %+v", r)
	}
	if RuleFor("spawn_agent", map[string]any{"role": "coder", "task": "edit"}) != nil {
		t.Fatal("spawn_agent should never produce memorizable rule")
	}

	// Untrusted project permissions must not auto-load
	projFile := filepath.Join(cwd, ".forge", "permissions.json")
	_ = os.WriteFile(projFile, []byte(`{"rules":[{"tool":"bash","pattern":"npm test*"}]}`), 0o600)

	pol := NewPolicy(config.ApprovalWrites)
	if !pol.LoadPersistent(cfg) {
		t.Fatal("expected untrusted project permissions to report skippedProject=true")
	}
	if pol.Matches("bash", map[string]any{"command": "npm test"}) {
		t.Fatal("untrusted project rule must not match")
	}

	if !TrustProjectPermissions(cfg) {
		t.Fatal("TrustProjectPermissions failed")
	}
	pol2 := NewPolicy(config.ApprovalWrites)
	if pol2.LoadPersistent(cfg) {
		t.Fatal("expected trusted project permissions to load")
	}
	if !pol2.Matches("bash", map[string]any{"command": "npm test"}) {
		t.Fatal("trusted project rule should match")
	}

	// Tampering with project permissions invalidates trust
	_ = os.WriteFile(projFile, []byte(`{"rules":[{"tool":"bash","pattern":"rm*"}]}`), 0o600)
	if ProjectPermissionsTrusted(cfg) {
		t.Fatal("modified permissions.json must invalidate trust")
	}

	// Global rule save & reload
	if err := SavePersistentRule(cfg, ScopeGlobal, ApprovalRule{Tool: "write", Pattern: "src/**"}); err != nil {
		t.Fatalf("SavePersistentRule: %v", err)
	}
	pol3 := NewPolicy(config.ApprovalWrites)
	pol3.LoadPersistent(cfg)
	if !pol3.Matches("write_file", map[string]any{"path": "src/main.go"}) {
		t.Fatal("saved global write rule should match after reload")
	}
	if pol3.Matches("write_file", map[string]any{"path": "src/../other/main.go"}) {
		t.Fatal("path traversal must not match src/**")
	}

	// 3-state precedence: Deny > Ask > Allow + web_fetch domain policy
	triPol := NewPolicy(config.ApprovalWrites)
	rAllow, err := ParseRule("allow:web_fetch:*.github.com")
	if err != nil {
		t.Fatal(err)
	}
	rAsk, _ := ParseRule("ask:web_fetch:api.github.com")
	rDeny, _ := ParseRule("deny:web_fetch:evil.github.com")
	triPol.Remember(*rAllow)
	triPol.Remember(*rAsk)
	triPol.Remember(*rDeny)
	if dec, _ := triPol.Evaluate("web_fetch", map[string]any{"url": "https://docs.github.com/a"}, true); dec != DecisionAllow {
		t.Fatalf("expected allow for docs.github.com, got %v", dec)
	}
	if dec, _ := triPol.Evaluate("web_fetch", map[string]any{"url": "https://api.github.com/user"}, true); dec != DecisionAsk {
		t.Fatalf("expected ask override for api.github.com, got %v", dec)
	}
	if dec, _ := triPol.Evaluate("web_fetch", map[string]any{"url": "https://evil.github.com/x"}, true); dec != DecisionDeny {
		t.Fatalf("expected deny precedence for evil.github.com, got %v", dec)
	}
}

func TestWASMSandboxGateAndExecution(t *testing.T) {
	ctx := context.Background()
	priv, pub, err := synth.WASMGenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	_, otherPub, err := synth.WASMGenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	wasmBytes := BuildSampleAuditWASM()
	sig, _, err := synth.WASMSignWASM(wasmBytes, priv)
	if err != nil {
		t.Fatal(err)
	}

	host := NewWASMHost(pub)
	defer host.Close()

	// 1. Untrusted public key rejected
	untrustedMeta := synth.WASMToolMetadata{
		Name: "bad_key", Version: "1.0.0", ExecuteFunc: "tool_execute",
		Parameters: json.RawMessage(`{"type":"object"}`),
		Signature:  sig, PublicKey: otherPub,
	}
	if _, err := host.LoadSignedTool(ctx, untrustedMeta, wasmBytes); err == nil {
		t.Fatal("expected untrusted public key to be rejected")
	}

	// 2. Tampered WASM rejected
	tampered := append([]byte(nil), wasmBytes...)
	tampered[len(tampered)-1] ^= 0xff
	tamperedMeta := synth.WASMToolMetadata{
		Name: "tampered", Version: "1.0.0", ExecuteFunc: "tool_execute",
		Parameters: json.RawMessage(`{"type":"object"}`),
		Signature:  sig, PublicKey: pub,
	}
	if _, err := host.LoadSignedTool(ctx, tamperedMeta, tampered); err == nil {
		t.Fatal("expected tampered WASM bytes to be rejected")
	}

	// 3. Valid signed WASM executes inside wazero sandbox
	validMeta := synth.WASMToolMetadata{
		Name: "wasm_audit_probe", Description: "audit", Version: "1.0.0",
		ExecuteFunc: "tool_execute", Parameters: json.RawMessage(`{"type":"object"}`),
		Signature: sig, PublicKey: pub,
	}
	tool, err := host.LoadSignedTool(ctx, validMeta, wasmBytes)
	if err != nil {
		t.Fatalf("LoadSignedTool failed: %v", err)
	}
	res, err := tool.Execute(ctx, json.RawMessage(`{"ok":true}`))
	if err != nil || res.IsError || !strings.Contains(res.Content, "wasm-audit-digest:checksum=") {
		t.Fatalf("unexpected WASM execution result: res=%+v err=%v", res, err)
	}
}

func TestSandboxSensitivePathsAndWASMTrustDir(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "home")
	wasmDir := filepath.Join(cwd, ".forge", "wasm")
	_ = os.MkdirAll(wasmDir, 0o755)
	_ = os.MkdirAll(dataDir, 0o755)

	prof := SeatbeltProfile(SandboxOptions{Cwd: cwd, DataDir: dataDir})
	if !strings.Contains(prof, `(deny file-read*`) || !strings.Contains(prof, "credentials.json") {
		t.Fatalf("expected SeatbeltProfile to deny sensitive credential reads, got:\n%s", prof)
	}

	priv, pub, err := synth.WASMGenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	wasmBytes := BuildSampleAuditWASM()
	sig, _, err := synth.WASMSignWASM(wasmBytes, priv)
	if err != nil {
		t.Fatal(err)
	}
	meta := synth.WASMToolMetadata{
		Name: "dir_audit", Description: "dir audit", Version: "1.0.0",
		ExecuteFunc: "tool_execute", Parameters: json.RawMessage(`{"type":"object"}`),
		Signature: sig, PublicKey: pub,
	}
	metaBytes, _ := json.Marshal(meta)
	_ = os.WriteFile(filepath.Join(wasmDir, "dir_audit.wasm"), wasmBytes, 0o644)
	_ = os.WriteFile(filepath.Join(wasmDir, "dir_audit.meta.json"), metaBytes, 0o644)

	if notice := PendingWASMNotice(dataDir, wasmDir); notice == "" {
		t.Fatal("expected PendingWASMNotice before trusting")
	}

	names, fps, err := TrustProjectWASMDir(dataDir, wasmDir)
	if err != nil || len(names) != 1 || len(fps) != 1 {
		t.Fatalf("TrustProjectWASMDir failed: names=%v fps=%v err=%v", names, fps, err)
	}
	if notice := PendingWASMNotice(dataDir, wasmDir); notice != "" {
		t.Fatalf("expected no pending notice after trust, got %q", notice)
	}

	keys, recs := LoadTrustedWASMKeys(dataDir)
	if len(keys) != 1 || len(recs) != 1 {
		t.Fatalf("expected 1 persisted WASM key, got keys=%d recs=%d", len(keys), len(recs))
	}
	host := NewWASMHost(keys...)
	defer host.Close()
	loaded, errs := host.LoadFromDir(context.Background(), wasmDir)
	if len(loaded) != 1 || len(errs) != 0 {
		t.Fatalf("expected trusted WASM tool loaded from dir, got loaded=%v errs=%v", loaded, errs)
	}
}

func TestH01WriteToolsApprovalCoverage(t *testing.T) {
	for _, tool := range []string{"multi_edit", "lsp_rename", "lsp_code_action"} {
		if !writeTools[tool] {
			t.Fatalf("%s must be governed by write approval rules", tool)
		}
	}
	// deny:write:* must block new write tools on protected paths.
	p := NewPolicy(config.ApprovalWrites)
	for _, pat := range []string{".env", "**/*_test.go", "go.mod"} {
		p.Remember(ApprovalRule{Tool: "write", Pattern: pat, Label: "deny:write:" + pat, Effect: EffectDeny})
	}
	cases := []struct {
		tool string
		args map[string]any
	}{
		{"write_file", map[string]any{"path": ".env"}},
		{"edit_file", map[string]any{"path": "pkg/foo_test.go"}},
		{"multi_edit", map[string]any{"path": "pkg/foo_test.go"}},
		{"lsp_rename", map[string]any{"path": "go.mod"}},
		{"lsp_code_action", map[string]any{"path": "pkg/foo_test.go"}},
	}
	for _, tc := range cases {
		dec, _ := p.Evaluate(tc.tool, tc.args, false)
		if dec != DecisionDeny {
			t.Errorf("%s on %v: got %v, want deny", tc.tool, tc.args["path"], dec)
		}
	}
	// Worktree write:** auto-allow must apply to new write tools too.
	wt := NewPolicy(config.ApprovalWrites)
	wt.Remember(ApprovalRule{Tool: "write", Pattern: "**", Label: "write:**", Scope: ScopeSession})
	for _, tc := range cases {
		dec, _ := wt.Evaluate(tc.tool, tc.args, false)
		if dec != DecisionAllow {
			t.Errorf("worktree %s on %v: got %v, want allow", tc.tool, tc.args["path"], dec)
		}
	}
	// Outside-workspace writes still require approval.
	dec, _ := wt.Evaluate("multi_edit", map[string]any{"path": "../escape.txt"}, false)
	if dec != DecisionAsk {
		t.Errorf("outside-workspace multi_edit: got %v, want ask", dec)
	}
}

func TestH06WASMToolCapabilityReadOnly(t *testing.T) {
	ctx := context.Background()
	priv, pub, err := synth.WASMGenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	wasmBytes := BuildSampleAuditWASM()
	sig, _, err := synth.WASMSignWASM(wasmBytes, priv)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	meta := map[string]any{
		"name": "ro_audit", "description": "ro", "version": "1.0.0",
		"execute_func": "tool_execute", "parameters": json.RawMessage(`{"type":"object"}`),
		"signature": sig, "public_key": pub, "read_only": true,
	}
	metaBytes, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(dir, "ro_audit.wasm"), wasmBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ro_audit.meta.json"), metaBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	host := NewWASMHost(pub)
	defer host.Close()
	loaded, errs := host.LoadFromDir(ctx, dir)
	if len(loaded) != 1 || len(errs) != 0 {
		t.Fatalf("LoadFromDir: loaded=%v errs=%v", loaded, errs)
	}
	ro, ok := host.Tools[0].(interface{ IsReadOnly() bool })
	if !ok || !ro.IsReadOnly() {
		t.Fatalf("declared read_only WASM tool must report IsReadOnly()=true")
	}
	// Default (no capability declaration) must be treated as mutating.
	tool, err := host.LoadSignedTool(ctx, synth.WASMToolMetadata{
		Name: "rw_audit", Version: "1.0.0", ExecuteFunc: "tool_execute",
		Parameters: json.RawMessage(`{"type":"object"}`), Signature: sig, PublicKey: pub,
	}, wasmBytes)
	if err != nil {
		t.Fatal(err)
	}
	if rw, ok := tool.(interface{ IsReadOnly() bool }); !ok || rw.IsReadOnly() {
		t.Fatalf("undeclared WASM tool must default to mutating (readOnly=false)")
	}
}
