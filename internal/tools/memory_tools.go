package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/session"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func newMemoryReadTool(dataDir, cwd string) *simpleTool {
	return &simpleTool{
		name:     "memory_read",
		desc:     "Read durable cross-session memory (global and current project).",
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
		desc:     "Save a durable project convention, build command, root-cause note, or user preference to memory (scope: project|global).",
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
		desc:     "Search durable cross-session memory via zero-CGO SQLite FTS5 (BM25-ranked across project and global memory).",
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
