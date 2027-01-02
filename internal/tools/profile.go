package tools

import (
	"sort"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/lsp"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// lspServerCommands mirrors the language servers defined in internal/lsp.
var lspServerCommands = []string{
	"gopls",
	"typescript-language-server",
	"pyright-langserver",
	"rust-analyzer",
	"clangd",
	"jdtls",
}

// lspBackendAvailable reports whether at least one supported language server
// binary can be resolved on PATH. Tests may override it.
var lspBackendAvailable = func(cwd string) bool {
	for _, cmd := range lspServerCommands {
		if lsp.ResolveOnPath(cmd, cwd) != "" {
			return true
		}
	}
	return false
}

func codingToolAllowed(name string) bool {
	switch name {
	case "team_board", "mcp_add_server", "ask_user":
		return false
	}
	for _, prefix := range []string{"cron_", "browser_", "computer_"} {
		if strings.HasPrefix(name, prefix) {
			return false
		}
	}
	return true
}

func minimalToolAllowed(cfg *config.Config, name string) bool {
	switch name {
	case "read_file", "write_file", "edit_file", "bash", "grep", "glob":
		return true
	case ExitPlanModeToolName:
		return cfg != nil && cfg.Mode == config.ModePlan
	case "tool_search":
		return cfg != nil && cfg.DeferTools
	default:
		return false
	}
}

// toolAllowedByProfile reports whether a built-in tool is registered under the
// configured tool profile. full and an empty profile keep every tool.
func toolAllowedByProfile(cfg *config.Config, name string) bool {
	if cfg == nil {
		return true
	}
	switch config.NormalizeToolProfile(cfg.ToolProfile) {
	case "", config.ToolProfileFull:
		return true
	case config.ToolProfileCoding:
		return codingToolAllowed(name)
	case config.ToolProfileHeadless:
		if !codingToolAllowed(name) {
			return false
		}
		if strings.HasPrefix(name, "lsp_") && !lspBackendAvailable(cfg.Cwd) {
			return false
		}
		return true
	case config.ToolProfileDesktop:
		if name == "team_board" || name == "mcp_add_server" || strings.HasPrefix(name, "cron_") {
			return false
		}
		return true
	case config.ToolProfileMinimal:
		return minimalToolAllowed(cfg, name)
	default:
		return true
	}
}

// EffectiveToolNames returns the tool names advertised to the model under the
// profile and deferred-loading settings, sorted by name.
func EffectiveToolNames(cfg *config.Config, reg *synth.ToolRegistry) []string {
	if reg == nil {
		return nil
	}
	names := make([]string, 0)
	if cfg == nil || !cfg.DeferTools {
		names = append(names, reg.List()...)
	} else {
		for _, name := range reg.List() {
			if CoreToolName(name) {
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	return names
}

// SortToolDefinitions returns the tool definitions ordered deterministically by
// function name so the serialized schema stays byte-stable across turns and
// processes (prompt cache prefix stability).
func SortToolDefinitions(defs []synth.ToolDefinition) []synth.ToolDefinition {
	out := make([]synth.ToolDefinition, len(defs))
	copy(out, defs)
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Function.Name < out[j].Function.Name
	})
	return out
}

// SortToolDefinitionMaps orders map-based registry definitions by function name.
func SortToolDefinitionMaps(defs []map[string]any) []map[string]any {
	out := make([]map[string]any, len(defs))
	copy(out, defs)
	name := func(def map[string]any) string {
		fn, _ := def["function"].(map[string]any)
		if fn == nil {
			return ""
		}
		n, _ := fn["name"].(string)
		return n
	}
	sort.SliceStable(out, func(i, j int) bool {
		return name(out[i]) < name(out[j])
	})
	return out
}
