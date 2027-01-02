package tools

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func newP18Guard(t *testing.T) *Guard {
	t.Helper()
	cwd := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: cwd, Mode: config.ModeBuild, Yes: true})
	guard := &Guard{Cfg: &cfg, Policy: security.NewPolicy(cfg.Approval), Locks: synth.NewFileLockManager()}
	guard.ResetLastSnapshot()
	return guard
}

func newP18SyntheticTool(guard *Guard, name string, readOnly bool, runs *int32) *guardedTool {
	return &guardedTool{
		readOnly: readOnly,
		guard:    guard,
		inner: &simpleTool{
			name:     name,
			readOnly: readOnly,
			fn: func(_ context.Context, _ map[string]any) (*synth.ToolResult, error) {
				if runs != nil {
					atomic.AddInt32(runs, 1)
				}
				return synth.NewToolResult("ok"), nil
			},
		},
	}
}

func TestP18RepeatedClickAndScreenshotNotBlocked(t *testing.T) {
	exec, _, fake, _ := newComputerTestGuard(t, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })

	for i := 1; i <= 5; i++ {
		click := mustExec(t, exec, "computer_click", map[string]any{"x": 100, "y": 50})
		if click.IsError || strings.Contains(click.Content, "已阻止本次") {
			t.Fatalf("click #%d unexpectedly blocked: %+v", i, click)
		}
		shot := mustExec(t, exec, "computer_screenshot", map[string]any{})
		if shot.IsError || strings.Contains(shot.Content, "已阻止本次") {
			t.Fatalf("screenshot #%d unexpectedly blocked: %+v", i, shot)
		}
		if !strings.Contains(shot.Content, "[screenshot]") {
			t.Fatalf("screenshot #%d missing payload: %s", i, shot.Content)
		}
	}
	if fake.clicks != 5 {
		t.Fatalf("click executed %d times, want 5", fake.clicks)
	}
}

func TestP18LiveObservationToolsExemptFromDuplicateBlocking(t *testing.T) {
	for _, name := range []string{
		"task_output", "computer_screenshot", "computer_windows", "computer_ui_tree",
		"browser_screenshot", "browser_observe", "diagnostics",
	} {
		t.Run(name, func(t *testing.T) {
			if !isLiveObservationTool(name) {
				t.Fatalf("%s should be a live observation tool", name)
			}
			guard := newP18Guard(t)
			var runs int32
			tool := newP18SyntheticTool(guard, name, true, &runs)
			raw, _ := json.Marshal(map[string]any{"k": "same"})
			for i := 1; i <= 5; i++ {
				res, err := tool.Execute(context.Background(), raw)
				if err != nil {
					t.Fatalf("call %d: %v", i, err)
				}
				if res.IsError || strings.Contains(res.Content, "已阻止本次") || strings.Contains(res.Content, "重复调用提示") {
					t.Fatalf("call %d should be exempt, got %+v", i, res)
				}
			}
			if got := atomic.LoadInt32(&runs); got != 5 {
				t.Fatalf("inner executed %d times, want 5", got)
			}
		})
	}
}

func TestP18MutatingCallResetsReadOnlySignatureCounter(t *testing.T) {
	guard := newP18Guard(t)
	var readRuns int32
	readTool := newP18SyntheticTool(guard, "read_file", true, &readRuns)
	mutateTool := newP18SyntheticTool(guard, "mutate_state", false, nil)
	raw, _ := json.Marshal(map[string]any{"path": "a.txt"})

	exec := func(tool *guardedTool, args []byte) *synth.ToolResult {
		t.Helper()
		res, err := tool.Execute(context.Background(), args)
		if err != nil {
			t.Fatalf("Execute: %v", err)
		}
		return res
	}

	if res := exec(readTool, raw); res.IsError || strings.Contains(res.Content, "重复调用提示") {
		t.Fatalf("first read should pass quietly: %+v", res)
	}
	if res := exec(readTool, raw); res.IsError || !strings.Contains(res.Content, "重复调用提示") {
		t.Fatalf("second identical read should carry a hint: %+v", res)
	}
	// A successful mutation makes the earlier read counts stale.
	if res := exec(mutateTool, raw); res.IsError {
		t.Fatalf("mutating call failed: %+v", res)
	}
	res := exec(readTool, raw)
	if res.IsError || strings.Contains(res.Content, "重复调用提示") || strings.Contains(res.Content, "已阻止本次") {
		t.Fatalf("read after mutation should restart its counter: %+v", res)
	}
	if res := exec(readTool, raw); !strings.Contains(res.Content, "重复调用提示") {
		t.Fatalf("second read after mutation should hint again: %+v", res)
	}
	if res := exec(readTool, raw); !res.IsError || !strings.Contains(res.Content, "已阻止本次 read_file") {
		t.Fatalf("third read after mutation should be blocked: %+v", res)
	}
	if got := atomic.LoadInt32(&readRuns); got != 4 {
		t.Fatalf("read tool executed %d times, want 4", got)
	}
}

func TestP18TaintEscalatesComputerTypeAfterScreenshot(t *testing.T) {
	var prompts []ApprovalPrompt
	exec, guard, fake, _ := newComputerTestGuard(t, func(req ApprovalPrompt) ApprovalChoice {
		prompts = append(prompts, req)
		return ChoiceYes
	})

	shot := mustExec(t, exec, "computer_screenshot", map[string]any{})
	if shot.IsError {
		t.Fatalf("screenshot failed: %+v", shot)
	}
	if tainted, src := guard.IsTainted(); !tainted || src != "computer_screenshot" {
		t.Fatalf("screenshot should taint the session, tainted=%v src=%q", tainted, src)
	}

	typed := mustExec(t, exec, "computer_type", map[string]any{"text": "hello"})
	if typed.IsError || fake.lastText != "hello" {
		t.Fatalf("computer_type failed after escalation approve: %+v lastText=%q", typed, fake.lastText)
	}
	var escalated int
	for _, p := range prompts {
		if p.ToolName == "computer_type" && strings.Contains(p.Preview, "污点安全升级") {
			escalated++
			if !strings.Contains(p.Preview, "computer_screenshot") {
				t.Fatalf("escalation preview missing taint source: %s", p.Preview)
			}
		}
	}
	if escalated != 1 {
		t.Fatalf("expected one taint escalation prompt for computer_type, got %d (prompts=%+v)", escalated, prompts)
	}
	if m := guard.TrajectorySnapshot(); m.TaintedEscalations != 1 {
		t.Fatalf("TaintedEscalations = %d, want 1", m.TaintedEscalations)
	}
}

func TestP18TaintEscalatesComputerTypeAfterWindows(t *testing.T) {
	var prompts []ApprovalPrompt
	exec, guard, fake, _ := newComputerTestGuard(t, func(req ApprovalPrompt) ApprovalChoice {
		prompts = append(prompts, req)
		return ChoiceYes
	})

	win := mustExec(t, exec, "computer_windows", map[string]any{})
	if win.IsError {
		t.Fatalf("computer_windows failed: %+v", win)
	}
	if !strings.Contains(win.Content, `<untrusted-data source="computer_windows">`) || !strings.Contains(win.Content, "Fake Window") {
		t.Fatalf("computer_windows output should be wrapped as untrusted data: %s", win.Content)
	}
	if tainted, src := guard.IsTainted(); !tainted || src != "computer_windows" {
		t.Fatalf("computer_windows should taint the session, tainted=%v src=%q", tainted, src)
	}

	typed := mustExec(t, exec, "computer_type", map[string]any{"text": "secret"})
	if typed.IsError || fake.lastText != "secret" {
		t.Fatalf("computer_type failed after escalation approve: %+v lastText=%q", typed, fake.lastText)
	}
	var escalated int
	for _, p := range prompts {
		if p.ToolName == "computer_type" && strings.Contains(p.Preview, "污点安全升级") {
			escalated++
			if !strings.Contains(p.Preview, "computer_windows") {
				t.Fatalf("escalation preview missing window taint source: %s", p.Preview)
			}
		}
	}
	if escalated != 1 {
		t.Fatalf("expected one taint escalation prompt for computer_type, got %d (prompts=%+v)", escalated, prompts)
	}
}

func TestP18ExfilSensitiveToolCoverage(t *testing.T) {
	shouldEscalate := []string{
		"computer_click", "computer_type", "computer_key", "computer_drag", "computer_focus",
		"computer_act", "computer_program",
		"browser_click", "browser_type", "browser_program",
		"lsp_rename", "lsp_code_action", "run_code", "mcp_add_server", "web_search",
	}
	for _, name := range shouldEscalate {
		if !isExfilSensitiveTool(name, map[string]any{}, false) {
			t.Errorf("%s should be exfil-sensitive", name)
		}
	}
	if !isExfilSensitiveTool("mcp__filesystem__write_file", map[string]any{}, false) {
		t.Error("non-read-only mcp__ tool should be exfil-sensitive")
	}
	if isExfilSensitiveTool("mcp__filesystem__read_file", map[string]any{}, true) {
		t.Error("read-only mcp__ tool should not be exfil-sensitive")
	}
	for _, name := range []string{"computer_screenshot", "computer_windows", "computer_ui_tree", "browser_observe", "browser_screenshot"} {
		if isExfilSensitiveTool(name, map[string]any{}, true) {
			t.Errorf("%s should not be exfil-sensitive", name)
		}
	}
}

func TestH03MCPResourceToolsUntrustedAndManaged(t *testing.T) {
	for _, name := range []string{"mcp_read_resource", "mcp_get_prompt", "mcp_list_resources", "mcp_list_prompts", "mcp_describe_tool"} {
		if !isUntrustedSourceTool(name) {
			t.Errorf("%s must be treated as untrusted source", name)
		}
		if !isMCPPolicyTool(name) {
			t.Errorf("%s must be governed by managed MCP policy", name)
		}
	}
	cfg := &config.Config{Managed: &config.ManagedPolicy{
		Present: true,
		MCP:     config.ManagedToolList{Deny: []string{"mcp_read_resource"}},
	}}
	if denial := managedToolDenial(cfg, "mcp_read_resource"); denial == "" {
		t.Fatal("managed policy deny must block mcp_read_resource")
	}
	if denial := managedToolDenial(cfg, "mcp_get_prompt"); denial != "" {
		t.Fatalf("unrelated MCP helper should not be denied: %s", denial)
	}
}
