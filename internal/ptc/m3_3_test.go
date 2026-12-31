package ptc

import (
	"context"
	"strings"
	"testing"
)

type structuredExecutor struct{}

func (structuredExecutor) Names() []string      { return []string{"mcp__mock__json"} }
func (structuredExecutor) ReadOnly(string) bool { return true }
func (structuredExecutor) ToolSchema(name string) map[string]any {
	if name != "mcp__mock__json" {
		return nil
	}
	return map[string]any{
		"name":        name,
		"description": "mock mcp tool",
		"parameters": map[string]any{
			"type":       "object",
			"properties": map[string]any{"q": map[string]any{"type": "string"}},
		},
	}
}
func (structuredExecutor) Execute(_ context.Context, _ string, _ map[string]any) ToolResult {
	return ToolResult{Content: `{"ok":true,"items":[1,2,3],"message":"structured"}`}
}

func TestStructuredJSONResultAndSchemaIntrospection(t *testing.T) {
	res, err := Run(context.Background(), `
const r = tools.mcp__mock__json({q: "x"});
const schema = tools.describe("mcp__mock__json");
const sigs = tools.signatures();
JSON.stringify({ok: r.ok, count: r.items.length, first: r.items[0], qType: schema.parameters.properties.q.type, described: schema.description, n: Object.keys(sigs).length});
`, structuredExecutor{}, Limits{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, want := range []string{`"ok":true`, `"count":3`, `"first":1`, `"qType":"string"`, "mock mcp tool", `"n":1`} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("structured output missing %q: %s", want, res.Output)
		}
	}
}
