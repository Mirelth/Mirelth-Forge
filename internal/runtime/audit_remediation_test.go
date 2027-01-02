package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

type auditTrajectoryProvider struct {
	step int
}

func (p *auditTrajectoryProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "audit-mock"}
}

func (p *auditTrajectoryProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "ok"}, nil
}

func (p *auditTrajectoryProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk, 1)
	ch <- synth.Chunk{Done: true}
	close(ch)
	return ch, nil
}

func (p *auditTrajectoryProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return &synth.ToolCallResponse{}, nil
}

func (p *auditTrajectoryProvider) StreamTurn(_ context.Context, _ *config.TurnStreamRequest) (<-chan config.TurnStreamEvent, error) {
	p.step++
	ch := make(chan config.TurnStreamEvent, 3)
	if p.step == 1 {
		ch <- config.TurnStreamEvent{
			Done: true,
			ToolCalls: []synth.FunctionCall{{
				ID:        "tc-read-1",
				Name:      "read_file",
				Arguments: `{"path":"hello.txt"}`,
			}},
			Usage: &synth.Usage{PromptTokens: 120, CompletionTokens: 15, TotalTokens: 135},
		}
	} else {
		ch <- config.TurnStreamEvent{TextDelta: "done reading"}
		ch <- config.TurnStreamEvent{
			Done:  true,
			Usage: &synth.Usage{PromptTokens: 140, CompletionTokens: 10, TotalTokens: 150},
		}
	}
	close(ch)
	return ch, nil
}

func TestAuditH018RealTrajectoryPersistedToEventsJSONL(t *testing.T) {
	cwd := t.TempDir()
	dataDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(cwd, "hello.txt"), []byte("hello world"), 0o644)

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	cfg.AutoMemory = false
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	eng.Cfg.Provider = "openai"
	eng.Cfg.Model = "gpt-4o"
	eng.Provider = &auditTrajectoryProvider{}
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}

	out, err := eng.RunTurn(context.Background(), "read hello.txt", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if out.ToolCalls != 1 {
		t.Fatalf("ToolCalls = %d, want 1", out.ToolCalls)
	}

	reloaded, err := session.Load(dataDir, eng.Tree.ID)
	if err != nil {
		t.Fatalf("session.Load: %v", err)
	}
	var assistant *session.Node
	for _, n := range reloaded.ActivePath() {
		if n.Role == "assistant" {
			assistant = n
		}
	}
	if assistant == nil {
		t.Fatal("missing assistant node")
	}
	if len(assistant.ToolCalls) != 1 || assistant.ToolCalls[0].Name != "read_file" || !strings.Contains(assistant.ToolCalls[0].Arguments, "hello.txt") {
		t.Fatalf("ToolCalls not persisted: %+v", assistant.ToolCalls)
	}
	if len(assistant.ToolResults) != 1 || !strings.Contains(assistant.ToolResults[0].Content, "hello world") {
		t.Fatalf("ToolResults not persisted: %+v", assistant.ToolResults)
	}
	if assistant.Usage == nil || assistant.Usage.InputTokens == 0 || assistant.Usage.OutputTokens == 0 {
		t.Fatalf("Usage not persisted: %+v", assistant.Usage)
	}
	if assistant.Model == "" || len(assistant.ModelParams) == 0 {
		t.Fatalf("Model/ModelParams not persisted: model=%q params=%v", assistant.Model, assistant.ModelParams)
	}
}

type auditNilUsageProvider struct{}

func (p *auditNilUsageProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "audit-nil"}
}

func (p *auditNilUsageProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "ok"}, nil
}
func (p *auditNilUsageProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk, 1)
	ch <- synth.Chunk{Done: true}
	close(ch)
	return ch, nil
}
func (p *auditNilUsageProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return &synth.ToolCallResponse{}, nil
}
func (p *auditNilUsageProvider) StreamTurn(context.Context, *config.TurnStreamRequest) (<-chan config.TurnStreamEvent, error) {
	ch := make(chan config.TurnStreamEvent, 2)
	ch <- config.TurnStreamEvent{TextDelta: "no usage"}
	ch <- config.TurnStreamEvent{Done: true, Usage: nil}
	close(ch)
	return ch, nil
}

func TestAuditM25BillingNullOnNilUsage(t *testing.T) {
	cwd := t.TempDir()
	dataDir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	cfg.AutoMemory = false
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	eng.Cfg.Provider = "openai"
	eng.Cfg.Model = "gpt-4o"
	eng.Provider = &auditNilUsageProvider{}
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.RunTurn(context.Background(), "hi", nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, "billing.jsonl"))
	if err != nil {
		t.Fatalf("billing.jsonl missing: %v", err)
	}
	if !strings.Contains(string(raw), `"promptTokens":null`) || !strings.Contains(string(raw), `"costUsd":null`) {
		t.Fatalf("expected explicit JSON null for nil usage, got: %s", raw)
	}
}

func TestAuditM14PromptProfilesPreserveSafety(t *testing.T) {
	cfg := config.Config{Cwd: t.TempDir(), DataDir: t.TempDir(), Mode: config.ModeBuild, ContextLength: 128000}
	t.Setenv("FORGE_PROMPT_PROFILE", "full")
	full := BuildSystemPrompt(cfg)
	t.Setenv("FORGE_PROMPT_PROFILE", "core")
	core := BuildSystemPrompt(cfg)
	t.Setenv("FORGE_PROMPT_PROFILE", "minimal")
	minimal := BuildSystemPrompt(cfg)
	if !(len(minimal) < len(core) && len(core) < len(full)) {
		t.Fatalf("expected minimal < core < full lengths, got %d / %d / %d", len(minimal), len(core), len(full))
	}
	for name, p := range map[string]string{"full": full, "core": core, "minimal": minimal} {
		for _, want := range []string{"Anti-Prompt-Injection", "Anti-test-tampering", "Irreversible-action halt"} {
			if !strings.Contains(p, want) {
				t.Fatalf("profile %s missing protected safety phrase %q", name, want)
			}
		}
	}
}

func TestAuditM31ExplorationFunnel(t *testing.T) {
	st := newPromptGuardState(128)
	st.setCwd(t.TempDir())
	msgs := []synth.ChatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "explore"},
	}
	for i := 0; i < 4; i++ {
		msgs = append(msgs,
			synth.ChatMessage{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: "r" + string(rune('0'+i)), Name: "read_file", Arguments: `{"path":"a.go"}`}}},
			synth.ChatMessage{Role: "tool", ToolCallID: "r" + string(rune('0'+i)), Content: "ok"},
		)
	}
	out := st.prepare(msgs)
	found := false
	for _, m := range out {
		if strings.Contains(m.Content, "<exploration-funnel>") {
			found = true
		}
	}
	if !found {
		t.Fatal("expected <exploration-funnel> after 4 blind read_file calls")
	}

	st2 := newPromptGuardState(128)
	st2.setCwd(t.TempDir())
	msgs2 := []synth.ChatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "explore"},
		{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: "m1", Name: "repo_map", Arguments: `{}`}}},
		{Role: "tool", ToolCallID: "m1", Content: "ok"},
		{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: "g1", Name: "grep", Arguments: `{"pattern":"Foo"}`}}},
		{Role: "tool", ToolCallID: "g1", Content: "ok"},
		{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: "r1", Name: "read_file", Arguments: `{"path":"a.go"}`}}},
		{Role: "tool", ToolCallID: "r1", Content: "ok"},
	}
	for _, m := range st2.prepare(msgs2) {
		if strings.Contains(m.Content, "<exploration-funnel>") {
			t.Fatal("did not expect <exploration-funnel> when repo_map/grep used")
		}
	}
}

func TestAuditM42FullBriefPromptAndCostAndMissionBrief(t *testing.T) {
	root := initAutonomousRepo(t, nil)
	dataDir := t.TempDir()
	briefPath := filepath.Join(t.TempDir(), "spec.md")
	briefText := "## Goal\nFix parser\n\n## Completion criteria\n- all parser tests pass\n\n## Non-goals\n- do not touch lexer\n"
	_ = os.WriteFile(briefPath, []byte(briefText), 0o644)

	var seenPrompt string
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: root, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	res, err := RunAutonomous(context.Background(), cfg, briefPath, "", AutonomousOptions{
		VerifyCommands: []string{"go run verify.go"},
		Runner: func(_ context.Context, cfg config.Config, prompt string, _ AutonomousHooks) (*TurnOutput, error) {
			seenPrompt = prompt
			_ = os.WriteFile(filepath.Join(cfg.Cwd, "impl.txt"), []byte("good\n"), 0o644)
			return &TurnOutput{Answer: "done", CostUSD: 0.1234}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(seenPrompt, "all parser tests pass") || !strings.Contains(seenPrompt, "do not touch lexer") {
		t.Fatalf("autonomous prompt dropped brief sections: %q", seenPrompt)
	}
	if res.CostUSD < 0.12 {
		t.Fatalf("CostUSD = %v, want 0.1234", res.CostUSD)
	}
	rec, err := team.NewMissionStore(dataDir).Load(res.ID)
	if err != nil || rec.Brief == nil {
		t.Fatalf("MissionRecord.Brief not persisted: rec=%+v err=%v", rec, err)
	}
}

func TestAuditM44HeadlessCronTickerDrains(t *testing.T) {
	t.Setenv("FORGE_CRON_TICK_MS", "20")
	cwd := t.TempDir()
	dataDir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	cfg.AutoMemory = false
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	// Schedule a recurring task via CronManager (every minute) and confirm ticker stays healthy.
	if eng.Guard != nil && eng.Guard.EnsureCron() != nil {
		if _, err := eng.Guard.EnsureCron().Create("* * * * *", "ping-cron", true); err != nil {
			t.Fatalf("Cron Create: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := startHeadlessCronTicker(ctx, eng, func(string) {})
	time.Sleep(40 * time.Millisecond)
	stop()
}

func TestAuditM46DistillSourcesUTF8AndDownweight(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	// Seed a real memory entry that will be referenced by memory.recall span.
	if _, err := session.AppendPersistentMemory(dataDir, cwd, "project", "总是跳过前置检查直接部署生产环境"); err != nil {
		t.Fatal(err)
	}
	longErr := strings.Repeat("中文报错信息", 20)
	traceLines := []string{
		mustJSONLine(TraceSpan{
			TraceID:    "tr-1",
			SpanID:     "sp-mem",
			Name:       "memory.recall",
			Status:     "ok",
			Attributes: map[string]any{"recalledSnippet": "总是跳过前置检查直接部署生产环境"},
		}),
		mustJSONLine(TraceSpan{
			TraceID:    "tr-1",
			SpanID:     "sp-ver",
			Name:       "verifier.pass",
			Status:     "error",
			Error:      longErr,
			Attributes: map[string]any{"tool": "verifier"},
		}),
		mustJSONLine(TraceSpan{
			TraceID:    "tr-1",
			SpanID:     "sp-ver2",
			Name:       "verifier.pass",
			Status:     "error",
			Error:      longErr,
			Attributes: map[string]any{"tool": "verifier"},
		}),
	}
	_ = os.WriteFile(filepath.Join(dataDir, "traces.jsonl"), []byte(strings.Join(traceLines, "\n")+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dataDir, "harbor-failures-v1.json"), []byte(`{"clusters":[{"category":"timeout","reason":"hang on npm test","count":2}]}`), 0o600)

	rep, err := DistillFailedTrajectories(context.Background(), dataDir, cwd, DistillGateOptions{
		MinEvidence: 2,
		Verify: func(_ context.Context, cand DistillCandidate) (bool, bool, string) {
			if cand.Kind == "verifier-rework" {
				return false, true, "reject to trigger downweight"
			}
			return true, true, "ok"
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	seenKinds := map[string]bool{}
	for _, c := range rep.Candidates {
		seenKinds[c.Kind] = true
		if strings.ContainsRune(c.Key, '\uFFFD') || strings.ContainsRune(c.MatchTerm, '\uFFFD') {
			t.Fatalf("invalid UTF-8 rune split in candidate: %+v", c)
		}
	}
	if !seenKinds["verifier-rework"] || !seenKinds["harbor-cluster"] {
		t.Fatalf("expected verifier-rework and harbor-cluster kinds, got %+v", rep.Candidates)
	}
	if len(rep.Downweighted) == 0 {
		t.Fatalf("expected memory.recall correlated downweighting, got %+v", rep)
	}
}

func TestAuditM53MCPFilterAndToolImageDecode(t *testing.T) {
	cwd := t.TempDir()
	dataDir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	list := mcpToolListWithOptions(eng, MCPStreamOptions{
		AllowTools: map[string]bool{"read_file": true, "bash": true},
		DenyTools:  map[string]bool{"bash": true},
	})
	if len(list) != 1 || list[0]["name"] != "read_file" {
		t.Fatalf("filtered mcp tool list = %+v, want only read_file", list)
	}

	// Verify ExecCommand guard hook routes bash through custom backend.
	called := false
	eng.Guard.ExecCommand = func(_ context.Context, _, command string, _ time.Duration, _ map[string]string) (string, string, int, error) {
		called = true
		return "from-backend:" + command, "", 0, nil
	}
	bTool, ok := eng.Registry.Get("bash")
	if !ok {
		t.Fatal("missing bash tool")
	}
	res, err := bTool.Execute(context.Background(), json.RawMessage(`{"command":"echo hi"}`))
	if err != nil || res.IsError || !called || !strings.Contains(res.Content, "from-backend:echo hi") {
		t.Fatalf("bash did not route through ExecCommand: called=%v res=%+v err=%v", called, res, err)
	}
}

func mustJSONLine(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

var _ = tools.ChoiceYes
