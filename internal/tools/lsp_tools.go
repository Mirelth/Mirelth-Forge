package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/lsp"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func newLSPDefinitionTool(cwd string) *simpleTool {
	return &simpleTool{
		name:     "lsp_definition",
		desc:     "Jump to symbol definition via persistent LSP (1-based line, character).",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"line":{"type":"integer","description":"1-based 行号"},"character":{"type":"integer","description":"1-based 列号"}},"required":["path","line","character"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if strings.TrimSpace(target) == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			out, err := lsp.GotoDefinition(ctx, cwd, target, intArg(args, "line", 1), intArg(args, "character", 1))
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(out), nil
		},
	}
}

func newLSPReferencesTool(cwd string) *simpleTool {
	return &simpleTool{
		name:     "lsp_references",
		desc:     "Find workspace references to a symbol via persistent LSP (1-based line, character).",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"line":{"type":"integer","description":"1-based 行号"},"character":{"type":"integer","description":"1-based 列号"},"include_declaration":{"type":"boolean"}},"required":["path","line","character"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if strings.TrimSpace(target) == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			inc := true
			if v, ok := args["include_declaration"].(bool); ok {
				inc = v
			}
			out, err := lsp.FindReferences(ctx, cwd, target, intArg(args, "line", 1), intArg(args, "character", 1), inc)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(out), nil
		},
	}
}

func newLSPHoverTool(cwd string) *simpleTool {
	return &simpleTool{
		name:     "lsp_hover",
		desc:     "Get type signature and documentation for a symbol via persistent LSP (1-based line, character).",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"line":{"type":"integer","description":"1-based 行号"},"character":{"type":"integer","description":"1-based 列号"}},"required":["path","line","character"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if strings.TrimSpace(target) == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			out, err := lsp.Hover(ctx, cwd, target, intArg(args, "line", 1), intArg(args, "character", 1))
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(out), nil
		},
	}
}

func newLSPSymbolsTool(cwd string) *simpleTool {
	return &simpleTool{
		name:     "lsp_symbols",
		desc:     "List symbol outline (functions, types, methods, constants) in a file via persistent LSP.",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if strings.TrimSpace(target) == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			out, err := lsp.DocumentSymbols(ctx, cwd, target)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(out), nil
		},
	}
}

func newLSPWorkspaceSymbolTool(cwd string) *simpleTool {
	return &simpleTool{
		name:     "lsp_workspace_symbol",
		desc:     "Search symbols across the whole workspace via persistent LSP (workspace/symbol).",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"符号名关键词"},"path":{"type":"string","description":"可选，用于选择对应语言 LSP 服务器的源文件路径"}},"required":["query"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			query, _ := strArg(args, "query")
			if strings.TrimSpace(query) == "" {
				return synth.NewToolErrorResult("缺少 query 参数"), nil
			}
			pathHint, _ := strArg(args, "path")
			out, err := lsp.WorkspaceSymbols(ctx, cwd, query, pathHint)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(out), nil
		},
	}
}

// firstGuard returns the first non-nil guard from a variadic list.
func firstGuard(guards []*Guard) *Guard {
	for _, g := range guards {
		if g != nil {
			return g
		}
	}
	return nil
}

// recordLSPChangedFiles re-records the files an LSP write tool modified so the
// read-before-write tracker does not report a false stale hash on the next edit.
func recordLSPChangedFiles(guard *Guard, cwd, result string) {
	if guard == nil || guard.Files == nil || cwd == "" {
		return
	}
	idx := strings.Index(result, "：")
	if idx < 0 {
		return
	}
	for _, rel := range strings.Split(result[idx+len("："):], ",") {
		rel = strings.TrimSpace(rel)
		if rel == "" {
			continue
		}
		abs, err := security.ResolveWithin(cwd, rel)
		if err != nil {
			abs = filepath.Join(cwd, filepath.FromSlash(rel))
		}
		if raw, rerr := os.ReadFile(abs); rerr == nil {
			guard.Files.Record(abs, raw)
		} else {
			guard.Files.Forget(abs)
		}
	}
}

func newLSPCallHierarchyTool(cwd string) *simpleTool {
	return &simpleTool{
		name:     "lsp_call_hierarchy",
		desc:     "Inspect incoming callers or outgoing callees for a symbol via persistent LSP (1-based line, character).",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"line":{"type":"integer","description":"1-based 行号"},"character":{"type":"integer","description":"1-based 列号"},"direction":{"type":"string","enum":["incoming","outgoing"],"description":"incoming (callers) or outgoing (callees)"}},"required":["path","line","character"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if strings.TrimSpace(target) == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			dir, _ := strArg(args, "direction")
			out, err := lsp.CallHierarchy(ctx, cwd, target, intArg(args, "line", 1), intArg(args, "character", 1), dir)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(out), nil
		},
	}
}

func newLSPImplementationTool(cwd string) *simpleTool {
	return &simpleTool{
		name:     "lsp_implementation",
		desc:     "Jump to concrete implementations of an interface/trait/method via persistent LSP (1-based line, character).",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"line":{"type":"integer","description":"1-based 行号"},"character":{"type":"integer","description":"1-based 列号"}},"required":["path","line","character"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if strings.TrimSpace(target) == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			out, err := lsp.Implementation(ctx, cwd, target, intArg(args, "line", 1), intArg(args, "character", 1))
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(out), nil
		},
	}
}

func newLSPTypeDefinitionTool(cwd string) *simpleTool {
	return &simpleTool{
		name:     "lsp_type_definition",
		desc:     "Jump to the type definition of a symbol via persistent LSP (1-based line, character).",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"line":{"type":"integer","description":"1-based 行号"},"character":{"type":"integer","description":"1-based 列号"}},"required":["path","line","character"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if strings.TrimSpace(target) == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			out, err := lsp.TypeDefinition(ctx, cwd, target, intArg(args, "line", 1), intArg(args, "character", 1))
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(out), nil
		},
	}
}

func newLSPPrepareRenameTool(cwd string) *simpleTool {
	return &simpleTool{
		name:     "lsp_prepare_rename",
		desc:     "Check whether a symbol at 1-based line/character can be safely renamed via persistent LSP before calling lsp_rename.",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"line":{"type":"integer","description":"1-based 行号"},"character":{"type":"integer","description":"1-based 列号"}},"required":["path","line","character"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if strings.TrimSpace(target) == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			out, err := lsp.PrepareRename(ctx, cwd, target, intArg(args, "line", 1), intArg(args, "character", 1))
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(out), nil
		},
	}
}

func newLSPRenameTool(cwd string, guards ...*Guard) *simpleTool {
	guard := firstGuard(guards)
	return &simpleTool{
		name:     "lsp_rename",
		desc:     "Safely rename a symbol across workspace files via persistent LSP (textDocument/rename); writes stay sandboxed to cwd.",
		readOnly: false,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"line":{"type":"integer","description":"1-based 行号"},"character":{"type":"integer","description":"1-based 列号"},"new_name":{"type":"string","description":"新符号名"}},"required":["path","line","character","new_name"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			newName, _ := strArg(args, "new_name")
			if strings.TrimSpace(target) == "" || strings.TrimSpace(newName) == "" {
				return synth.NewToolErrorResult("缺少 path 或 new_name 参数"), nil
			}
			out, err := lsp.RenameSymbol(ctx, cwd, target, intArg(args, "line", 1), intArg(args, "character", 1), newName)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			recordLSPChangedFiles(guard, cwd, out)
			return synth.NewToolResult(out), nil
		},
	}
}

func newLSPCodeActionTool(cwd string, guards ...*Guard) *simpleTool {
	guard := firstGuard(guards)
	return &simpleTool{
		name:     "lsp_code_action",
		desc:     "List or apply LSP code actions (imports, quick fixes, refactors) for a 1-based range via textDocument/codeAction. Omit apply_index to list; pass 1-based apply_index to apply.",
		readOnly: false,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"line":{"type":"integer","description":"起始 1-based 行号"},"character":{"type":"integer","description":"起始 1-based 列号"},"end_line":{"type":"integer","description":"结束 1-based 行号（默认同 line）"},"end_character":{"type":"integer","description":"结束 1-based 列号（默认同 character）"},"apply_index":{"type":"integer","description":"可选，1-based；传入后应用对应 code action 的 WorkspaceEdit"}},"required":["path","line","character"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if strings.TrimSpace(target) == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			startLine := intArg(args, "line", 1)
			startCol := intArg(args, "character", 1)
			endLine := intArg(args, "end_line", startLine)
			endCol := intArg(args, "end_character", startCol)
			applyIdx := intArg(args, "apply_index", 0)
			out, err := lsp.CodeActions(ctx, cwd, target, startLine, startCol, endLine, endCol, applyIdx)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if applyIdx > 0 {
				recordLSPChangedFiles(guard, cwd, out)
			}
			return synth.NewToolResult(out), nil
		},
	}
}
