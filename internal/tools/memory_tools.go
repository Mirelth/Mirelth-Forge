package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/session"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

func newMemoryReadTool(dataDir, cwd string) *simpleTool {
	return &simpleTool{
		name:     "memory_read",
		desc:     "读取跨会话长期持久记忆（global + 当前项目记忆）。",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{}}`),
		fn: func(_ context.Context, _ map[string]any) (*synth.ToolResult, error) {
			txt := session.LoadPersistentMemory(dataDir, cwd, 12000)
			if txt == "" {
				return synth.NewToolResult("(当前尚无持久化跨会话记忆)"), nil
			}
			return synth.NewToolResult(txt), nil
		},
	}
}

func newMemorySaveTool(dataDir, cwd string) *simpleTool {
	return &simpleTool{
		name:     "memory_save",
		desc:     "将关键项目约定、构建命令、排错结论或用户偏好写入跨会话长期记忆（scope: project|global）。",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"content":{"type":"string","description":"要记住的简明条目"},
				"scope":{"type":"string","enum":["project","global"],"description":"project（默认）或 global"}
			},
			"required":["content"]
		}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			content, _ := strArg(args, "content")
			if strings.TrimSpace(content) == "" {
				return synth.NewToolErrorResult("缺少 content 参数"), nil
			}
			scope, _ := strArg(args, "scope")
			if scope == "" {
				scope = "project"
			}
			target, err := session.AppendPersistentMemory(dataDir, cwd, scope, content)
			if err != nil {
				return synth.NewToolErrorResult("保存记忆失败：" + err.Error()), nil
			}
			return synth.NewToolResult(fmt.Sprintf("✓ 已写入 %s 长期记忆：%s", scope, target)), nil
		},
	}
}
