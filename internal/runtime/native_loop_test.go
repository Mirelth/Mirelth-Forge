package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

type nativeScriptProvider struct {
	mu     sync.Mutex
	step   int
	rounds []struct {
		content string
		calls   []synth.FunctionCall
	}
	toolMessages [][]synth.ChatMessage
}

func (p *nativeScriptProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "done"}, nil
}

func (p *nativeScriptProvider) Stream(_ context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	p.mu.Lock()
	var content string
	var hasCalls bool
	if p.step < len(p.rounds) {
		content = p.rounds[p.step].content
		hasCalls = len(p.rounds[p.step].calls) > 0
	}
	var toolsOnly []synth.ChatMessage
	for _, m := range req.Messages {
		if m.Role == "tool" {
			toolsOnly = append(toolsOnly, m)
		}
	}
	if len(toolsOnly) > 0 {
		p.toolMessages = append(p.toolMessages, toolsOnly)
	}
	p.mu.Unlock()

	ch := make(chan synth.Chunk, 2)
	if !hasCalls && content != "" {
		ch <- synth.Chunk{Content: content}
	}
	u := synth.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}
	ch <- synth.Chunk{Done: true, Usage: &u}
	close(ch)
	return ch, nil
}

func (p *nativeScriptProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.step >= len(p.rounds) {
		return &synth.ToolCallResponse{Content: "done"}, nil
	}
	r := p.rounds[p.step]
	p.step++
	return &synth.ToolCallResponse{Content: r.content, ToolCalls: r.calls}, nil
}

func (p *nativeScriptProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "native-script", Provider: "openai"}
}

type barrierReadTool struct {
	name      string
	inFlight  *atomic.Int32
	maxFlight *atomic.Int32
	reached   chan struct{}
	release   chan struct{}
	once      sync.Once
	target    int32
}

func (b *barrierReadTool) Name() string        { return b.name }
func (b *barrierReadTool) Description() string { return "barrier read probe" }
func (b *barrierReadTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`)
}
func (b *barrierReadTool) Execute(_ context.Context, raw json.RawMessage) (*synth.ToolResult, error) {
	cur := b.inFlight.Add(1)
	defer b.inFlight.Add(-1)
	for {
		prev := b.maxFlight.Load()
		if cur <= prev || b.maxFlight.CompareAndSwap(prev, cur) {
			break
		}
	}
	if cur >= b.target {
		b.once.Do(func() { close(b.reached) })
	}
	select {
	case <-b.release:
	case <-time.After(2 * time.Second):
		return synth.NewToolErrorResult("timeout waiting for parallel peer"), nil
	}
	return synth.NewToolResult("ok:" + string(raw)), nil
}

func TestNativeLoopConcurrentReadOnlyTools(t *testing.T) {
	t.Setenv("FORGE_NATIVE_LOOP", "")
	root := t.TempDir()
	cfg := config.Load(config.Overrides{
		Provider: "openai", APIKey: "sk-test", Model: "gpt-4o", BaseURL: "http://127.0.0.1:1/v1",
		Cwd: root, DataDir: root, Yes: true,
	})
	for i := 1; i <= 3; i++ {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("f%d.txt", i)), []byte(fmt.Sprintf("content-%d", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	var inFlight, maxFlight atomic.Int32
	reached := make(chan struct{})
	release := make(chan struct{})
	probe := &barrierReadTool{
		name: "barrier_read", inFlight: &inFlight, maxFlight: &maxFlight,
		reached: reached, release: release, target: 3,
	}
	probeReg := synth.NewToolRegistry()
	if err := probeReg.Register(probe); err != nil {
		t.Fatal(err)
	}
	origAllowed := nativeParallelAllowed
	nativeParallelAllowed = func(tool synth.Tool, raw json.RawMessage) bool {
		if tool != nil && tool.Name() == "barrier_read" {
			return true
		}
		return origAllowed(tool, raw)
	}
	t.Cleanup(func() { nativeParallelAllowed = origAllowed })

	done := make(chan []*synth.ToolResult, 1)
	go func() {
		done <- eng.executeNativeToolRound(context.Background(), probeReg, []synth.FunctionCall{
			{ID: "b1", Name: "barrier_read", Arguments: `{"id":"1"}`},
			{ID: "b2", Name: "barrier_read", Arguments: `{"id":"2"}`},
			{ID: "b3", Name: "barrier_read", Arguments: `{"id":"3"}`},
		}, nil)
	}()
	select {
	case <-reached:
		close(release)
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("expected all 3 read-only calls to execute concurrently")
	}
	probeRes := <-done
	if maxFlight.Load() < 3 {
		t.Fatalf("maxFlight = %d, want >= 3", maxFlight.Load())
	}
	if len(probeRes) != 3 ||
		!strings.Contains(probeRes[0].Content, `"id":"1"`) ||
		!strings.Contains(probeRes[1].Content, `"id":"2"`) ||
		!strings.Contains(probeRes[2].Content, `"id":"3"`) {
		t.Fatalf("unexpected barrier probe results: %+v", probeRes)
	}

	provider := &nativeScriptProvider{
		rounds: []struct {
			content string
			calls   []synth.FunctionCall
		}{
			{calls: []synth.FunctionCall{
				{ID: "c1", Name: "read_file", Arguments: `{"path":"f1.txt"}`},
				{ID: "c2", Name: "read_file", Arguments: `{"path":"f2.txt"}`},
				{ID: "c3", Name: "read_file", Arguments: `{"path":"f3.txt"}`},
			}},
			{content: "all three read"},
		},
	}
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	var order []string
	var mu sync.Mutex
	out, err := eng.RunTurn(context.Background(), "read all three", nil, nil, nil, func(kind, detail string) {
		if kind == "result" {
			mu.Lock()
			order = append(order, detail)
			mu.Unlock()
		}
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if out.ToolCalls != 3 || out.Answer != "all three read" {
		t.Fatalf("unexpected out: %+v", out)
	}
	if len(order) != 3 ||
		!strings.Contains(order[0], "content-1") ||
		!strings.Contains(order[1], "content-2") ||
		!strings.Contains(order[2], "content-3") {
		t.Fatalf("deterministic result order violated: %+v", order)
	}
	if len(provider.toolMessages) != 1 || len(provider.toolMessages[0]) != 3 ||
		provider.toolMessages[0][0].ToolCallID != "c1" ||
		provider.toolMessages[0][1].ToolCallID != "c2" ||
		provider.toolMessages[0][2].ToolCallID != "c3" {
		t.Fatalf("unexpected tool messages ordering: %+v", provider.toolMessages)
	}
}

func TestNativeLoopSingleRequestOpenAIAndAnthropic(t *testing.T) {
	t.Setenv("FORGE_NATIVE_LOOP", "")
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_AUTO_MEMORY", "0")
	for _, proto := range []string{"openai", "anthropic"} {
		t.Run(proto, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hi from file"), 0o644); err != nil {
				t.Fatal(err)
			}
			var reqs atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"data":[]}`))
					return
				}
				n := reqs.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				if proto == "openai" {
					if n == 1 {
						fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc1\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"hello.txt\\\"}\"}}]}}]}\n\n")
						fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":4,\"total_tokens\":14}}\n\n")
						fmt.Fprint(w, "data: [DONE]\n\n")
						return
					}
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"saw hi from file\"}}]}\n\n")
					fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":3,\"total_tokens\":15}}\n\n")
					fmt.Fprint(w, "data: [DONE]\n\n")
					return
				}
				if n == 1 {
					fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10}}}\n\n")
					fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"read_file\"}}\n\n")
					fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"path\\\":\\\"hello.txt\\\"}\"}}\n\n")
					fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":4}}\n\n")
					fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
					return
				}
				fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":12}}}\n\n")
				fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"saw hi from file\"}}\n\n")
				fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\n")
				fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			}))
			defer srv.Close()

			baseURL := srv.URL
			model := "claude-sonnet-4-5"
			if proto == "openai" {
				baseURL = srv.URL + "/v1"
				model = "gpt-4o"
			}
			cfg := config.Load(config.Overrides{
				Provider: proto, BaseURL: baseURL, APIKey: "sk-test", Model: model,
				Cwd: root, DataDir: root, Yes: true,
			})
			eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer eng.Close()

			out, err := eng.RunTurn(context.Background(), "read hello.txt", nil, nil, nil, nil)
			if err != nil {
				t.Fatalf("RunTurn: %v", err)
			}
			if out.ToolCalls != 1 || out.Answer != "saw hi from file" {
				t.Fatalf("unexpected out: %+v", out)
			}
			if got := reqs.Load(); got != 2 {
				t.Fatalf("HTTP requests = %d, want 2 (1 per round)", got)
			}
			if len(eng.Cost.Records()) < 2 {
				t.Fatalf("expected >=2 cost records, got %d", len(eng.Cost.Records()))
			}
		})
	}
}

func TestNativeLoopFallbackEnvFlag(t *testing.T) {
	t.Setenv("FORGE_NATIVE_LOOP", "0")
	root := t.TempDir()
	cfg := config.Load(config.Overrides{
		Provider: "openai", APIKey: "sk-test", Model: "gpt-4o", BaseURL: "http://127.0.0.1:1/v1",
		Cwd: root, DataDir: root, Yes: true,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if eng.shouldUseNativeLoop() {
		t.Fatal("FORGE_NATIVE_LOOP=0 must disable native loop")
	}
}

func TestNativeLoopParallelReadOnlyAndSerialApprovalAll(t *testing.T) {
	t.Setenv("FORGE_NATIVE_LOOP", "")
	root := t.TempDir()
	cfg := config.Load(config.Overrides{
		Provider: "openai", APIKey: "sk-test", Model: "gpt-4o", BaseURL: "http://127.0.0.1:1/v1",
		Cwd: root, DataDir: root, Approval: config.ApprovalWrites, Yes: false,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	// Verify read_file is parallel-eligible under ApprovalWrites, write_file is NOT,
	// and ApprovalAll disables parallelism for read_file too.
	rf, _ := eng.Registry.Get("read_file")
	wf, _ := eng.Registry.Get("write_file")
	if rf == nil || wf == nil {
		t.Fatal("missing read_file/write_file")
	}
	if !tools.ToolParallelReadOnlyAllowed(rf, json.RawMessage(`{"path":"a.txt"}`)) {
		t.Fatal("expected read_file to be parallel-eligible under ApprovalWrites")
	}
	if tools.ToolParallelReadOnlyAllowed(wf, json.RawMessage(`{"path":"a.txt","content":"x"}`)) {
		t.Fatal("expected write_file to remain strictly serial")
	}
	eng.Policy.SetMode(config.ApprovalAll)
	if tools.ToolParallelReadOnlyAllowed(rf, json.RawMessage(`{"path":"a.txt"}`)) {
		t.Fatal("expected read_file to remain serial under ApprovalAll")
	}
}

func TestSetOnToolDetailPreservesACPToolName(t *testing.T) {
	root := t.TempDir()
	cfg := config.Load(config.Overrides{
		Provider: "openai", APIKey: "sk-test", Model: "gpt-4o", BaseURL: "http://127.0.0.1:1/v1",
		Cwd: root, DataDir: root, Approval: config.ApprovalWrites,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	var toolCalls []string
	var details []string
	eng.SetOnToolDetail(func(name, detail string) {
		details = append(details, name+":"+detail)
	})
	calls := []synth.FunctionCall{
		{ID: "c1", Name: "bash", Arguments: `{"command":"echo hi\necho bye"}`},
		{ID: "c2", Name: "read_file", Arguments: `{"path":"README.md"}`},
	}
	eng.executeNativeToolRound(context.Background(), eng.Registry, calls, func(kind, info string) {
		if kind == "call" {
			toolCalls = append(toolCalls, info)
		}
	})
	if len(toolCalls) != 2 || toolCalls[0] != "bash" || toolCalls[1] != "read_file" {
		t.Fatalf("onTool call titles must stay exact for ACP golden compatibility: %v", toolCalls)
	}
	if len(details) != 2 || details[0] != "bash:echo hi ; echo bye" || details[1] != "read_file:README.md" {
		t.Fatalf("unexpected tool details emitted: %v", details)
	}
}
