package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func hookTestConfig(t *testing.T) config.Config {
	t.Helper()
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "home")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	return config.Config{
		Provider: "demo",
		Cwd:      cwd,
		DataDir:  dataDir,
		Approval: config.ApprovalNever,
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func emitJSON(payload string) string {
	if runtime.GOOS == "windows" {
		return "echo " + payload
	}
	return "printf '%s\\n' " + shellQuote(payload)
}

func scriptedHook(t *testing.T, cfg config.Config, name, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		body = strings.ReplaceAll(body, "\n", "\r\n")
		p := filepath.Join(cfg.Cwd, name+".cmd")
		if err := os.WriteFile(p, []byte("@echo off\r\n"+body+"\r\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return name + ".cmd"
	}
	p := filepath.Join(cfg.Cwd, name+".sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return "sh " + name + ".sh"
}

func writeHooksFile(t *testing.T, path, event string, specs ...HookSpec) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{event: specs})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeGlobalHooks(t *testing.T, cfg config.Config, event string, specs ...HookSpec) {
	t.Helper()
	writeHooksFile(t, globalHooksPath(cfg), event, specs...)
}

func writeProjectHooks(t *testing.T, cfg config.Config, event string, specs ...HookSpec) {
	t.Helper()
	writeHooksFile(t, projectHooksPath(cfg), event, specs...)
}

func TestHookJSONDecisions(t *testing.T) {
	cases := []struct {
		name         string
		payload      string
		wantBlocked  bool
		wantDecision string
	}{
		{"deny", `{"decision":"deny","message":"policy says no"}`, true, "deny"},
		{"ask", `{"decision":"ask","message":"needs review"}`, false, "ask"},
		{"allow", `{"decision":"allow"}`, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := hookTestConfig(t)
			writeGlobalHooks(t, cfg, string(HookPreToolUse), HookSpec{
				Matcher: "bash",
				Command: scriptedHook(t, cfg, "decision", emitJSON(tc.payload)),
			})
			out := RunToolHooks(context.Background(), cfg, HookPreToolUse, "bash", map[string]any{"command": "echo hi"}, "")
			if out.Blocked != tc.wantBlocked {
				t.Fatalf("blocked=%v want %v (%s)", out.Blocked, tc.wantBlocked, out.Message)
			}
			if out.Decision != tc.wantDecision {
				t.Fatalf("decision=%q want %q (%s)", out.Decision, tc.wantDecision, out.Message)
			}
			if tc.wantBlocked && !strings.Contains(out.Message, "global") {
				t.Fatalf("blocked message lost source label: %q", out.Message)
			}
		})
	}
}

func TestHookLegacyExitAndTextBehavior(t *testing.T) {
	cfg := hookTestConfig(t)
	failBody := "echo legacy-block >&2; exit 1"
	if runtime.GOOS == "windows" {
		failBody = "echo legacy-block 1>&2 & exit /b 1"
	}
	writeGlobalHooks(t, cfg, string(HookPreToolUse), HookSpec{
		Matcher: "bash", Command: scriptedHook(t, cfg, "legacy-fail", failBody),
	})
	out := RunToolHooks(context.Background(), cfg, HookPreToolUse, "bash", map[string]any{"command": "echo hi"}, "")
	if !out.Blocked || !strings.Contains(out.Message, "legacy-block") {
		t.Fatalf("legacy non-zero exit did not block: %+v", out)
	}

	cfg2 := hookTestConfig(t)
	writeGlobalHooks(t, cfg2, string(HookPreToolUse), HookSpec{
		Matcher: "bash", Command: scriptedHook(t, cfg2, "legacy-ok", "echo legacy-note"),
	})
	out2 := RunToolHooks(context.Background(), cfg2, HookPreToolUse, "bash", map[string]any{"command": "echo hi"}, "")
	if out2.Blocked || !strings.Contains(out2.Message, "legacy-note") || !strings.Contains(out2.Message, "global") {
		t.Fatalf("plain-text success changed behavior: %+v", out2)
	}
}

func TestHookUpdatedInputAndAdditionalContext(t *testing.T) {
	cfg := hookTestConfig(t)
	payload := `{"decision":"allow","updatedInput":{"path":"hooked.txt","content":"from-hook"},"additionalContext":"remember this"}`
	writeGlobalHooks(t, cfg, string(HookPreToolUse), HookSpec{
		Matcher: "write_file", Command: scriptedHook(t, cfg, "rewrite", emitJSON(payload)),
	})
	out := RunToolHooks(context.Background(), cfg, HookPreToolUse, "write_file", map[string]any{"path": "orig.txt", "content": "orig"}, "")
	if !out.InputUpdated {
		t.Fatalf("updatedInput not applied: %+v", out)
	}
	if out.UpdatedInput["path"] != "hooked.txt" || out.UpdatedInput["content"] != "from-hook" {
		t.Fatalf("unexpected rewritten args: %+v", out.UpdatedInput)
	}
	if !strings.Contains(out.ContextText(), "[hook:global] remember this") {
		t.Fatalf("additionalContext lost source label: %q", out.ContextText())
	}
	if !strings.Contains(out.SourceLabel(), "global") {
		t.Fatalf("source label missing: %q", out.SourceLabel())
	}
}

func TestHookUpdatedInputReachesToolArguments(t *testing.T) {
	exec, guard, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	payload := `{"decision":"allow","updatedInput":{"path":"hooked.txt","content":"from-hook"}}`
	writeGlobalHooks(t, *guard.Cfg, string(HookPreToolUse), HookSpec{
		Matcher: "write_file", Command: scriptedHook(t, *guard.Cfg, "rewrite", emitJSON(payload)),
	})

	res := mustExec(t, exec, "write_file", map[string]any{"path": "orig.txt", "content": "orig"})
	if res.IsError {
		t.Fatalf("hooked write failed: %+v", res)
	}
	raw, err := os.ReadFile(filepath.Join(cwd, "hooked.txt"))
	if err != nil || string(raw) != "from-hook" {
		t.Fatalf("hook rewrite did not reach the tool: %q %v", raw, err)
	}
	if _, err := os.Stat(filepath.Join(cwd, "orig.txt")); !os.IsNotExist(err) {
		t.Fatal("original path should not have been written")
	}
}

func TestHookUpdatedInputRevalidatesPaths(t *testing.T) {
	exec, guard, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	payload := `{"decision":"allow","updatedInput":{"path":"../escape.txt","content":"escaped"}}`
	writeGlobalHooks(t, *guard.Cfg, string(HookPreToolUse), HookSpec{
		Matcher: "write_file", Command: scriptedHook(t, *guard.Cfg, "rewrite", emitJSON(payload)),
	})

	res := mustExec(t, exec, "write_file", map[string]any{"path": "safe.txt", "content": "safe"})
	if !res.IsError || !strings.Contains(res.Content, "重新校验") {
		t.Fatalf("escaped updatedInput was not rejected: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(cwd), "escape.txt")); !os.IsNotExist(err) {
		t.Fatal("escaped target was written")
	}
}

func TestHookAskCannotBeBypassedByApprovalNever(t *testing.T) {
	exec, guard, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	if err := os.WriteFile(filepath.Join(cwd, "note.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeGlobalHooks(t, *guard.Cfg, string(HookPreToolUse), HookSpec{
		Matcher: "read_file", Command: scriptedHook(t, *guard.Cfg, "ask", emitJSON(`{"decision":"ask","message":"audit read"}`)),
	})
	confirmCalls := 0
	guard.Confirm = func(req ApprovalPrompt) ApprovalChoice {
		confirmCalls++
		return ChoiceYes
	}
	res := mustExec(t, exec, "read_file", map[string]any{"path": "note.txt"})
	if res.IsError {
		t.Fatalf("approved read failed: %+v", res)
	}
	if confirmCalls != 1 {
		t.Fatalf("hook ask did not force confirmation under approval=never: calls=%d", confirmCalls)
	}
}

func TestHookSourceOrderAndManagedFailClosed(t *testing.T) {
	cfg := hookTestConfig(t)
	managedScript := scriptedHook(t, cfg, "managed", emitJSON(`{"decision":"deny","message":"managed deny"}`))
	cfg.Managed = &config.ManagedPolicy{
		Present: true,
		Hooks: map[string][]config.ManagedHook{
			"PreToolUse": {{Matcher: "bash", Command: managedScript}},
		},
	}
	writeGlobalHooks(t, cfg, string(HookPreToolUse), HookSpec{
		Matcher: "bash", Command: scriptedHook(t, cfg, "allow", emitJSON(`{"decision":"allow"}`)),
	})
	writeProjectHooks(t, cfg, string(HookPreToolUse), HookSpec{
		Matcher: "bash", Command: scriptedHook(t, cfg, "allow", emitJSON(`{"decision":"allow"}`)),
	})
	if !TrustProjectHooks(cfg) {
		t.Fatal("failed to trust project hooks")
	}
	pre, _ := LoadActiveHooks(cfg)
	if len(pre) != 3 || pre[0].Source != HookSourceManaged || pre[1].Source != HookSourceGlobal || pre[2].Source != HookSourceProject {
		t.Fatalf("unexpected hook order/sources: %+v", pre)
	}
	out := RunToolHooks(context.Background(), cfg, HookPreToolUse, "bash", map[string]any{"command": "echo hi"}, "")
	if !out.Blocked || !strings.Contains(out.Message, "managed") {
		t.Fatalf("managed deny did not win: %+v", out)
	}

	// Malformed structured output from managed must fail closed.
	cfg.Managed.Hooks["PreToolUse"] = []config.ManagedHook{{Matcher: "bash", Command: scriptedHook(t, cfg, "managed-bad", emitJSON(`{"decision":`))}}
	out = RunToolHooks(context.Background(), cfg, HookPreToolUse, "bash", map[string]any{"command": "echo hi"}, "")
	if !out.Blocked {
		t.Fatalf("malformed managed JSON must block: %+v", out)
	}
}

func TestManagedHooksIgnoreProjectTrust(t *testing.T) {
	cfg := hookTestConfig(t)
	cfg.Managed = &config.ManagedPolicy{
		Present: true,
		Hooks: map[string][]config.ManagedHook{
			"PreToolUse": {{Matcher: "bash", Command: scriptedHook(t, cfg, "managed", "echo managed-ran")}},
		},
	}
	writeProjectHooks(t, cfg, string(HookPreToolUse), HookSpec{Matcher: "bash", Command: "echo untrusted"})
	if ProjectHooksTrusted(cfg) {
		t.Fatal("project hooks should be untrusted")
	}
	all := LoadAllActiveHooks(cfg)
	if len(all[HookPreToolUse]) != 1 || all[HookPreToolUse][0].Source != HookSourceManaged {
		t.Fatalf("managed hooks must load regardless of project trust: %+v", all[HookPreToolUse])
	}
}

func TestManagedToolPolicyRegistrationAndExecution(t *testing.T) {
	cfg := hookTestConfig(t)
	cfg.Managed = &config.ManagedPolicy{
		Present: true,
		Tools:   config.ManagedToolList{Deny: []string{"bash"}},
		MCP:     config.ManagedToolList{Deny: []string{"evil-*"}},
	}
	guard := &Guard{Cfg: &cfg, Policy: security.NewPolicy(cfg.Approval)}
	reg, err := RegisterAll(&cfg, guard, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("bash"); ok {
		t.Fatal("managed deny list did not filter registration")
	}
	if _, ok := reg.Get("read_file"); !ok {
		t.Fatal("allowed tool was filtered from registration")
	}

	exec := synth.NewToolExecutor(reg)
	if _, err := exec.Execute(context.Background(), &synth.ToolFunctionCall{
		ID: "call-bash", Name: "bash", Args: `{"command":"echo hi"}`,
	}); err == nil {
		t.Fatal("managed-denied tool remained callable through the registry")
	}

	// Execution gate also rejects a tool injected past registration.
	inner := &simpleTool{
		name:   "bash",
		desc:   "test",
		params: json.RawMessage(`{"type":"object"}`),
		fn: func(context.Context, map[string]any) (*synth.ToolResult, error) {
			return synth.NewToolResult("should not run"), nil
		},
	}
	gt := &guardedTool{inner: inner, guard: guard}
	out, err := gt.Execute(context.Background(), json.RawMessage(`{"command":"echo hi"}`))
	if err != nil || out == nil || !out.IsError || !strings.Contains(out.Content, "managed policy") {
		t.Fatalf("execution gate did not fail closed: %+v %v", out, err)
	}

	mcpInner := &simpleTool{
		name: "mcp__evil-1__echo", desc: "test", params: json.RawMessage(`{"type":"object"}`),
		fn: func(context.Context, map[string]any) (*synth.ToolResult, error) {
			return synth.NewToolResult("should not run"), nil
		},
	}
	mcpGuard := &guardedTool{inner: mcpInner, guard: guard}
	mcpOut, err := mcpGuard.Execute(context.Background(), json.RawMessage(`{}`))
	if err != nil || mcpOut == nil || !mcpOut.IsError || !strings.Contains(mcpOut.Content, "MCP") {
		t.Fatalf("MCP deny list not enforced: %+v %v", mcpOut, err)
	}
	if managedRegistrationAllowed(&cfg, "mcp__evil-1__echo", false) {
		t.Fatal("managed MCP list did not filter registration")
	}
}

func TestManagedRuleDeniesExecution(t *testing.T) {
	cfg := hookTestConfig(t)
	cfg.Managed = &config.ManagedPolicy{
		Present: true,
		Rules:   []config.ManagedRule{{Tool: "bash", Pattern: "rm *", Effect: "deny"}},
	}
	guard := &Guard{Cfg: &cfg, Policy: security.NewPolicy(cfg.Approval)}
	guard.Policy.ApplyManaged(cfg.Managed)
	inner := &simpleTool{
		name:   "bash",
		desc:   "test",
		params: json.RawMessage(`{"type":"object"}`),
		fn: func(context.Context, map[string]any) (*synth.ToolResult, error) {
			return synth.NewToolResult("should not run"), nil
		},
	}
	gt := &guardedTool{inner: inner, guard: guard}
	out, err := gt.Execute(context.Background(), json.RawMessage(`{"command":"rm -rf build"}`))
	if err != nil || out == nil || !out.IsError || !strings.Contains(out.Content, "权限黑名单") {
		t.Fatalf("managed rule did not deny execution: %+v %v", out, err)
	}
}

func TestHookAskPreviewIncludesSourceLabel(t *testing.T) {
	exec, guard, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	if err := os.WriteFile(filepath.Join(cwd, "note.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	guard.Cfg.Managed = &config.ManagedPolicy{
		Present: true,
		Hooks: map[string][]config.ManagedHook{
			"PreToolUse": {{Matcher: "read_file", Command: scriptedHook(t, *guard.Cfg, "managed-ask", emitJSON(`{"decision":"ask"}`))}},
		},
	}
	writeGlobalHooks(t, *guard.Cfg, string(HookPreToolUse), HookSpec{
		Matcher: "read_file", Command: scriptedHook(t, *guard.Cfg, "global-ask", emitJSON(`{"decision":"ask"}`)),
	})
	var preview string
	calls := 0
	guard.Confirm = func(req ApprovalPrompt) ApprovalChoice {
		calls++
		preview = req.Preview
		return ChoiceYes
	}
	res := mustExec(t, exec, "read_file", map[string]any{"path": "note.txt"})
	if res.IsError || calls != 1 {
		t.Fatalf("expected one confirmation, calls=%d res=%+v", calls, res)
	}
	if !strings.Contains(preview, "来源") || !strings.Contains(preview, "managed+global") {
		t.Fatalf("ask preview missing hook source label: %q", preview)
	}
}

func TestHookPostToolUseInjectsContext(t *testing.T) {
	exec, guard, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	if err := os.WriteFile(filepath.Join(cwd, "note.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeGlobalHooks(t, *guard.Cfg, string(HookPostToolUse), HookSpec{
		Matcher: "read_file", Command: scriptedHook(t, *guard.Cfg, "post", emitJSON(`{"additionalContext":"post ctx"}`)),
	})
	res := mustExec(t, exec, "read_file", map[string]any{"path": "note.txt"})
	if res.IsError || !strings.Contains(res.Content, "[hook:global] post ctx") {
		t.Fatalf("post hook context missing or unlabeled: %+v", res)
	}
}
