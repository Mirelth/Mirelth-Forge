package tools

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/lsp"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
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
