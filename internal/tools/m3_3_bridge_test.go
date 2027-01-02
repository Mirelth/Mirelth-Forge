package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestPTCBridgeDynamicallyExposesRegistryToolsAndSchema(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	// Build a registry the same way the runtime does, then register a mock MCP
	// schema tool alongside the builtins.
	reg, err := RegisterAll(&cfg, guard, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	mock := &simpleTool{
		name:   "mcp__mock__echo",
		desc:   "mock MCP echo tool",
		params: json.RawMessage(`{"type":"object","properties":{"x":{"type":"integer"}},"required":["x"]}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			raw, _ := json.Marshal(map[string]any{"echo": args["x"], "ok": true})
			return synth.NewToolResult(string(raw)), nil
		},
	}
	if err := reg.Register(&guardedTool{inner: mock, readOnly: true, guard: guard}); err != nil {
		t.Fatal(err)
	}
	exec := newPTCExecutor(&cfg, guard)
	names := strings.Join(exec.Names(), ",")
	for _, want := range []string{"mcp__mock__echo", "repo_map", "multi_edit", "web_fetch", "lsp_rename", "read_file"} {
		if !strings.Contains(names, want) {
			t.Fatalf("PTC executor missing dynamic tool %q in %s", want, names)
		}
	}
	if strings.Contains(names, "run_code") {
		t.Fatalf("PTC executor must not bridge run_code recursively: %s", names)
	}
	if !exec.ReadOnly("mcp__mock__echo") || !exec.ReadOnly("repo_map") {
		t.Fatalf("expected dynamic read-only tools to allow parallel: mcp=%v repo_map=%v", exec.ReadOnly("mcp__mock__echo"), exec.ReadOnly("repo_map"))
	}
	if exec.ReadOnly("multi_edit") {
		t.Fatal("multi_edit must stay serial in PTC")
	}
	res := runJSPTC(context.Background(), `
const r = tools.mcp__mock__echo({x: 42});
const d = tools.describe("mcp__mock__echo");
JSON.stringify({echo: r.echo, ok: r.ok, typ: d.parameters.properties.x.type});
`, 10, exec)
	if res.IsError {
		t.Fatalf("runJSPTC error: %s", res.Content)
	}
	if !strings.Contains(res.Content, `"echo":42`) && !strings.Contains(res.Content, `echo: 42`) && !strings.Contains(res.Content, `echo=42`) {
		t.Fatalf("structured dynamic tool output missing echo: %s", res.Content)
	}
	if !strings.Contains(res.Content, "integer") {
		t.Fatalf("schema introspection missing parameter type: %s", res.Content)
	}
}
