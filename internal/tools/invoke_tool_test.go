package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func newProxyGuard(t *testing.T, root string, mode config.Mode, approval config.ApprovalMode) (*config.Config, *Guard, *synth.ToolRegistry) {
	t.Helper()
	cfg := config.Load(config.Overrides{
		Provider:       "demo",
		Cwd:            root,
		DataDir:        root,
		Mode:           mode,
		Approval:       approval,
		ToolSearchMode: config.ToolSearchModeProxy,
	})
	guard := &Guard{
		Cfg:    &cfg,
		Policy: security.NewPolicy(cfg.Approval),
		Locks:  synth.NewFileLockManager(),
		Audit:  security.NewAuditLogger(root),
		Tasks:  NewTaskManager(),
		Todos:  NewTodoStore(),
	}
	reg, err := RegisterAll(&cfg, guard, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &cfg, guard, reg
}

func readAuditEntries(t *testing.T, root string) []security.AuditEntry {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "audit.jsonl"))
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	var out []security.AuditEntry
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry security.AuditEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("parse audit line %q: %v", line, err)
		}
		out = append(out, entry)
	}
	return out
}

func TestInvokeToolRejectsUnapprovedMCPWriteWithAudit(t *testing.T) {
	root := t.TempDir()
	_, guard, reg := newProxyGuard(t, root, config.ModeBuild, config.ApprovalWrites)
	approvals := 0
	guard.Confirm = func(ApprovalPrompt) ApprovalChoice {
		approvals++
		return ChoiceNo
	}
	executed := 0
	mcpWrite := &simpleTool{
		name:     "mcp__github__create_issue",
		desc:     "Create a new issue in a GitHub repository.",
		readOnly: false,
		params:   json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"}},"required":["title"]}`),
		fn: func(context.Context, map[string]any) (*synth.ToolResult, error) {
			executed++
			return synth.NewToolResult("created"), nil
		},
	}
	if err := reg.Register(&guardedTool{inner: mcpWrite, readOnly: false, guard: guard}); err != nil {
		t.Fatal(err)
	}

	invoke, ok := reg.Get("invoke_tool")
	if !ok {
		t.Fatal("invoke_tool missing in proxy mode")
	}
	raw, _ := json.Marshal(map[string]any{
		"name":      "mcp__github__create_issue",
		"arguments": map[string]any{"title": "bug"},
	})
	res, err := invoke.Execute(context.Background(), raw)
	if err != nil || res == nil {
		t.Fatalf("invoke_tool returned %v %+v", err, res)
	}
	if !res.IsError || !strings.Contains(res.Content, "用户拒绝") {
		t.Fatalf("unapproved MCP write should be denied by approval pipeline, got: %+v", res)
	}
	if executed != 0 {
		t.Fatalf("denied MCP tool executed %d times", executed)
	}
	if approvals == 0 {
		t.Fatal("approval prompt was never invoked for guarded MCP tool")
	}

	entries := readAuditEntries(t, root)
	foundDenied := false
	for _, entry := range entries {
		if entry.Tool == "mcp__github__create_issue" && entry.Decision == "ask" && entry.UserChoice == string(ChoiceNo) && entry.IsError {
			foundDenied = true
		}
	}
	if !foundDenied {
		t.Fatalf("audit log missing denied mcp__github__create_issue entry: %+v", entries)
	}
}

func TestInvokeToolPlanModeBlocksWriteAndAudits(t *testing.T) {
	root := t.TempDir()
	_, guard, reg := newProxyGuard(t, root, config.ModePlan, config.ApprovalWrites)
	guard.Confirm = func(ApprovalPrompt) ApprovalChoice { return ChoiceYes }

	invoke, _ := reg.Get("invoke_tool")
	target := filepath.Join(root, "should-not-exist.txt")
	raw, _ := json.Marshal(map[string]any{
		"name": "write_file",
		"arguments": map[string]any{
			"path":    target,
			"content": "blocked",
		},
	})
	res, err := invoke.Execute(context.Background(), raw)
	if err != nil || res == nil {
		t.Fatalf("invoke_tool returned %v %+v", err, res)
	}
	if !res.IsError || !strings.Contains(res.Content, "Plan") {
		t.Fatalf("Plan-mode write via invoke_tool should be blocked, got: %+v", res)
	}
	if _, statErr := os.Stat(target); !os.IsNotExist(statErr) {
		t.Fatalf("Plan-mode write created target file: %v", statErr)
	}

	entries := readAuditEntries(t, root)
	foundBlocked := false
	for _, entry := range entries {
		if entry.Tool == "write_file" && entry.Decision == "plan_blocked" && entry.IsError {
			foundBlocked = true
		}
	}
	if !foundBlocked {
		t.Fatalf("audit log missing plan_blocked write_file entry: %+v", entries)
	}
}

func TestInvokeToolTargetSchemaValidationAndMetaRejection(t *testing.T) {
	root := t.TempDir()
	_, _, reg := newProxyGuard(t, root, config.ModeBuild, config.ApprovalWrites)
	invoke, _ := reg.Get("invoke_tool")

	raw, _ := json.Marshal(map[string]any{"name": "write_file", "arguments": map[string]any{}})
	res, err := invoke.Execute(context.Background(), raw)
	if err != nil || res == nil || !res.IsError {
		t.Fatalf("missing required target field should fail target schema validation: %v %+v", err, res)
	}
	if !strings.Contains(res.Content, "参数校验失败") {
		t.Fatalf("expected target schema validation error, got: %s", res.Content)
	}

	for _, blocked := range []string{"invoke_tool", "tool_search", "does_not_exist"} {
		raw, _ := json.Marshal(map[string]any{"name": blocked})
		res, err := invoke.Execute(context.Background(), raw)
		if err != nil || res == nil || !res.IsError {
			t.Fatalf("invoke_tool(%q) should be rejected: %v %+v", blocked, err, res)
		}
	}

	raw, _ = json.Marshal(map[string]any{"name": "read_file", "arguments": "{not json"})
	res, err = invoke.Execute(context.Background(), raw)
	if err != nil || res == nil || !res.IsError {
		t.Fatalf("malformed arguments should be rejected: %v %+v", err, res)
	}
}

func TestInvokeToolRunsTargetPipelineExactlyOnce(t *testing.T) {
	root := t.TempDir()
	cfg, guard, reg := newProxyGuard(t, root, config.ModeBuild, config.ApprovalAll)
	if err := os.WriteFile(filepath.Join(cfg.Cwd, "hello.txt"), []byte("proxy-once\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	approvals := 0
	guard.Confirm = func(ApprovalPrompt) ApprovalChoice {
		approvals++
		return ChoiceYes
	}
	invoke, ok := reg.Get("invoke_tool")
	if !ok {
		t.Fatal("invoke_tool missing in proxy mode")
	}
	raw, _ := json.Marshal(map[string]any{
		"name":      "read_file",
		"arguments": map[string]any{"path": "hello.txt"},
	})
	res, err := invoke.Execute(context.Background(), raw)
	if err != nil || res == nil || res.IsError {
		t.Fatalf("invoke_tool(read_file) failed: %v %+v", err, res)
	}
	if !strings.Contains(res.Content, "proxy-once") {
		t.Fatalf("target output missing: %s", res.Content)
	}
	if approvals != 1 {
		t.Fatalf("approval prompts = %d, want exactly 1 (target only)", approvals)
	}
	if traj := guard.TrajectorySnapshot(); traj.ToolCalls != 1 {
		t.Fatalf("ToolCalls = %d, want exactly 1", traj.ToolCalls)
	}
	entries := readAuditEntries(t, root)
	if len(entries) != 1 {
		t.Fatalf("audit entries = %d, want exactly 1 target entry: %+v", len(entries), entries)
	}
	if entries[0].Tool != "read_file" {
		t.Fatalf("audit entry tool = %q, want read_file (no outer invoke_tool entry)", entries[0].Tool)
	}
}

func TestInvokeToolMutatingTargetsNotReadOnlyInBatch(t *testing.T) {
	root := t.TempDir()
	_, _, reg := newProxyGuard(t, root, config.ModeBuild, config.ApprovalWrites)
	invoke, ok := reg.Get("invoke_tool")
	if !ok {
		t.Fatal("invoke_tool missing in proxy mode")
	}
	for _, target := range []string{"write_file", "edit_file", "bash", "read_file", "grep"} {
		raw, _ := json.Marshal(map[string]any{
			"name":      target,
			"arguments": map[string]any{"path": "x.txt"},
		})
		if ToolParallelReadOnlyAllowed(invoke, raw) {
			t.Fatalf("invoke_tool targeting %s must not be treated as parallel read-only", target)
		}
	}
}
