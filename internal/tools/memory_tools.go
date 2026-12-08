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

func newMemorySearchTool(dataDir, cwd string) *simpleTool {
	return &simpleTool{
		name:     "memory_search",
		desc:     "使用零 CGO SQLite FTS5 全文检索跨会话长期记忆（按 BM25 相关性排序，支持项目与全局记忆检索，避免截断遗漏）。",
		readOnly: true,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"query":{"type":"string","description":"检索关键词（留空则返回最近记忆）"},
				"limit":{"type":"integer","description":"最多返回条数（默认 10，最大 50）"}
			}
		}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			query, _ := strArg(args, "query")
			limit := intArg(args, "limit", 10)
			recs, err := session.SearchPersistentMemory(dataDir, cwd, query, limit)
			if err != nil {
				return synth.NewToolErrorResult("检索长期记忆失败：" + err.Error()), nil
			}
			if len(recs) == 0 {
				return synth.NewToolResult("(未检索到匹配的长期记忆)"), nil
			}
			var sb strings.Builder
			for i, r := range recs {
				if i > 0 {
					sb.WriteByte('\n')
				}
				fmt.Fprintf(&sb, "- [%s] %s", r.Scope, r.Content)
				if r.Tags != "" {
					fmt.Fprintf(&sb, " (tags: %s)", r.Tags)
				}
			}
			return synth.NewToolResult(sb.String()), nil
		},
	}
}
