package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// planSameTurnProvider asks for exit_plan_mode first, then (after its tool
// result returns) asks for write_file in the same agent loop.
type planSameTurnProvider struct {
	mu    sync.Mutex
	calls int
}

func (p *planSameTurnProvider) Complete(_ context.Context, _ *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "done"}, nil
}

func (p *planSameTurnProvider) Stream(_ context.Context, _ *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk, 1)
	ch <- synth.Chunk{Content: "working", Done: true}
	close(ch)
	return ch, nil
}

func (p *planSameTurnProvider) CallTools(_ context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	toolResults := 0
	for _, m := range req.Messages {
		if m.Role == "tool" {
			toolResults++
		}
	}
	switch toolResults {
	case 0:
		return &synth.ToolCallResponse{ToolCalls: []synth.FunctionCall{{
			ID:        "tc-exit",
			Name:      tools.ExitPlanModeToolName,
			Arguments: `{"summary":"同回合写文件","plan":"1. 创建 same_turn.txt"}`,
		}}}, nil
	case 1:
		return &synth.ToolCallResponse{ToolCalls: []synth.FunctionCall{{
			ID:        "tc-write",
			Name:      "write_file",
			Arguments: `{"path":"same_turn.txt","content":"approved\n"}`,
		}}}, nil
	default:
		return &synth.ToolCallResponse{Content: "done"}, nil
	}
}

func (p *planSameTurnProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "plan-same-turn", Provider: "mock"}
}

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
	for _, want := range []string{"<plan-mode-reminder>", "exit_plan_mode", path, "1. 修改 a.go", "read-only"} {
		if !strings.Contains(reminder, want) {
			t.Fatalf("reminder is missing %q:\n%s", want, reminder)
		}
	}

	eng.Cfg.Mode = config.ModeBuild
	if got := eng.planModeReminder(); got != "" {
		t.Fatalf("build mode must not inject a plan reminder, got:\n%s", got)
	}
}

func TestInjectPlanReminderCoversMultimodalTextPart(t *testing.T) {
	msg := synth.Message{
		Role:    synth.RoleUser,
		Content: "看这张图",
	}
	synth.SetMessageContentParts(&msg, []synth.ContentPart{
		{Type: string(synth.ContentTypeText), Text: "看这张图"},
		{Type: string(synth.ContentTypeImageB64), Data: "aGVsbG8=", MIME: "image/png"},
	})
	reminder := "<plan-mode-reminder>exit_plan_mode</plan-mode-reminder>"
	injectPlanReminder(&msg, reminder)

	if !strings.Contains(msg.Content, reminder) {
		t.Fatalf("plain content lost the reminder: %q", msg.Content)
	}
	if len(msg.ContentParts) != 2 {
		t.Fatalf("content parts mutated: %+v", msg.ContentParts)
	}
	if !strings.Contains(msg.ContentParts[0].Text, reminder) || !strings.Contains(msg.ContentParts[0].Text, "看这张图") {
		t.Fatalf("text part lost the reminder: %+v", msg.ContentParts[0])
	}
	if msg.ContentParts[1].Type != string(synth.ContentTypeImageB64) {
		t.Fatalf("image part changed: %+v", msg.ContentParts[1])
	}

	// An image-first message with no text part gets a new leading text part so
	// runMultimodalTurn still sees the plan context.
	imageOnly := synth.Message{
		Role: synth.RoleUser,
	}
	synth.SetMessageContentParts(&imageOnly, []synth.ContentPart{{Type: string(synth.ContentTypeImageB64), Data: "aGVsbG8=", MIME: "image/png"}})
	injectPlanReminder(&imageOnly, reminder)
	if len(imageOnly.ContentParts) != 2 || imageOnly.ContentParts[0].Type != string(synth.ContentTypeText) {
		t.Fatalf("expected a leading text part, got %+v", imageOnly.ContentParts)
	}
	if !strings.Contains(imageOnly.ContentParts[0].Text, reminder) {
		t.Fatalf("leading text part missing reminder: %+v", imageOnly.ContentParts[0])
	}
}

func TestApprovedPlanUnlocksWritesInSameTurn(t *testing.T) {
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
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		AskUser: func(_ context.Context, _ tools.AskUserRequest) (tools.AskUserResponse, error) {
			return tools.AskUserResponse{Answer: tools.PlanApproveLabel, SelectedIndex: 0}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	exitTool, ok := eng.Registry.Get(tools.ExitPlanModeToolName)
	if !ok {
		t.Fatalf("Plan registry is missing %s", tools.ExitPlanModeToolName)
	}
	res, err := exitTool.Execute(ctx, json.RawMessage(`{"summary":"写输出文件","plan":"1. 创建 out.txt"}`))
	if err != nil || res.IsError {
		t.Fatalf("exit_plan_mode failed: res=%+v err=%v", res, err)
	}
	if eng.Cfg.Mode != config.ModeBuild {
		t.Fatalf("approval should switch to Build, got %q", eng.Cfg.Mode)
	}

	// The very next tool call in the same turn must pass the Plan gate because
	// the guard reads the live mode.
	writeTool, ok := eng.Registry.Get("write_file")
	if !ok {
		t.Fatal("write_file is not registered")
	}
	res, err = writeTool.Execute(ctx, json.RawMessage(`{"path":"out.txt","content":"approved\n"}`))
	if err != nil || res.IsError {
		t.Fatalf("write after approval was blocked: res=%+v err=%v", res, err)
	}
	raw, err := os.ReadFile(filepath.Join(cwd, "out.txt"))
	if err != nil {
		t.Fatalf("approved write did not land: %v", err)
	}
	if strings.TrimSpace(string(raw)) != "approved" {
		t.Fatalf("unexpected file content: %q", raw)
	}
}

func TestApprovedPlanUnlocksWriteInSameRunTurn(t *testing.T) {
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
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		AskUser: func(_ context.Context, _ tools.AskUserRequest) (tools.AskUserResponse, error) {
			return tools.AskUserResponse{Answer: tools.PlanApproveLabel, SelectedIndex: 0}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	provider := &planSameTurnProvider{}
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}

	out, err := eng.RunTurn(ctx, "执行计划", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if out == nil || out.Mode != config.ModeBuild {
		t.Fatalf("turn output mode = %+v, want build", out)
	}
	raw, err := os.ReadFile(filepath.Join(cwd, "same_turn.txt"))
	if err != nil {
		t.Fatalf("same-turn write after approval did not land: %v", err)
	}
	if strings.TrimSpace(string(raw)) != "approved" {
		t.Fatalf("unexpected file content: %q", raw)
	}
	provider.mu.Lock()
	calls := provider.calls
	provider.mu.Unlock()
	if calls < 2 {
		t.Fatalf("provider calls = %d, want exit then write", calls)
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
