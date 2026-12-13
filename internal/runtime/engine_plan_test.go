package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

func TestPlanModePromptTeachesExitPlanModeWorkflow(t *testing.T) {
	cfg := config.Config{
		Cwd:     t.TempDir(),
		DataDir: t.TempDir(),
		Mode:    config.ModePlan,
	}
	prompt := BuildSystemPrompt(cfg)
	for _, want := range []string{
		"READ-ONLY",
		"exit_plan_mode",
		"Build mode",
		"persisted plan file",
		"approval path",
		"继续修订",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("plan prompt is missing %q:\n%s", want, prompt)
		}
	}
}

func TestPlanModeReminderCarriesPersistedPlan(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{
		Provider: "demo",
		Cwd:      cwd,
		DataDir:  dataDir,
		Mode:     config.ModePlan,
		Yes:      true,
	})
	if cfg.Mode != config.ModePlan {
		t.Fatalf("setup mode = %q", cfg.Mode)
	}
	eng, err := NewEngine(ctx, cfg, EngineOptions{})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	path := tools.SessionPlanPath(dataDir, eng.Tree.ID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# 迁移计划\n1. 修改 a.go\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	reminder := eng.planModeReminder()
	for _, want := range []string{"<plan-mode-reminder>", "exit_plan_mode", path, "1. 修改 a.go", "只读"} {
		if !strings.Contains(reminder, want) {
			t.Fatalf("reminder is missing %q:\n%s", want, reminder)
		}
	}

	eng.Cfg.Mode = config.ModeBuild
	if got := eng.planModeReminder(); got != "" {
		t.Fatalf("build mode must not inject a plan reminder, got:\n%s", got)
	}
}

func TestExitPlanModeAdvertisedInDeferredPlanModeOnly(t *testing.T) {
	ctx := context.Background()
	cfg := config.Load(config.Overrides{
		Provider:   "demo",
		Cwd:        t.TempDir(),
		DataDir:    t.TempDir(),
		Mode:       config.ModePlan,
		DeferTools: true,
		Yes:        true,
	})
	eng, err := NewEngine(ctx, cfg, EngineOptions{})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	if _, ok := eng.Registry.Get(tools.ExitPlanModeToolName); !ok {
		t.Fatalf("Plan registry is missing %s", tools.ExitPlanModeToolName)
	}
	if names := definitionNames(eng.currentToolDefinitions()); !namesContain(names, tools.ExitPlanModeToolName) {
		t.Fatalf("deferred Plan mode should advertise %s: %v", tools.ExitPlanModeToolName, names)
	}

	eng.Cfg.Mode = config.ModeBuild
	if err := eng.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}
	if _, ok := eng.Registry.Get(tools.ExitPlanModeToolName); ok {
		t.Fatalf("%s must not be registered in Build mode", tools.ExitPlanModeToolName)
	}
	if names := definitionNames(eng.currentToolDefinitions()); namesContain(names, tools.ExitPlanModeToolName) {
		t.Fatalf("Build mode must not advertise %s: %v", tools.ExitPlanModeToolName, names)
	}
}
