package runtime

import (
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

func TestP22ExplorerSummaryContractAppliedToReadOnlyExplorersOnly(t *testing.T) {
	original := []team.SubagentTask{
		{Name: "explorer-1", Role: "explorer", Task: "定位认证中间件入口"},
		{Name: "explorer-2", Role: "", Task: "追踪配置加载调用链"},
		{Name: "coder-1", Role: "coder", Task: "修改 handler.go"},
	}
	wrapped := withExplorerSummaryContracts(original)
	if original[0].Task != "定位认证中间件入口" {
		t.Fatalf("caller slice mutated: %q", original[0].Task)
	}
	for i := 0; i < 2; i++ {
		if !strings.Contains(wrapped[i].Task, "定位认证中间件入口") && !strings.Contains(wrapped[i].Task, "追踪配置加载调用链") {
			t.Fatalf("explorer task %d lost original brief: %q", i, wrapped[i].Task)
		}
		if !strings.Contains(wrapped[i].Task, tools.ExplorerSummaryContract) {
			t.Fatalf("explorer task %d missing concise summary contract:\n%s", i, wrapped[i].Task)
		}
		if !strings.Contains(wrapped[i].Task, "≤15 行") || !strings.Contains(wrapped[i].Task, "不得编造文件或行号") {
			t.Fatalf("explorer task %d missing summary contract details:\n%s", i, wrapped[i].Task)
		}
	}
	if wrapped[2].Task != "修改 handler.go" {
		t.Fatalf("coder task should stay unchanged, got %q", wrapped[2].Task)
	}
	again := withExplorerSummaryContracts(wrapped)
	if strings.Count(again[0].Task, "只读探索子代理精简摘要规范") != 1 {
		t.Fatalf("summary contract appended more than once:\n%s", again[0].Task)
	}
}

func TestP22TeamCoordinatorBasePromptIncludesSummaryContract(t *testing.T) {
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: t.TempDir(), DataDir: t.TempDir(), Mode: config.ModeBuild, Yes: true})
	eng := &Engine{Cfg: cfg}
	coord := eng.TeamCoordinator()
	if !strings.Contains(coord.BaseSysPrompt, tools.SubagentConciseSummaryContract) {
		t.Fatalf("coordinator base prompt missing concise summary contract:\n%s", coord.BaseSysPrompt)
	}
	if !strings.Contains(coord.BaseSysPrompt, BuildSystemPrompt(cfg)) {
		t.Fatal("coordinator base prompt should retain the engine system prompt")
	}
}

func TestP22LargeRepoGuidanceCoversTriggersAndSummaryContract(t *testing.T) {
	for _, want := range []string{"建议触发", "不要触发", "role=\"explorer\"", "只读工具", "≤15 行", "不得粘贴整文件"} {
		if !strings.Contains(tools.LargeRepoExplorationGuidance, want) {
			t.Fatalf("LargeRepoExplorationGuidance missing %q:\n%s", want, tools.LargeRepoExplorationGuidance)
		}
	}
}
