package lsp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type lspCallHierarchyItem struct {
	Name           string   `json:"name"`
	Kind           int      `json:"kind"`
	Detail         string   `json:"detail,omitempty"`
	URI            string   `json:"uri"`
	Range          lspRange `json:"range"`
	SelectionRange lspRange `json:"selectionRange"`
	Data           any      `json:"data,omitempty"`
}

type lspIncomingCall struct {
	From       lspCallHierarchyItem `json:"from"`
	FromRanges []lspRange           `json:"fromRanges"`
}

type lspOutgoingCall struct {
	To         lspCallHierarchyItem `json:"to"`
	FromRanges []lspRange           `json:"fromRanges"`
}

func formatCallHierarchyItem(cwd string, item lspCallHierarchyItem) string {
	// Location formatting uses the selection range start, matching editor
	// "go to" behavior.
	loc := lspLocation{URI: item.URI, Range: item.SelectionRange}
	line := loc.Range.Start.Line + 1
	col := loc.Range.Start.Character + 1
	detail := ""
	if item.Detail != "" {
		detail = " · " + item.Detail
	}
	return fmt.Sprintf("%s (%s)%s %s:%d:%d", item.Name, symbolKindName(item.Kind), detail, uriToDisplayPath(cwd, item.URI), line, col)
}

// CallHierarchy queries textDocument/prepareCallHierarchy and then either
// callHierarchy/incomingCalls or callHierarchy/outgoingCalls at 1-based line/col.
func CallHierarchy(ctx context.Context, cwd, target string, line, col int, direction string) (string, error) {
	if line < 1 {
		line = 1
	}
	if col < 1 {
		col = 1
	}
	dir := strings.ToLower(strings.TrimSpace(direction))
	switch dir {
	case "", "incoming", "incomingcalls", "callers":
		dir = "incoming"
	case "outgoing", "outgoingcalls", "callees":
		dir = "outgoing"
	default:
		return "", fmt.Errorf("call_hierarchy 方向无效：%q（支持 incoming / outgoing）", direction)
	}
	client, _, uri, err := acquireDocClient(ctx, cwd, target)
	if err != nil {
		return "", err
	}
	qCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, err := client.request(qCtx, "textDocument/prepareCallHierarchy", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     map[string]any{"line": line - 1, "character": col - 1},
	})
	if err != nil {
		return "", err
	}
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return "当前位置没有调用层次信息", nil
	}
	var items []lspCallHierarchyItem
	if err := json.Unmarshal(raw, &items); err != nil {
		return "", fmt.Errorf("解析 prepareCallHierarchy 响应失败：%w", err)
	}
	if len(items) == 0 {
		return "当前位置没有调用层次信息", nil
	}

	method := "callHierarchy/incomingCalls"
	if dir == "outgoing" {
		method = "callHierarchy/outgoingCalls"
	}
	var sb strings.Builder
	total := 0
	const maxItems = 40
	for i, item := range items {
		if i > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString("调用层次：" + formatCallHierarchyItem(cwd, item) + "\n")
		callRaw, cerr := client.request(qCtx, method, map[string]any{"item": item})
		if cerr != nil {
			return "", cerr
		}
		if dir == "incoming" {
			var incoming []lspIncomingCall
			if err := json.Unmarshal(callRaw, &incoming); err != nil {
				return "", fmt.Errorf("解析 incomingCalls 响应失败：%w", err)
			}
			if len(incoming) == 0 {
				sb.WriteString("  （无调用者）\n")
				continue
			}
			for _, call := range incoming {
				total++
				sb.WriteString("  ← " + formatCallHierarchyItem(cwd, call.From) + "\n")
			}
		} else {
			var outgoing []lspOutgoingCall
			if err := json.Unmarshal(callRaw, &outgoing); err != nil {
				return "", fmt.Errorf("解析 outgoingCalls 响应失败：%w", err)
			}
			if len(outgoing) == 0 {
				sb.WriteString("  （无被调用项）\n")
				continue
			}
			for _, call := range outgoing {
				total++
				sb.WriteString("  → " + formatCallHierarchyItem(cwd, call.To) + "\n")
			}
		}
	}
	if total > maxItems {
		return strings.TrimRight(sb.String(), "\n"), nil
	}
	return strings.TrimRight(sb.String(), "\n"), nil
}

// Implementation queries textDocument/implementation at 1-based line/col.
func Implementation(ctx context.Context, cwd, target string, line, col int) (string, error) {
	return semanticLocations(ctx, cwd, target, line, col, "textDocument/implementation", "未找到实现位置")
}

// TypeDefinition queries textDocument/typeDefinition at 1-based line/col.
func TypeDefinition(ctx context.Context, cwd, target string, line, col int) (string, error) {
	return semanticLocations(ctx, cwd, target, line, col, "textDocument/typeDefinition", "未找到类型定义位置")
}

func semanticLocations(ctx context.Context, cwd, target string, line, col int, method, emptyMsg string) (string, error) {
	if line < 1 {
		line = 1
	}
	if col < 1 {
		col = 1
	}
	client, _, uri, err := acquireDocClient(ctx, cwd, target)
	if err != nil {
		return "", err
	}
	qCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, err := client.request(qCtx, method, map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     map[string]any{"line": line - 1, "character": col - 1},
	})
	if err != nil {
		return "", err
	}
	return formatLocations(cwd, parseLocations(raw), emptyMsg, 40), nil
}

// PrepareRename queries textDocument/prepareRename and reports whether the
// position is renameable, its range and any placeholder name.
func PrepareRename(ctx context.Context, cwd, target string, line, col int) (string, error) {
	if line < 1 {
		line = 1
	}
	if col < 1 {
		col = 1
	}
	client, _, uri, err := acquireDocClient(ctx, cwd, target)
	if err != nil {
		return "", err
	}
	qCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	raw, err := client.request(qCtx, "textDocument/prepareRename", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     map[string]any{"line": line - 1, "character": col - 1},
	})
	if err != nil {
		return "", err
	}
	trim := strings.TrimSpace(string(raw))
	if trim == "" || trim == "null" {
		return "当前位置不可重命名", nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return "", fmt.Errorf("解析 prepareRename 响应失败：%w", err)
	}
	placeholder := ""
	if p, ok := obj["placeholder"]; ok {
		_ = json.Unmarshal(p, &placeholder)
	}
	var rng lspRange
	if r, ok := obj["range"]; ok {
		_ = json.Unmarshal(r, &rng)
	} else if _, ok := obj["start"]; ok {
		_ = json.Unmarshal(raw, &rng)
	} else if db, ok := obj["defaultBehavior"]; ok && strings.Contains(string(db), "true") {
		return "该位置支持默认重命名（可由服务器决定范围）", nil
	}
	disp := uriToDisplayPath(cwd, uri)
	line1 := rng.Start.Line + 1
	col1 := rng.Start.Character + 1
	if placeholder != "" {
		return fmt.Sprintf("可重命名：%s:%d:%d placeholder=%q", disp, line1, col1, placeholder), nil
	}
	return fmt.Sprintf("可重命名：%s:%d:%d", disp, line1, col1), nil
}
