package runtime

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func newToolSearchEngine(t *testing.T, deferTools bool) *Engine {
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
		Provider: "demo", Model: "gpt-4o-mini",
		Cwd: cwd, DataDir: home, Mode: config.ModeBuild, Yes: true,
		DeferTools:   deferTools,
		NoDeferTools: !deferTools,
	})
	cfg.AutoMemory = false
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	return eng
}

// schemaCaptureProvider records the tool schemas published before each model
// request and asks for tool_search on the first CallTools round.
type schemaCaptureProvider struct {
	mu        sync.Mutex
	pending   []string
	perStream [][]string
	perCall   [][]string
	streams   int
}

func (p *schemaCaptureProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "finished"}, nil
}

func (p *schemaCaptureProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	p.mu.Lock()
	p.streams++
	p.perStream = append(p.perStream, append([]string(nil), p.pending...))
	p.mu.Unlock()
	ch := make(chan synth.Chunk, 2)
	ch <- synth.Chunk{Content: "working"}
	ch <- synth.Chunk{Content: "done", Done: true}
	close(ch)
	return ch, nil
}

func (p *schemaCaptureProvider) CallTools(_ context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.mu.Lock()
	streams := p.streams
	p.perCall = append(p.perCall, definitionNames(req.Tools))
	p.mu.Unlock()
	if streams == 1 {
		return &synth.ToolCallResponse{
			ToolCalls: []synth.FunctionCall{{
				ID: "call-1", Name: "tool_search", Arguments: `{"query":"lsp"}`,
			}},
		}, nil
	}
	return &synth.ToolCallResponse{Content: "finished"}, nil
}

func (p *schemaCaptureProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "schema-capture", SupportsTools: true}
}

func (p *schemaCaptureProvider) SetToolDefinitions(defs []synth.ToolDefinition) {
	p.mu.Lock()
	p.pending = definitionNames(defs)
	p.mu.Unlock()
}

func (p *schemaCaptureProvider) streamsSnapshot() [][]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([][]string, len(p.perStream))
	for i, names := range p.perStream {
		out[i] = append([]string(nil), names...)
	}
	return out
}

func (p *schemaCaptureProvider) callsSnapshot() [][]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([][]string, len(p.perCall))
	for i, names := range p.perCall {
		out[i] = append([]string(nil), names...)
	}
	return out
}

func definitionNames(defs []synth.ToolDefinition) []string {
	names := make([]string, 0, len(defs))
	for _, def := range defs {
		names = append(names, def.Function.Name)
	}
	return names
}

func namesContain(names []string, want string) bool {
	for _, name := range names {
		if name == want {
			return true
		}
	}
	return false
}

// TestToolSearchRevealsSchemasWithinSameTurn drives a full RunTurn: the first
// model request advertises core tools, tool_search reveals lsp_symbols, and the
// very next request of the same turn must already carry its schema.
func TestToolSearchRevealsSchemasWithinSameTurn(t *testing.T) {
	eng := newToolSearchEngine(t, true)
	provider := &schemaCaptureProvider{}
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}

	if _, err := eng.RunTurn(context.Background(), "find a symbol helper", nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !namesContain(eng.Guard.RevealedTools(), "lsp_symbols") {
		t.Fatalf("tool_search did not reveal lsp_symbols: %v", eng.Guard.RevealedTools())
	}

	streams := provider.streamsSnapshot()
	if len(streams) < 2 {
		t.Fatalf("expected at least two model requests in one turn, got %d", len(streams))
	}
	if !namesContain(streams[0], "tool_search") {
		t.Fatalf("first request should advertise core tools: %v", streams[0])
	}
	if namesContain(streams[0], "lsp_symbols") {
		t.Fatalf("lsp_symbols must not be advertised before tool_search: %v", streams[0])
	}
	if !namesContain(streams[1], "lsp_symbols") {
		t.Fatalf("second request did not advertise the revealed tool: %v", streams[1])
	}
	if !namesContain(streams[1], "tool_search") {
		t.Fatalf("core tools must stay advertised: %v", streams[1])
	}

	// CallTools must carry the same refreshed set as the stream it follows:
	// otherwise the streamed tool calls cannot be matched to this call and
	// providers fall back to a second request with stale schemas.
	calls := provider.callsSnapshot()
	if len(calls) < 2 {
		t.Fatalf("expected two CallTools rounds, got %d", len(calls))
	}
	if namesContain(calls[0], "lsp_symbols") {
		t.Fatalf("first CallTools advertised an unrevealed tool: %v", calls[0])
	}
	if !namesContain(calls[1], "lsp_symbols") {
		t.Fatalf("second CallTools kept the stale tool set: %v", calls[1])
	}
}

// TestCurrentToolDefinitionsTracksReveals covers the registry side without a
// provider: tainted/deferred filtering stays intact and the live advertised
// registry gains revealed tools so the agent executor can run them.
func TestCurrentToolDefinitionsTracksReveals(t *testing.T) {
	eng := newToolSearchEngine(t, true)
	before := eng.currentToolDefinitions()
	if !namesContain(definitionNames(before), "tool_search") {
		t.Fatalf("core tool_search missing from deferred advertisement: %v", definitionNames(before))
	}
	if namesContain(definitionNames(before), "lsp_symbols") {
		t.Fatalf("optional tool advertised before reveal: %v", definitionNames(before))
	}

	eng.Guard.RevealTool("lsp_symbols")
	after := eng.currentToolDefinitions()
	if !namesContain(definitionNames(after), "lsp_symbols") {
		t.Fatalf("revealed tool missing from refreshed definitions: %v", definitionNames(after))
	}

	eng.advertisedMu.Lock()
	_, live := eng.advertised.Get("lsp_symbols")
	eng.advertisedMu.Unlock()
	if !live {
		t.Fatal("running agent toolkit did not receive the revealed tool")
	}
}

func TestCurrentToolDefinitionsUndeferredUsesFullRegistry(t *testing.T) {
	eng := newToolSearchEngine(t, false)
	defs := eng.currentToolDefinitions()
	if len(defs) != eng.Registry.Count() {
		t.Fatalf("undeferred advertisement has %d tools, full registry %d", len(defs), eng.Registry.Count())
	}
	if !namesContain(definitionNames(defs), "lsp_symbols") {
		t.Fatalf("undeferred mode should advertise every tool: %v", definitionNames(defs))
	}
}

// TestToolSearchSameTurnOverProviderStream exercises the real streaming
// provider wrapper: the reveal must reach the next HTTP request, and the
// follow-up CallTools must be served from the stream cache instead of a
// duplicate request with the stale tool set.
func TestToolSearchSameTurnOverProviderStream(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_AUTO_MEMORY", "0")

	var posts atomic.Int32
	var secondHasRevealed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o-mini","context_length":128000}]}`))
			return
		}
		n := posts.Add(1)
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		hasRevealed := strings.Contains(string(body), `"lsp_symbols"`)
		if n == 1 && hasRevealed {
			t.Errorf("first request already advertised lsp_symbols")
		}
		if n == 2 {
			secondHasRevealed.Store(hasRevealed)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"searching\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"tool_search\",\"arguments\":\"{\\\"query\\\":\\\"lsp\\\"}\"}}]}}]}\n\n")
		} else {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\n")
		}
		fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7,\"total_tokens\":18}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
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
	cfg := config.Load(config.Overrides{
		Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "sk-test",
		Model: "gpt-4o-mini", Cwd: cwd, DataDir: home, Mode: config.ModeBuild, Yes: true,
		DeferTools: true,
	})
	cfg.AutoMemory = false
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	if _, err := eng.RunTurn(context.Background(), "find a symbol helper", nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := posts.Load(); got != 2 {
		t.Fatalf("HTTP requests = %d, want 2 (one per model round; a third means the stream cache missed)", got)
	}
	if !secondHasRevealed.Load() {
		t.Fatal("second model request did not carry the revealed tool schema")
	}
}
