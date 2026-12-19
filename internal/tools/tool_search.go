package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// coreToolNames are always advertised, even in deferred mode: they cover
// reading / batch reading, editing, running commands, background task polling,
// progress tracking and tool discovery. The set is capped at 12 tools so
// headless runs keep a small stable schema.
var coreToolNames = map[string]bool{
	"read_file": true, "write_file": true, "edit_file": true, "apply_patch": true,
	"glob": true, "grep": true, "repo_map": true, "batch_read": true, "bash": true,
	"todo_write": true, "task_output": true, "tool_search": true,
}

// CoreToolName reports whether a tool stays advertised when deferred tool
// loading is enabled.
func CoreToolName(name string) bool { return coreToolNames[name] }

// newToolSearchTool discovers on-demand tools by name/description and reveals
// them immediately. It keeps large optional tool families (LSP, browser,
// desktop control, media) out of the per-request schema until they are needed.
func newToolSearchTool(reg *synth.ToolRegistry, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "tool_search",
		desc:     "Search hidden optional tools by keyword (e.g., lsp, browser, computer, media, memory, web) and enable matches immediately for the rest of this turn. Only needed in deferred-tools mode.",
		readOnly: true,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"query":{"type":"string","description":"工具名或能力关键词，例如 lsp、browser、screenshot、media、memory"},
				"limit":{"type":"integer","description":"最多返回数量，默认 8"}
			},
			"required":["query"]
		}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			query, _ := strArg(args, "query")
			q := strings.ToLower(strings.TrimSpace(query))
			if q == "" {
				return synth.NewToolErrorResult("缺少 query 参数"), nil
			}
			limit := intArg(args, "limit", 8)
			if limit < 1 {
				limit = 1
			} else if limit > 20 {
				limit = 20
			}
			type hit struct{ name, desc string }
			var hits []hit
			if reg != nil {
				for _, name := range reg.List() {
					if CoreToolName(name) {
						continue
					}
					tool, ok := reg.Get(name)
					if !ok {
						continue
					}
					desc := tool.Description()
					if strings.Contains(strings.ToLower(name), q) || strings.Contains(strings.ToLower(desc), q) {
						hits = append(hits, hit{name: name, desc: desc})
					}
				}
			}
			sort.Slice(hits, func(i, j int) bool { return hits[i].name < hits[j].name })
			if len(hits) > limit {
				hits = hits[:limit]
			}
			if len(hits) == 0 {
				return synth.NewToolResult("未找到匹配的可选工具：" + query), nil
			}
			var sb strings.Builder
			sb.WriteString("已启用以下可选工具（本回合后续请求即可直接调用）：\n")
			for _, h := range hits {
				if guard != nil {
					guard.RevealTool(h.name)
				}
				fmt.Fprintf(&sb, "- %s：%s\n", h.name, h.desc)
			}
			return synth.NewToolResult(strings.TrimRight(sb.String(), "\n")), nil
		},
	}
}
