package tools

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// registerInvokeTool adds invoke_tool to reg when proxy mode is active. It is
// called from newToolSearchTool because RegisterAll only knows about the
// tool_search constructor; invoke_tool stays absent in native mode.
func registerInvokeTool(reg *synth.ToolRegistry, guard *Guard) {
	if reg == nil || guard == nil || guard.Cfg == nil {
		return
	}
	cfg := guard.Cfg
	if toolSearchModeFor(cfg) != config.ToolSearchModeProxy {
		return
	}
	if _, exists := reg.Get("invoke_tool"); exists {
		return
	}
	if !toolAllowedByProfile(cfg, "tool_search") {
		return
	}
	if !managedRegistrationAllowed(cfg, "invoke_tool", false) {
		return
	}
	// Register the bare dispatcher (not a guardedTool): only the target's
	// guardedTool.Execute runs validation, approval, hooks, metrics, snapshots,
	// taint, audit and duplicate protection, exactly once. Leaving it unwrapped
	// also keeps ToolParallelReadOnlyAllowed false, so a dispatcher that may
	// reach mutating tools never joins a concurrent read-only batch.
	_ = reg.Register(newInvokeToolTool(reg, guard))
}

// newInvokeToolTool builds the proxy-mode dispatcher. It resolves the target
// tool from the registry and forwards the call through the target's complete
// guardedTool.Execute pipeline so schema validation, approvals, sandboxing,
// snapshots, taint, audit and duplicate protection all apply unchanged.
func newInvokeToolTool(reg *synth.ToolRegistry, guard *Guard) *simpleTool {
	return &simpleTool{
		name: "invoke_tool",
		desc: "Invoke a tool discovered through tool_search in proxy mode. Runs the target tool through the full guarded pipeline (schema validation, approval, sandbox, snapshot, taint, audit, duplicate guard).",
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"name":{"type":"string","description":"目标工具名（来自 tool_search 返回结果）"},
				"arguments":{"type":"object","description":"目标工具的完整参数对象；省略则为 {}"}
			},
			"required":["name"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			name, _ := strArg(args, "name")
			name = strings.TrimSpace(name)
			if name == "" {
				return synth.NewToolErrorResult("缺少 name 参数"), nil
			}
			if name == "invoke_tool" || name == "tool_search" {
				return synth.NewToolErrorResult("invoke_tool 不允许调用元工具：" + name), nil
			}
			if reg == nil {
				return synth.NewToolErrorResult("工具注册表不可用"), nil
			}
			target, ok := reg.Get(name)
			if !ok || target == nil {
				return synth.NewToolErrorResult("未找到工具：" + name), nil
			}
			rawArgs, errMsg := invokeToolArguments(args["arguments"])
			if errMsg != "" {
				return synth.NewToolErrorResult(errMsg), nil
			}
			gt, ok := target.(*guardedTool)
			if !ok || gt == nil {
				// Fail closed: anything not already wrapped still runs through the
				// guard (and is treated as mutating).
				gt = &guardedTool{inner: target, guard: guard}
			}
			return gt.Execute(ctx, rawArgs)
		},
	}
}

// invokeToolArguments normalizes the nested arguments value (JSON object, JSON
// string or nil) into raw JSON for the target's Execute call.
func invokeToolArguments(raw any) (json.RawMessage, string) {
	switch v := raw.(type) {
	case nil:
		return json.RawMessage(`{}`), ""
	case map[string]any:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, "arguments 无法序列化：" + err.Error()
		}
		return b, ""
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return json.RawMessage(`{}`), ""
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
			return nil, "arguments 不是合法的 JSON 对象：" + err.Error()
		}
		return json.RawMessage(trimmed), ""
	default:
		return nil, "arguments 必须是 JSON 对象"
	}
}
