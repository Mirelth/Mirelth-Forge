package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

type partialFailProvider struct{}

func (p *partialFailProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return nil, errors.New("boom")
}

func (p *partialFailProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk, 2)
	ch <- synth.Chunk{Content: "partial answer"}
	ch <- synth.Chunk{Error: "stream reasoning failed: %!w(<nil>)"}
	close(ch)
	return ch, nil
}

func (p *partialFailProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return nil, errors.New("boom")
}

func (p *partialFailProvider) Info() synth.ModelInfo { return synth.ModelInfo{Name: "partial-fail"} }

func newFailureEngine(t *testing.T) *Engine {
	t.Helper()
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{
		Provider: "openai", BaseURL: "http://127.0.0.1:1/v1", APIKey: "k",
		Model: "gpt-4o-mini", Cwd: cwd, DataDir: home, Mode: config.ModeBuild, Yes: true,
	})
	cfg.AutoMemory = false
	ctx := context.Background()
	eng, err := NewEngine(ctx, cfg, EngineOptions{AllowUnconfigured: true, Confirm: func(tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceYes }})
	if err != nil {
		t.Fatal(err)
	}
	eng.Provider = &partialFailProvider{}
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	return eng
}

func TestFailedTurnPersistsPartialAnswerAndUsage(t *testing.T) {
	eng := newFailureEngine(t)
	defer eng.Close()

	out, err := eng.RunTurn(context.Background(), "say something", nil, nil, nil, nil)
	if err == nil {
		t.Fatal("expected turn error")
	}
	if !strings.Contains(err.Error(), "stream reasoning failed: nil") {
		t.Fatalf("error not sanitized: %v", err)
	}
	if out == nil || !out.Truncated || out.Answer == "" {
		t.Fatalf("expected truncated output with partial answer, got %+v", out)
	}
	// The partial answer must survive in the persisted transcript.
	var found bool
	for _, n := range eng.Tree.Nodes {
		if n.Role == "assistant" && strings.Contains(n.Content, "partial answer") {
			found = true
		}
	}
	if !found {
		t.Fatal("partial assistant answer was not persisted to the session tree")
	}
	in, outTok, _ := eng.Tree.UsageTotals()
	if in == 0 && outTok == 0 {
		t.Fatal("failed turn recorded no usage")
	}
	// Reload from disk: a restart must see the partial answer and usage.
	reloaded, lerr := session.Load(eng.Cfg.DataDir, eng.Tree.ID)
	if lerr != nil {
		t.Fatalf("reload session: %v", lerr)
	}
	found = false
	for _, n := range reloaded.Nodes {
		if n.Role == "assistant" && strings.Contains(n.Content, "partial answer") {
			found = true
		}
	}
	if !found {
		t.Fatal("partial answer missing after session reload")
	}
	if rin, rout, _ := reloaded.UsageTotals(); rin == 0 && rout == 0 {
		t.Fatal("usage lost after session reload")
	}
}

type captureProvider struct {
	mu   sync.Mutex
	msgs []synth.ChatMessage
}

func (p *captureProvider) Complete(_ context.Context, req *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	p.record(req)
	return &synth.CompletionResponse{Content: "ok"}, nil
}

func (p *captureProvider) Stream(_ context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	p.record(req)
	ch := make(chan synth.Chunk, 2)
	ch <- synth.Chunk{Content: "ok", Done: true}
	close(ch)
	return ch, nil
}

func (p *captureProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return &synth.ToolCallResponse{Content: "ok"}, nil
}

func (p *captureProvider) Info() synth.ModelInfo { return synth.ModelInfo{Name: "capture"} }

func (p *captureProvider) record(req *synth.CompletionRequest) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if req != nil {
		p.msgs = append(p.msgs, req.Messages...)
	}
}

func (p *captureProvider) transcript() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var sb strings.Builder
	for _, m := range p.msgs {
		sb.WriteString(m.Content)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func TestRunTurnInjectsRecalledMemory(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	// Index-only memory: MEMORY.md entries are injected wholesale by the system
	// prompt, so use the FTS index to exercise query-based recall.
	idx, err := session.OpenMemoryIndex(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.Add("project", cwd, "构建命令必须使用 go test ./... -count=1", ""); err != nil {
		t.Fatal(err)
	}
	_ = idx.Close()
	cfg := config.Load(config.Overrides{
		Provider: "openai", BaseURL: "http://127.0.0.1:1/v1", APIKey: "k",
		Model: "gpt-4o-mini", Cwd: cwd, DataDir: home, Mode: config.ModeBuild, Yes: true,
	})
	cfg.AutoMemory = true
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	cp := &captureProvider{}
	eng.Provider = cp
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.RunTurn(context.Background(), "构建命令应该怎么跑？", nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := cp.transcript(); !strings.Contains(got, "<recalled-memory>") || !strings.Contains(got, "go test ./... -count=1") {
		t.Fatalf("memory block missing from prompt:\n%s", got)
	}
}

type verdictProvider struct{ verdict string }

func (p *verdictProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: p.verdict}, nil
}
func (p *verdictProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk, 1)
	ch <- synth.Chunk{Content: p.verdict, Done: true}
	close(ch)
	return ch, nil
}
func (p *verdictProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return &synth.ToolCallResponse{}, nil
}
func (p *verdictProvider) Info() synth.ModelInfo { return synth.ModelInfo{Name: "verdict"} }

func TestGoalEvaluator(t *testing.T) {
	eng := newFailureEngine(t)
	defer eng.Close()
	eng.Provider = &verdictProvider{verdict: "DONE tests pass and report exists"}
	if ok, reason, err := eng.judgeGoal(context.Background(), "write report"); err != nil || !ok || !strings.Contains(reason, "report exists") {
		t.Fatalf("done verdict: ok=%v reason=%q err=%v", ok, reason, err)
	}
	eng.Provider = &verdictProvider{verdict: "NOT_DONE missing tests for the new helper"}
	ok, reason, err := eng.judgeGoal(context.Background(), "write report")
	if err != nil || ok || !strings.Contains(reason, "missing tests") {
		t.Fatalf("not-done verdict: ok=%v reason=%q err=%v", ok, reason, err)
	}
	guardGoal := eng.Guard
	guardGoal.SetGoal("ship it")
	if guardGoal.Goal() != "ship it" {
		t.Fatalf("goal not stored: %q", guardGoal.Goal())
	}
	done, _, err := guardGoal.JudgeGoal(context.Background(), guardGoal.Goal())
	if err != nil || done {
		t.Fatalf("guard judge: done=%v err=%v", done, err)
	}
}

func TestDeferredToolsAdvertiseCoreThenRevealed(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(home, 0o755)
	cfg := config.Load(config.Overrides{
		Provider: "openai", BaseURL: "http://127.0.0.1:1/v1", APIKey: "k",
		Model: "gpt-4o-mini", Cwd: cwd, DataDir: home, Mode: config.ModeBuild, Yes: true,
		DeferTools: true,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	adv := eng.advertisedRegistry(eng.Registry)
	if adv == eng.Registry {
		t.Fatal("deferred mode should advertise a filtered registry")
	}
	if adv.Count() >= eng.Registry.Count() {
		t.Fatalf("advertised %d tools, full registry %d", adv.Count(), eng.Registry.Count())
	}
	if _, ok := adv.Get("lsp_symbols"); ok {
		t.Fatal("optional lsp tool should not be advertised yet")
	}
	eng.Guard.RevealTool("lsp_symbols")
	adv = eng.advertisedRegistry(eng.Registry)
	if _, ok := adv.Get("lsp_symbols"); !ok {
		t.Fatal("revealed tool should be advertised")
	}
}

type goalLoopProvider struct {
	verdicts []string
	judges   int
	streams  int
}

func (p *goalLoopProvider) Complete(_ context.Context, req *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	if len(req.Messages) > 0 && strings.Contains(req.Messages[0].Content, "completion evaluator") {
		v := p.verdicts[len(p.verdicts)-1]
		if p.judges < len(p.verdicts) {
			v = p.verdicts[p.judges]
		}
		p.judges++
		return &synth.CompletionResponse{Content: v}, nil
	}
	return &synth.CompletionResponse{Content: "judge-other"}, nil
}

func (p *goalLoopProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	p.streams++
	ch := make(chan synth.Chunk, 2)
	ch <- synth.Chunk{Content: fmt.Sprintf("step%d", p.streams), Done: true}
	close(ch)
	return ch, nil
}

func (p *goalLoopProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return &synth.ToolCallResponse{}, nil
}
func (p *goalLoopProvider) Info() synth.ModelInfo { return synth.ModelInfo{Name: "goal-loop"} }

func TestGoalAutoContinueLoop(t *testing.T) {
	root := t.TempDir()
	cwd, home := filepath.Join(root, "work"), filepath.Join(root, "home")
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(home, 0o755)
	cfg := config.Load(config.Overrides{
		Provider: "openai", BaseURL: "http://127.0.0.1:1/v1", APIKey: "k",
		Model: "gpt-4o-mini", Cwd: cwd, DataDir: home, Mode: config.ModeBuild, Yes: true,
		GoalContinuations: 2,
	})
	cfg.AutoMemory = false
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	gp := &goalLoopProvider{verdicts: []string{"NOT_DONE missing report", "DONE finished"}}
	eng.Provider = gp
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	eng.Guard.SetGoal("write report and tests")
	out, err := eng.RunTurn(context.Background(), "start", nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if gp.streams != 2 || gp.judges != 2 {
		t.Fatalf("streams=%d judges=%d, want 2/2", gp.streams, gp.judges)
	}
	if !strings.Contains(out.Answer, "step1") || !strings.Contains(out.Answer, "step2") {
		t.Fatalf("answer = %q", out.Answer)
	}
	var users int
	for _, n := range eng.Tree.Nodes {
		if n.Role == "user" {
			users++
		}
	}
	if users != 2 {
		t.Fatalf("user nodes = %d, want 2 (original + continuation)", users)
	}
}
