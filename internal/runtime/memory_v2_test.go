package runtime

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

type memoryCaptureProvider struct {
	mu       sync.Mutex
	requests []*synth.CompletionRequest
	reply    string
}

func (p *memoryCaptureProvider) Complete(_ context.Context, req *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	p.mu.Lock()
	p.requests = append(p.requests, req)
	reply := p.reply
	p.mu.Unlock()
	return &synth.CompletionResponse{Content: reply}, nil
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
