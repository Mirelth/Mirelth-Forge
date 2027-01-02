package runtime

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

type memoryCaptureProvider struct {
	mu       sync.Mutex
	requests []*synth.CompletionRequest
	reply    string
	usage    synth.Usage
	delay    time.Duration
}

func (p *memoryCaptureProvider) Complete(_ context.Context, req *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	p.mu.Lock()
	p.requests = append(p.requests, req)
	reply, usage, delay := p.reply, p.usage, p.delay
	p.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	return &synth.CompletionResponse{Content: reply, Usage: usage}, nil
}

func (p *memoryCaptureProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	return nil, errors.New("stream unused in memory tests")
}

func (p *memoryCaptureProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return nil, errors.New("tools unused in memory tests")
}

func (p *memoryCaptureProvider) Info() synth.ModelInfo { return synth.ModelInfo{Name: "memory-fake"} }

func (p *memoryCaptureProvider) snapshot() []*synth.CompletionRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]*synth.CompletionRequest, len(p.requests))
	copy(out, p.requests)
	return out
}

func TestMemoryExtractionModeResolution(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FORGE_AUTO_MEMORY", "")
	t.Setenv("FORGE_MEMORY_EXTRACTION", "")

	cfg := config.Load(config.Overrides{Cwd: t.TempDir(), DataDir: dir})
	if cfg.MemoryExtractionMode() != config.MemoryExtractionLLM {
		t.Fatalf("default mode = %q, want llm", cfg.MemoryExtractionMode())
	}

	t.Setenv("FORGE_MEMORY_EXTRACTION", "heuristic")
	if got := config.Load(config.Overrides{Cwd: t.TempDir(), DataDir: dir}).MemoryExtractionMode(); got != config.MemoryExtractionHeuristic {
		t.Fatalf("env mode = %q, want heuristic", got)
	}

	t.Setenv("FORGE_MEMORY_EXTRACTION", "")
	t.Setenv("FORGE_AUTO_MEMORY", "0")
	if got := config.Load(config.Overrides{Cwd: t.TempDir(), DataDir: dir}).MemoryExtractionMode(); got != config.MemoryExtractionOff {
		t.Fatalf("autoMemory=off mode = %q, want off", got)
	}

	if got := (config.Config{AutoMemory: true, MemoryExtraction: "off"}).MemoryExtractionMode(); got != config.MemoryExtractionOff {
		t.Fatalf("explicit off mode = %q, want off", got)
	}
	if got := (config.Config{AutoMemory: false, MemoryExtraction: "llm"}).MemoryExtractionMode(); got != config.MemoryExtractionOff {
		t.Fatalf("autoMemory master switch = %q, want off", got)
	}
}

func TestMemoryExtractionSurvivesConfigRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{
		Provider: "demo", Cwd: t.TempDir(), DataDir: dir,
		AutoMemory: true, MemoryExtraction: config.MemoryExtractionHeuristic,
	}
	if err := config.SaveNonSensitive(cfg); err != nil {
		t.Fatalf("SaveNonSensitive: %v", err)
	}
	t.Setenv("FORGE_MEMORY_EXTRACTION", "")
	t.Setenv("FORGE_AUTO_MEMORY", "")
	loaded := config.Load(config.Overrides{Cwd: cfg.Cwd, DataDir: dir})
	if loaded.MemoryExtractionMode() != config.MemoryExtractionHeuristic {
		t.Fatalf("round-tripped mode = %q, want heuristic", loaded.MemoryExtractionMode())
	}
}

func TestMemoryCompleterSkipsOfflineProviders(t *testing.T) {
	for _, provider := range []string{"demo", "mock"} {
		eng := &Engine{Cfg: config.Config{Provider: provider, AutoMemory: true, MemoryExtraction: config.MemoryExtractionLLM}}
		eng.Provider = &memoryCaptureProvider{}
		if _, ok := eng.memoryCompleter(); ok {
			t.Fatalf("%s provider should not be used for extraction", provider)
		}
	}
	eng := &Engine{Cfg: config.Config{Provider: "openai", AutoMemory: true, MemoryExtraction: config.MemoryExtractionLLM}}
	eng.Provider = &unconfiguredProvider{provider: "openai"}
	if _, ok := eng.memoryCompleter(); ok {
		t.Fatal("unconfigured provider should not be used for extraction")
	}
}

func TestRememberTurnUsesLLMAndConsolidates(t *testing.T) {
	dataDir, cwd := t.TempDir(), t.TempDir()
	provider := &memoryCaptureProvider{reply: `{"memories":[{"category":"fact_decision","content":"本项目使用 pnpm 作为包管理器","scope":"project","importance":1.5}]}`}
	eng := &Engine{
		Cfg: config.Config{
			Provider: "openai", Model: "gpt-4o-mini", DataDir: dataDir, Cwd: cwd,
			AutoMemory: true, MemoryExtraction: config.MemoryExtractionLLM,
		},
		Provider: provider,
	}
	eng.rememberTurnAsync("这个项目使用 pnpm 作为包管理器", "")

	recs := waitForMemory(t, dataDir, cwd, "pnpm")
	if len(recs) == 0 {
		t.Fatal("LLM-extracted memory was not persisted")
	}
	if !strings.Contains(recs[0].Content, "pnpm") {
		t.Fatalf("stored = %q, want the LLM content", recs[0].Content)
	}
	reqs := provider.snapshot()
	if len(reqs) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(reqs))
	}
	if reqs[0].Model != "gpt-4o-mini" {
		t.Fatalf("model = %q, want the engine model", reqs[0].Model)
	}
	if len(reqs[0].Messages) != 2 || !strings.Contains(reqs[0].Messages[0].Content, "user_preference") {
		t.Fatalf("prompt did not carry the category schema: %+v", reqs[0].Messages)
	}
}

func TestRememberTurnDemoProviderStaysHeuristic(t *testing.T) {
	dataDir, cwd := t.TempDir(), t.TempDir()
	provider := &memoryCaptureProvider{}
	eng := &Engine{
		Cfg: config.Config{
			Provider: "demo", Model: "synth-demo", DataDir: dataDir, Cwd: cwd,
			AutoMemory: true, MemoryExtraction: config.MemoryExtractionLLM,
		},
		Provider: provider,
	}
	eng.rememberTurnAsync("记住：本项目使用 pnpm 作为包管理器", "")

	recs := waitForMemory(t, dataDir, cwd, "pnpm")
	if len(recs) == 0 {
		t.Fatal("heuristic fallback did not persist the memory")
	}
	if calls := provider.snapshot(); len(calls) != 0 {
		t.Fatalf("demo provider was called %d times, want no network attempt", len(calls))
	}
}

func TestRememberTurnSkipsWhenOff(t *testing.T) {
	dataDir, cwd := t.TempDir(), t.TempDir()
	provider := &memoryCaptureProvider{reply: `{"memories":[]}`}
	eng := &Engine{
		Cfg: config.Config{
			Provider: "openai", DataDir: dataDir, Cwd: cwd,
			AutoMemory: false, MemoryExtraction: config.MemoryExtractionLLM,
		},
		Provider: provider,
	}
	eng.rememberTurnAsync("记住：本项目使用 pnpm 作为包管理器", "")
	if calls := provider.snapshot(); len(calls) != 0 {
		t.Fatalf("provider called while extraction is off")
	}
	if recs, err := session.SearchPersistentMemory(dataDir, cwd, "pnpm", 5); err == nil && len(recs) > 0 {
		t.Fatalf("memory persisted while extraction is off: %+v", recs)
	}
}

// waitForMemory polls the index until the asynchronous pass lands or the budget
// expires; extraction is deliberately off the critical path.
func waitForMemory(t *testing.T, dataDir, cwd, query string) []session.MemoryRecord {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		recs, err := session.SearchPersistentMemory(dataDir, cwd, query, 8)
		if err == nil && len(recs) > 0 {
			return recs
		}
		if time.Now().After(deadline) {
			if err != nil {
				t.Fatalf("SearchPersistentMemory: %v", err)
			}
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRememberTurnRecordsExtractionUsage(t *testing.T) {
	dataDir, cwd := t.TempDir(), t.TempDir()
	tree := session.NewTree(cwd)
	provider := &memoryCaptureProvider{
		reply: `{"memories":[{"category":"fact_decision","content":"本项目使用 pnpm 作为包管理器","scope":"project"}]}`,
		usage: synth.Usage{PromptTokens: 120, CompletionTokens: 30, TotalTokens: 150},
	}
	eng := &Engine{
		Cfg: config.Config{
			Provider: "openai", Model: "gpt-4o-mini", DataDir: dataDir, Cwd: cwd,
			AutoMemory: true, MemoryExtraction: config.MemoryExtractionLLM,
		},
		Provider: provider,
		Tree:     tree,
		Cost:     synth.NewCostTracker(config.SynthPricingMap(), nil),
	}
	eng.rememberTurnAsync("这个项目使用 pnpm 作为包管理器", "")
	if recs := waitForMemory(t, dataDir, cwd, "pnpm"); len(recs) == 0 {
		t.Fatal("memory not persisted")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		in, out, _ := tree.UsageTotals()
		if in >= 120 && out >= 30 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("usage not recorded: in=%d out=%d", in, out)
		}
		time.Sleep(10 * time.Millisecond)
	}
	found := false
	for _, rec := range eng.Cost.Records() {
		if rec.AgentName == memoryExtractionAgent {
			found = true
			if rec.PromptTokens != 120 || rec.CompletionTokens != 30 {
				t.Fatalf("cost record tokens = %d/%d, want 120/30", rec.PromptTokens, rec.CompletionTokens)
			}
		}
	}
	if !found {
		t.Fatal("cost ledger has no memory-extraction record")
	}
	if snap := eng.UsageSnapshot(); snap.InputTokens < 120 || snap.OutputTokens < 30 {
		t.Fatalf("usage snapshot = %d/%d, want the extraction tokens", snap.InputTokens, snap.OutputTokens)
	}
}

func TestMemoryExtractionSkipsLLMWhenContextExhausted(t *testing.T) {
	dataDir, cwd := t.TempDir(), t.TempDir()
	tree := session.NewTree(cwd)
	tree.Append("user", strings.Repeat("x", 8000), "", 0)
	provider := &memoryCaptureProvider{reply: `{"memories":[]}`}
	eng := &Engine{
		Cfg: config.Config{
			Provider: "openai", Model: "gpt-4o-mini", DataDir: dataDir, Cwd: cwd,
			ContextLength: 1000, AutoMemory: true, MemoryExtraction: config.MemoryExtractionLLM,
		},
		Provider: provider,
		Tree:     tree,
	}
	eng.rememberTurnAsync("记住：本项目使用 pnpm 作为包管理器", "")
	if recs := waitForMemory(t, dataDir, cwd, "pnpm"); len(recs) == 0 {
		t.Fatal("heuristic fallback did not persist the memory")
	}
	if calls := provider.snapshot(); len(calls) != 0 {
		t.Fatalf("provider was called %d times with an exhausted context", len(calls))
	}
}

func TestCloseDrainsExtraction(t *testing.T) {
	dataDir, cwd := t.TempDir(), t.TempDir()
	provider := &memoryCaptureProvider{
		reply: `{"memories":[{"category":"fact_decision","content":"本项目使用 pnpm 作为包管理器","scope":"project"}]}`,
		delay: 120 * time.Millisecond,
	}
	eng := &Engine{
		Cfg: config.Config{
			Provider: "openai", Model: "gpt-4o-mini", DataDir: dataDir, Cwd: cwd,
			AutoMemory: true, MemoryExtraction: config.MemoryExtractionLLM,
		},
		Provider: provider,
	}
	eng.rememberTurnAsync("这个项目使用 pnpm 作为包管理器", "")
	eng.Close()
	if calls := provider.snapshot(); len(calls) != 1 {
		t.Fatalf("provider calls = %d, want the pass to run before Close returns", len(calls))
	}
	recs, err := session.SearchPersistentMemory(dataDir, cwd, "pnpm", 5)
	if err != nil {
		t.Fatalf("SearchPersistentMemory: %v", err)
	}
	if len(recs) == 0 {
		t.Fatal("Close returned before the extraction write landed")
	}
}

func TestTwoEnginesRunExtractionIndependently(t *testing.T) {
	newEngine := func(t *testing.T) (*Engine, string, string) {
		t.Helper()
		dataDir, cwd := t.TempDir(), t.TempDir()
		eng := &Engine{
			Cfg: config.Config{
				Provider: "openai", Model: "gpt-4o-mini", DataDir: dataDir, Cwd: cwd,
				AutoMemory: true, MemoryExtraction: config.MemoryExtractionLLM,
			},
			Provider: &memoryCaptureProvider{
				reply: `{"memories":[{"category":"fact_decision","content":"本项目使用 pnpm 作为包管理器","scope":"project"}]}`,
				delay: 40 * time.Millisecond,
			},
		}
		return eng, dataDir, cwd
	}

	a, aDir, aCwd := newEngine(t)
	b, bDir, bCwd := newEngine(t)
	a.rememberTurnAsync("这个项目使用 pnpm 作为包管理器", "")
	b.rememberTurnAsync("这个项目使用 pnpm 作为包管理器", "")
	a.Close()
	b.Close()

	for _, tc := range []struct{ dir, cwd string }{{aDir, aCwd}, {bDir, bCwd}} {
		recs, err := session.SearchPersistentMemory(tc.dir, tc.cwd, "pnpm", 5)
		if err != nil {
			t.Fatalf("SearchPersistentMemory: %v", err)
		}
		if len(recs) == 0 {
			t.Fatalf("engine at %s lost its extraction pass", tc.dir)
		}
	}
}

func TestMultimodalTurnTriggersExtraction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"content\":\"看到了图片\"},\"finish_reason\":\"stop\"}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c2","choices":[{"message":{"role":"assistant","content":"非记忆响应"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()

	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "shot.png"), []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{
		Provider: "openai", BaseURL: srv.URL, APIKey: "sk-mm-test",
		Model: "gpt-4o", Cwd: cwd, DataDir: home, Yes: true,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	out, err := eng.RunTurn(context.Background(), "记住：本项目使用 pnpm 作为包管理器 @shot.png", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn multimodal: %v", err)
	}
	if out.Answer == "" {
		t.Fatal("multimodal turn produced no answer")
	}
	if recs := waitForMemory(t, home, cwd, "pnpm"); len(recs) == 0 {
		t.Fatal("multimodal-only turn did not trigger memory extraction")
	}
}

func TestExtractionUsageKeepsRequestAttribution(t *testing.T) {
	dataDir, cwd := t.TempDir(), t.TempDir()
	tree := session.NewTree(cwd)
	provider := &memoryCaptureProvider{
		reply: `{"memories":[]}`,
		usage: synth.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120},
		delay: 200 * time.Millisecond,
	}
	eng := &Engine{
		Cfg: config.Config{
			Provider: "openai", Model: "gpt-4o-mini", DataDir: dataDir, Cwd: cwd,
			AutoMemory: true, MemoryExtraction: config.MemoryExtractionLLM,
		},
		Provider: provider,
		Tree:     tree,
		Cost:     synth.NewCostTracker(config.SynthPricingMap(), nil),
	}
	wantSID := eng.MemorySessionID()
	eng.rememberTurnAsync("这个项目使用 pnpm 作为包管理器", "")

	// Wait until the provider call is in flight, then switch model and branch.
	deadline := time.Now().Add(3 * time.Second)
	for len(provider.snapshot()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("extraction call never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	eng.Cfg.Model = "gpt-4o-mini-alt"
	if err := tree.Fork("feature/cost", ""); err != nil {
		t.Fatalf("Fork: %v", err)
	}

	for {
		var rec *synth.CostRecord
		for _, r := range eng.Cost.Records() {
			if r.AgentName == memoryExtractionAgent {
				rec = &r
				break
			}
		}
		if rec != nil {
			if rec.Model != "gpt-4o-mini" {
				t.Fatalf("record model = %q, want the request model gpt-4o-mini", rec.Model)
			}
			if rec.SessionID != wantSID {
				t.Fatalf("record session = %q, want the captured %q", rec.SessionID, wantSID)
			}
			if rec.PromptTokens != 100 || rec.CompletionTokens != 20 {
				t.Fatalf("record tokens = %d/%d, want 100/20", rec.PromptTokens, rec.CompletionTokens)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no memory-extraction cost record")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestExtractionUsageStaysOnRequestTreeAfterResume(t *testing.T) {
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
		Model: "gpt-4o-mini", Cwd: cwd, DataDir: home, Yes: true,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	provider := &memoryCaptureProvider{
		reply: `{"memories":[]}`,
		usage: synth.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120},
		delay: 300 * time.Millisecond,
	}
	eng.Provider = provider
	oldTree := eng.Tree
	wantSID := eng.MemorySessionID()
	eng.rememberTurnAsync("这个项目使用 pnpm 作为包管理器", "")

	deadline := time.Now().Add(3 * time.Second)
	for len(provider.snapshot()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("extraction call never started")
		}
		time.Sleep(5 * time.Millisecond)
	}

	newTree := session.NewTree(cwd)
	if err := eng.ResumeSession(context.Background(), newTree); err != nil {
		t.Fatalf("ResumeSession: %v", err)
	}

	for {
		var rec *synth.CostRecord
		for _, r := range eng.Cost.Records() {
			if r.AgentName == memoryExtractionAgent {
				rec = &r
				break
			}
		}
		if rec != nil {
			if rec.Model != "gpt-4o-mini" || rec.SessionID != wantSID {
				t.Fatalf("record = model %q sid %q, want gpt-4o-mini/%q", rec.Model, rec.SessionID, wantSID)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no memory-extraction cost record")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if in, out, _ := oldTree.UsageTotals(); in < 100 || out < 20 {
		t.Fatalf("request-time tree usage = %d/%d, want the extraction tokens", in, out)
	}
	if eng.Tree != newTree {
		t.Fatal("ResumeSession did not replace the active tree")
	}
	if in, out, _ := newTree.UsageTotals(); in != 0 || out != 0 {
		t.Fatalf("resumed tree usage = %d/%d, want 0", in, out)
	}
}
