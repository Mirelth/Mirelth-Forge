package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/mcpext"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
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
		newWebFetchTool(),
		newWebSearchTool(&subCfg),
		newDiagnosticsTool(targetCwd),
		newLSPDefinitionTool(targetCwd),
		newLSPReferencesTool(targetCwd),
		newLSPHoverTool(targetCwd),
		newLSPSymbolsTool(targetCwd),
	}
	if !readOnly {
		builtins = append(builtins,
			newWriteFileTool(targetCwd, subGuard),
			newEditFileTool(targetCwd, subGuard),
			newApplyPatchTool(targetCwd, subGuard),
			newBashTool(&subCfg, subGuard),
		)
	}
	out := make([]synth.Tool, 0, len(builtins))
	for _, bt := range builtins {
		out = append(out, &guardedTool{inner: bt, readOnly: bt.readOnly, guard: subGuard})
	}
	return out
}

func newAnalyzeImageTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "analyze_image",
		desc:     "使用多模态视觉模型分析工作区内的图片（png/jpg/webp/gif），提取 UI 布局、报错截图文字或设计稿细节，便于在工具循环中直接定位和修改代码。",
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
		newApplyPatchTool(cfg.Cwd, guard),
		newListDirTool(cfg.Cwd),
		newGlobTool(cfg.Cwd),
		newGrepTool(cfg.Cwd, guard),
		newRepoMapTool(cfg.Cwd),
		newWebFetchTool(),
		newWebSearchTool(cfg),
		newUseSkillTool(cfg.Cwd, cfg.DataDir),
		newDiagnosticsTool(cfg.Cwd),
		newLSPDefinitionTool(cfg.Cwd),
		newLSPReferencesTool(cfg.Cwd),
		newLSPHoverTool(cfg.Cwd),
		newLSPSymbolsTool(cfg.Cwd),
		newBashTool(cfg, guard),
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
		builtins = append(builtins, newToolSearchTool(reg, guard), newGoalTool(guard), newAskUserTool(guard))
		if cfg != nil && cfg.Mode == config.ModePlan {
			builtins = append(builtins, newExitPlanModeTool(cfg, guard))
		}
	}
	for _, bt := range builtins {
		wrapped := &guardedTool{inner: bt, readOnly: bt.readOnly, guard: guard}
		if err := reg.Register(wrapped); err != nil {
			return nil, err
		}
	}
	if mcp != nil {
		for _, entry := range mcp.SynthTools() {
			wrapped := &guardedTool{inner: entry.Tool, readOnly: entry.ReadOnly, guard: guard}
			_ = reg.Register(wrapped)
		}
	}
	for _, wt := range wasmTools {
		wrapped := &guardedTool{inner: wt, readOnly: true, guard: guard}
		_ = reg.Register(wrapped)
	}
	return reg, nil
}

// Unused import guard for filepath in case future platform rules need it
var _ = filepath.Separator
