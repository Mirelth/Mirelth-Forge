package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/mcpext"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// ReadOnlyTools returns the guarded built-in read-only toolset suitable for
// parallel research subagents (excludes mutating tools and spawn_agent to avoid recursion).
func ReadOnlyTools(cfg *config.Config, guard *Guard) []synth.Tool {
	return ScopedSubagentTools(cfg, guard, cfg.Cwd, true)
}

// EvaluatorReadOnlyTools builds the read-only verification toolset used by the
// goal evaluator. It uses an isolated Guard clone so evaluator lookups are not
// throttled by the agent's duplicate-call guard, do not mutate the agent's turn
// metrics, and cannot trigger write approvals.
func EvaluatorReadOnlyTools(cfg *config.Config, guard *Guard) []synth.Tool {
	if cfg == nil {
		return nil
	}
	subCfg := *cfg
	clone := &Guard{Cfg: &subCfg}
	if guard != nil {
		clone.Policy = guard.Policy
		clone.Confirm = guard.Confirm
		clone.Locks = guard.Locks
		clone.Snapshots = guard.Snapshots
	}
	if clone.Policy == nil {
		clone.Policy = security.NewPolicy(config.ApprovalNever)
	}
	return ScopedSubagentTools(&subCfg, clone, subCfg.Cwd, true)
}

// ScopedSubagentTools constructs the guarded toolset for a subagent operating
// inside targetCwd. When targetCwd is an isolated git worktree (different from
// cfg.Cwd), writes are sandboxed inside that worktree and auto-approved until
// the user explicitly applies the resulting patch back to the main workspace.
func ScopedSubagentTools(cfg *config.Config, guard *Guard, targetCwd string, readOnly bool) []synth.Tool {
	if targetCwd == "" {
		targetCwd = cfg.Cwd
	}
	subCfg := *cfg
	subCfg.Cwd = targetCwd
	if readOnly {
		subCfg.Mode = config.ModePlan
	}
	subGuard := guard
	if targetCwd != cfg.Cwd {
		mode := config.ApprovalWrites
		var inherited []security.ApprovalRule
		var confirm ConfirmFunc
		var onShell func(string)
		var confirmMu *sync.Mutex
		if guard != nil {
			if guard.Policy != nil {
				mode = guard.Policy.Mode()
				inherited = guard.Policy.List()
			}
			confirm = guard.Confirm
			onShell = guard.OnShellOutput
			confirmMu = guard.ensureConfirmMu()
		}
		wtPol := security.NewPolicy(mode)
		for _, r := range inherited {
			wtPol.Remember(r)
		}
		if mode != config.ApprovalAll {
			wtPol.Remember(security.ApprovalRule{
				Tool:    "write",
				Pattern: "**",
				Label:   "write:**",
				Scope:   security.ScopeSession,
			})
		}
		subGuard = &Guard{
			Cfg:           &subCfg,
			Policy:        wtPol,
			Locks:         synth.NewFileLockManager(),
			confirmMu:     confirmMu,
			Confirm:       confirm,
			OnShellOutput: onShell,
		}
	}
	builtins := []*simpleTool{
		newReadFileTool(targetCwd, subGuard),
		newListDirTool(targetCwd),
		newGlobTool(targetCwd),
		newGrepTool(targetCwd, subGuard),
		newRepoMapTool(targetCwd),
		newBatchReadTool(targetCwd, subGuard),
		newWebFetchTool(),
		newWebSearchTool(&subCfg),
		newDiagnosticsTool(targetCwd),
		newLSPDefinitionTool(targetCwd),
		newLSPReferencesTool(targetCwd),
		newLSPHoverTool(targetCwd),
		newLSPSymbolsTool(targetCwd),
		newLSPWorkspaceSymbolTool(targetCwd),
		newLSPCallHierarchyTool(targetCwd),
		newLSPImplementationTool(targetCwd),
		newLSPTypeDefinitionTool(targetCwd),
		newLSPPrepareRenameTool(targetCwd),
	}
	if !readOnly {
		builtins = append(builtins,
			newWriteFileTool(targetCwd, subGuard),
			newEditFileTool(targetCwd, subGuard),
			newMultiEditTool(targetCwd, subGuard),
			newApplyPatchTool(targetCwd, subGuard),
			newLSPRenameTool(targetCwd, subGuard),
			newLSPCodeActionTool(targetCwd, subGuard),
			newBashTool(&subCfg, subGuard),
		)
	}
	out := make([]synth.Tool, 0, len(builtins))
	for _, bt := range builtins {
		if !toolAllowedByProfile(&subCfg, bt.name) {
			continue
		}
		if !managedRegistrationAllowed(&subCfg, bt.name, false) {
			continue
		}
		out = append(out, &guardedTool{inner: bt, readOnly: bt.readOnly, guard: subGuard})
	}
	return out
}

func newAnalyzeImageTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "analyze_image",
		desc:     "Analyze a workspace image (png/jpg/webp/gif) using the multimodal vision model to inspect UI layouts, error screenshots, or design specs.",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"图片相对或绝对路径"},"question":{"type":"string","description":"希望从图片中提取或分析的问题"}},"required":["path"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			if guard == nil || guard.AnalyzeImage == nil {
				return synth.NewToolErrorResult("当前模型服务商未启用多模态视觉分析"), nil
			}
			p, _ := strArg(args, "path")
			if strings.TrimSpace(p) == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			q, _ := strArg(args, "question")
			out, err := guard.AnalyzeImage(ctx, p, q)
			if err != nil {
				return synth.NewToolErrorResult("图片分析失败：" + err.Error()), nil
			}
			return synth.NewToolResult(out), nil
		},
	}
}

func newMCPAddServerTool(cfg *config.Config) *simpleTool {
	return &simpleTool{
		name: "mcp_add_server",
		desc: "Validate and write an MCP server configuration to ~/.forge/mcp.json (global) or .forge/mcp.json (project). Project configs require /mcp-trust before loading; HTTP OAuth servers use /mcp login <server>.",
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"name":{"type":"string","description":"服务器名称（字母/数字开头，允许 - _）"},
				"scope":{"type":"string","enum":["global","project"],"description":"global 写入 ~/.forge/mcp.json；project 写入 .forge/mcp.json（需信任）"},
				"command":{"type":"string","description":"stdio 传输：可执行文件"},
				"args":{"type":"array","items":{"type":"string"}},
				"env":{"type":"object","additionalProperties":{"type":"string"}},
				"url":{"type":"string","description":"远程 HTTP/HTTPS MCP 端点"},
				"headers":{"type":"object","additionalProperties":{"type":"string"}},
				"trust":{"type":"string","enum":["read","all"],"description":"read 时工具在 Plan/只读场景可用"},
				"oauth":{"type":"object","properties":{
					"clientId":{"type":"string"},
					"clientSecret":{"type":"string"},
					"authorizationUrl":{"type":"string"},
					"tokenUrl":{"type":"string"},
					"scopes":{"type":"array","items":{"type":"string"}},
					"redirectUrl":{"type":"string"},
					"resource":{"type":"string"}
				}}
			},
			"required":["name"]
		}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			name, _ := strArg(args, "name")
			if strings.TrimSpace(name) == "" {
				return synth.NewToolErrorResult("缺少 name 参数"), nil
			}
			scope, _ := strArg(args, "scope")
			if strings.TrimSpace(scope) == "" {
				scope = "global"
			}
			command, _ := strArg(args, "command")
			rawURL, _ := strArg(args, "url")
			trust, _ := strArg(args, "trust")
			sc := mcpext.ServerConfig{
				Command: strings.TrimSpace(command),
				URL:     strings.TrimSpace(rawURL),
				Trust:   strings.TrimSpace(trust),
				Args:    stringListArg(args["args"]),
				Env:     stringMapArg(args["env"]),
				Headers: stringMapArg(args["headers"]),
			}
			if oauth, ok := args["oauth"].(map[string]any); ok && len(oauth) > 0 {
				clientID, _ := oauth["clientId"].(string)
				clientSecret, _ := oauth["clientSecret"].(string)
				authURL, _ := oauth["authorizationUrl"].(string)
				tokenURL, _ := oauth["tokenUrl"].(string)
				redirect, _ := oauth["redirectUrl"].(string)
				resource, _ := oauth["resource"].(string)
				sc.OAuth = &mcpext.OAuthSettings{
					ClientID:         strings.TrimSpace(clientID),
					ClientSecret:     strings.TrimSpace(clientSecret),
					AuthorizationURL: strings.TrimSpace(authURL),
					TokenURL:         strings.TrimSpace(tokenURL),
					Scopes:           stringListArg(oauth["scopes"]),
					RedirectURL:      strings.TrimSpace(redirect),
					Resource:         strings.TrimSpace(resource),
				}
			}
			path, err := mcpext.UpsertServer(*cfg, scope, name, sc)
			if err != nil {
				return synth.NewToolErrorResult("写入 MCP 配置失败：" + err.Error()), nil
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "✓ 已写入 MCP 服务器 %q 到 %s（scope=%s）", name, path, strings.ToLower(strings.TrimSpace(scope)))
			if strings.EqualFold(strings.TrimSpace(scope), "project") {
				sb.WriteString("\n⚠ 项目 mcp.json 已变更：当前内容尚未信任，先运行 /mcp-trust 预览，再运行 /mcp-trust confirm 后才会加载。")
			} else {
				sb.WriteString("\n运行 /mcp reload 使新配置生效。")
			}
			if sc.URL != "" && sc.OAuth != nil {
				fmt.Fprintf(&sb, "\n下一步：运行 /mcp login %s 完成 OAuth PKCE 授权。", name)
			} else if sc.URL != "" {
				sb.WriteString("\n若该远程服务器要求 OAuth，请补充 oauth 参数后重新写入，再运行 /mcp login。")
			}
			return synth.NewToolResult(sb.String()), nil
		},
	}
}

func stringListArg(raw any) []string {
	items, ok := raw.([]any)
	if !ok {
		if list, ok := raw.([]string); ok {
			return list
		}
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func stringMapArg(raw any) map[string]string {
	m, ok := raw.(map[string]any)
	if !ok || len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

// RegisterAll registers all built-in coding tools, MCP tools/resources/prompts, and signed WASM tools.
func RegisterAll(
	cfg *config.Config,
	guard *Guard,
	mcp *mcpext.Manager,
	wasmTools []synth.Tool,
) (*synth.ToolRegistry, error) {
	reg := synth.NewToolRegistry()
	builtins := []*simpleTool{
		newReadFileTool(cfg.Cwd, guard),
		newWriteFileTool(cfg.Cwd, guard),
		newEditFileTool(cfg.Cwd, guard),
		newMultiEditTool(cfg.Cwd, guard),
		newApplyPatchTool(cfg.Cwd, guard),
		newListDirTool(cfg.Cwd),
		newGlobTool(cfg.Cwd),
		newGrepTool(cfg.Cwd, guard),
		newRepoMapTool(cfg.Cwd),
		newBatchReadTool(cfg.Cwd, guard),
		newWebFetchTool(),
		newWebSearchTool(cfg),
		newUseSkillTool(cfg.Cwd, cfg.DataDir, guard),
		newDiagnosticsTool(cfg.Cwd),
		newLSPDefinitionTool(cfg.Cwd),
		newLSPReferencesTool(cfg.Cwd),
		newLSPHoverTool(cfg.Cwd),
		newLSPSymbolsTool(cfg.Cwd),
		newLSPWorkspaceSymbolTool(cfg.Cwd),
		newLSPCallHierarchyTool(cfg.Cwd),
		newLSPImplementationTool(cfg.Cwd),
		newLSPTypeDefinitionTool(cfg.Cwd),
		newLSPPrepareRenameTool(cfg.Cwd),
		newLSPRenameTool(cfg.Cwd, guard),
		newLSPCodeActionTool(cfg.Cwd, guard),
		newBashTool(cfg, guard),
	}
	if cfg != nil {
		builtins = append(builtins, newMCPAddServerTool(cfg))
	}
	if cfg != nil && guard != nil && runCodeEnabled(cfg) {
		builtins = append(builtins, newRunCodeTool(cfg, guard))
	}
	if guard != nil && guard.Outputs != nil {
		builtins = append(builtins, newReadToolOutputTool(guard.Outputs))
	}
	if cfg != nil && cfg.DataDir != "" {
		builtins = append(builtins,
			newMemoryReadTool(cfg.DataDir, cfg.Cwd),
			newMemorySaveTool(cfg.DataDir, cfg.Cwd),
			newMemorySearchTool(cfg.DataDir, cfg.Cwd),
		)
	}
	// Media tools are opt-in: they call paid external endpoints and are only
	// advertised when a dedicated media key is configured.
	if cfg != nil && strings.TrimSpace(os.Getenv("FORGE_MEDIA_API_KEY")) != "" {
		builtins = append(builtins, newGenerateImageTool(cfg), newEditImageTool(cfg), newTranscribeAudioTool(cfg),
			newTextToSpeechTool(cfg), newGenerateVideoTool(cfg), newGenerateMusicTool(cfg),
			newImagesUnderstandTool(cfg), newAudiosUnderstandTool(cfg), newVideosUnderstandTool(cfg))
	}
	if cfg != nil && strings.TrimSpace(os.Getenv("BING_VISUAL_SEARCH_KEY")) != "" {
		builtins = append(builtins, newImageReverseSearchTool(cfg))
	}
	if guard != nil && guard.Tasks != nil {
		builtins = append(builtins, newTaskOutputTool(guard), newKillTaskTool(guard))
	}
	if guard != nil {
		builtins = append(builtins, newCronCreateTool(guard), newCronListTool(guard), newCronDeleteTool(guard))
	}
	if guard != nil && guard.Todos != nil {
		builtins = append(builtins, newTodoWriteTool(guard))
	}
	if guard != nil && (guard.SubagentDispatch != nil || guard.SubagentRunner != nil) {
		builtins = append(builtins, newSpawnAgentTool(guard))
	}
	if guard != nil && guard.TeamBoard != nil {
		builtins = append(builtins, newTeamBoardTool(guard))
	}
	if guard != nil && guard.AnalyzeImage != nil {
		builtins = append(builtins, newAnalyzeImageTool(guard))
	}
	if cfg != nil && guard != nil && guard.Browser != nil {
		builtins = append(builtins, newBrowserTools(cfg, guard)...)
	}
	if guard != nil && guard.Computer != nil && guard.Computer.Available() {
		scope := config.ComputerScopeFull
		if guard.Cfg != nil && guard.Cfg.ComputerUseScope != "" {
			scope = guard.Cfg.ComputerUseScope
		}
		for _, bt := range newComputerTools(guard.Computer, guard) {
			if computerScopeAllows(scope, computerToolClass[bt.name]) {
				builtins = append(builtins, bt)
			}
		}
	}
	if guard != nil {
		builtins = append(builtins, newToolSearchTool(reg, guard), newGoalTool(guard), newAskUserTool(guard), newProgressNoteTool(cfg, guard))
		if cfg != nil && cfg.Mode == config.ModePlan {
			builtins = append(builtins, newExitPlanModeTool(cfg, guard))
		}
	}
	for _, bt := range builtins {
		if !toolAllowedByProfile(cfg, bt.name) {
			continue
		}
		if !managedRegistrationAllowed(cfg, bt.name, false) {
			continue
		}
		wrapped := &guardedTool{inner: bt, readOnly: bt.readOnly, guard: guard}
		if err := reg.Register(wrapped); err != nil {
			return nil, err
		}
	}
	if mcp != nil {
		for _, entry := range mcp.SynthTools() {
			if !managedRegistrationAllowed(cfg, entry.Tool.Name(), false) {
				continue
			}
			wrapped := &guardedTool{inner: entry.Tool, readOnly: entry.ReadOnly, guard: guard}
			_ = reg.Register(wrapped)
		}
	}
	for _, wt := range wasmTools {
		if !managedRegistrationAllowed(cfg, wt.Name(), true) {
			continue
		}
		readOnly := false
		if ro, ok := wt.(interface{ IsReadOnly() bool }); ok {
			readOnly = ro.IsReadOnly()
		}
		wrapped := &guardedTool{inner: wt, readOnly: readOnly, guard: guard}
		_ = reg.Register(wrapped)
	}
	if guard != nil {
		guard.SetToolRegistry(reg)
	}
	return reg, nil
}

// managedRegistrationAllowed filters tools before they are advertised to the
// model. Execution re-checks the same policy, so a tool registered through a
// dynamic path still fails closed.
func managedRegistrationAllowed(cfg *config.Config, name string, plugin bool) bool {
	if cfg == nil || cfg.Managed == nil {
		return true
	}
	if plugin && !cfg.Managed.PluginAllowed(name) {
		return false
	}
	if isMCPPolicyTool(name) && !cfg.Managed.MCPAllowed(name) {
		return false
	}
	return cfg.Managed.ToolAllowed(name)
}

// Unused import guard for filepath in case future platform rules need it
var _ = filepath.Separator
