package tools

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

const testP22SearchSchema = `{
	"type":"object",
	"properties":{
		"path":{"type":"string","description":"搜索目录"},
		"limit":{"type":"integer"},
		"output_mode":{"type":"string","enum":["content","files_with_matches","count"]},
		"tags":{"type":"array","items":{"type":"string"}}
	},
	"required":["path"]
}`

func newP22ValidationTool(guard *Guard, schema string, runs *int32) *guardedTool {
	return &guardedTool{
		readOnly: true,
		guard:    guard,
		inner: &simpleTool{
			name:   "p22_probe",
			params: json.RawMessage(schema),
			fn: func(_ context.Context, _ map[string]any) (*synth.ToolResult, error) {
				if runs != nil {
					atomic.AddInt32(runs, 1)
				}
				return synth.NewToolResult("ok"), nil
			},
		},
	}
}

func execP22Tool(t *testing.T, tool *guardedTool, args map[string]any) *synth.ToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	res, err := tool.Execute(context.Background(), raw)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	return res
}

func TestP22SchemaValidationMissingRequiredField(t *testing.T) {
	guard := newP18Guard(t)
	var runs int32
	tool := newP22ValidationTool(guard, testP22SearchSchema, &runs)
	res := execP22Tool(t, tool, map[string]any{"limit": 5})
	if !res.IsError {
		t.Fatalf("expected missing required error, got %+v", res)
	}
	for _, want := range []string{"p22_probe", "缺少 path 参数", "string", `"path":"path/to/file.go"`, "重新调用"} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("missing %q in:\n%s", want, res.Content)
		}
	}
	if got := atomic.LoadInt32(&runs); got != 0 {
		t.Fatalf("invalid args must not reach the inner tool, ran %d times", got)
	}
}

func TestP22SchemaValidationWrongType(t *testing.T) {
	guard := newP18Guard(t)
	var runs int32
	tool := newP22ValidationTool(guard, testP22SearchSchema, &runs)
	res := execP22Tool(t, tool, map[string]any{"path": "src", "limit": "five"})
	if !res.IsError {
		t.Fatalf("expected type error, got %+v", res)
	}
	for _, want := range []string{`"limit"`, "类型错误", "期望 integer", "string", `"limit":1`, "重新调用"} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("missing %q in:\n%s", want, res.Content)
		}
	}
	if got := atomic.LoadInt32(&runs); got != 0 {
		t.Fatalf("wrong-typed args must not reach the inner tool, ran %d times", got)
	}
}

func TestP22SchemaValidationInvalidEnum(t *testing.T) {
	guard := newP18Guard(t)
	var runs int32
	tool := newP22ValidationTool(guard, testP22SearchSchema, &runs)
	res := execP22Tool(t, tool, map[string]any{"path": "src", "output_mode": "verbose"})
	if !res.IsError {
		t.Fatalf("expected enum error, got %+v", res)
	}
	for _, want := range []string{`"output_mode"`, "取值非法", `"content"`, `"files_with_matches"`, `"count"`, `"verbose"`, `"output_mode":"content"`} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("missing %q in:\n%s", want, res.Content)
		}
	}
	if got := atomic.LoadInt32(&runs); got != 0 {
		t.Fatalf("invalid enum must not reach the inner tool, ran %d times", got)
	}
}

func TestP22SchemaValidationArrayItemAndNestedTypes(t *testing.T) {
	guard := newP18Guard(t)
	var runs int32
	tool := newP22ValidationTool(guard, testP22SearchSchema, &runs)
	res := execP22Tool(t, tool, map[string]any{"path": "src", "tags": []any{"ok", 42}})
	if !res.IsError {
		t.Fatalf("expected array item type error, got %+v", res)
	}
	for _, want := range []string{`"tags[1]"`, "期望 string", "integer", `{"tags":"example"}`} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("missing %q in:\n%s", want, res.Content)
		}
	}
	if strings.Contains(res.Content, `"1":"example"`) {
		t.Fatalf("array-item example must use root field name, got:\n%s", res.Content)
	}
	if got := atomic.LoadInt32(&runs); got != 0 {
		t.Fatalf("invalid array item must not run inner tool, ran %d times", got)
	}
}

func TestP22SchemaValidationSpawnAgentTasksOneOf(t *testing.T) {
	guard := newP18Guard(t)
	schema := newSpawnAgentTool(guard).Parameters()
	if msg := validateToolArguments("spawn_agent", schema, map[string]any{"tasks": []any{123}}); msg == "" {
		t.Fatal("spawn_agent.tasks oneOf should reject numeric item")
	} else {
		for _, want := range []string{`"tasks[0]"`, "类型错误", "string | object", "integer", `{"tasks":"example"}`} {
			if !strings.Contains(msg, want) {
				t.Fatalf("missing %q in:\n%s", want, msg)
			}
		}
	}
	if msg := validateToolArguments("spawn_agent", schema, map[string]any{
		"tasks": []any{"inspect auth flow", map[string]any{"task": "trace config loading", "role": "explorer"}},
	}); msg != "" {
		t.Fatalf("valid tasks should pass oneOf validation, got:\n%s", msg)
	}

	var runnerCalls int32
	guard.SubagentRunner = func(context.Context, []string) ([]string, error) {
		atomic.AddInt32(&runnerCalls, 1)
		return []string{"ok"}, nil
	}
	tool := &guardedTool{inner: newSpawnAgentTool(guard), readOnly: true, guard: guard}
	res := execP22Tool(t, tool, map[string]any{"tasks": []any{123}})
	if !res.IsError || !strings.Contains(res.Content, `"tasks[0]"`) || !strings.Contains(res.Content, "string | object") {
		t.Fatalf("guarded spawn_agent should reject wrong-typed task item, got %+v", res)
	}
	if got := atomic.LoadInt32(&runnerCalls); got != 0 {
		t.Fatalf("invalid spawn_agent args must not dispatch subagents, ran %d times", got)
	}
}

func TestP22SchemaValidationValidArgsReachInnerTool(t *testing.T) {
	guard := newP18Guard(t)
	var runs int32
	tool := newP22ValidationTool(guard, testP22SearchSchema, &runs)
	res := execP22Tool(t, tool, map[string]any{
		"path":        "src",
		"limit":       10,
		"output_mode": "content",
		"tags":        []any{"a", "b"},
	})
	if res.IsError || res.Content != "ok" {
		t.Fatalf("valid args should execute normally, got %+v", res)
	}
	if got := atomic.LoadInt32(&runs); got != 1 {
		t.Fatalf("inner tool ran %d times, want 1", got)
	}
}

func TestP22SchemaValidationRejectsMalformedJSON(t *testing.T) {
	guard := newP18Guard(t)
	var runs int32
	tool := newP22ValidationTool(guard, testP22SearchSchema, &runs)
	res, err := tool.Execute(context.Background(), json.RawMessage(`{not-json`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "不是合法的 JSON 对象") {
		t.Fatalf("expected JSON parse error, got %+v", res)
	}
	if got := atomic.LoadInt32(&runs); got != 0 {
		t.Fatalf("malformed JSON must not run inner tool, ran %d times", got)
	}
}

func TestP22EditFileSchemaGuardsMissingNewStr(t *testing.T) {
	guard := newP18Guard(t)
	tool := &guardedTool{inner: newEditFileTool(guard.Cfg.Cwd, guard), guard: guard}
	res := execP22Tool(t, tool, map[string]any{"path": "a.go", "old_str": "x"})
	if !res.IsError {
		t.Fatalf("expected missing new_str validation error, got %+v", res)
	}
	for _, want := range []string{"缺少 new_str 参数", "string", `"new_str":"new text line"`} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("missing %q in:\n%s", want, res.Content)
		}
	}
}

func TestP22SpawnAgentDescriptionIncludesLargeRepoGuidance(t *testing.T) {
	guard := newP18Guard(t)
	tool := &guardedTool{inner: newSpawnAgentTool(guard), readOnly: true, guard: guard}
	desc := tool.Description()
	for _, want := range []string{"大仓只读探索触发准则", "role=\"explorer\"", "只读工具", "≤15 行", "不得粘贴整文件"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("spawn_agent description missing %q:\n%s", want, desc)
		}
	}
}
