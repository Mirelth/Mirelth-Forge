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
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

type nativeScriptProvider struct {
	mu     sync.Mutex
	step   int
	rounds []struct {
		content string
		calls   []synth.FunctionCall
	}
	toolMessages        [][]synth.ChatMessage
	firstCallReturnedAt time.Time
}

func (p *nativeScriptProvider) firstCallReturn() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.firstCallReturnedAt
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
	if len(r.calls) > 0 && p.firstCallReturnedAt.IsZero() {
		p.firstCallReturnedAt = time.Now()
	}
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

type streamTurnRound struct {
	reasoning []string
	text      string
	calls     []synth.FunctionCall
	usage     *synth.Usage
}

// streamTurnProvider implements NativeToolStreamer directly. The legacy
// Stream/CallTools methods fail the test if the runtime falls back to the
// two-step provider contract.
type streamTurnProvider struct {
	mu              sync.Mutex
	rounds          []streamTurnRound
	streamTurns     int
	legacyStreams   int
	legacyCallTools int
	requests        []config.TurnStreamRequest
}

func (p *streamTurnProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return nil, fmt.Errorf("legacy Complete must not be called on a NativeToolStreamer")
}

func (p *streamTurnProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	p.mu.Lock()
	p.legacyStreams++
	p.mu.Unlock()
	return nil, fmt.Errorf("legacy Stream must not be called on a NativeToolStreamer")
}

func (p *streamTurnProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.mu.Lock()
	p.legacyCallTools++
	p.mu.Unlock()
	return nil, fmt.Errorf("legacy CallTools must not be called on a NativeToolStreamer")
}

func (p *streamTurnProvider) StreamTurn(_ context.Context, req *config.TurnStreamRequest) (<-chan config.TurnStreamEvent, error) {
	p.mu.Lock()
	idx := p.streamTurns
	p.streamTurns++
	if req != nil {
		p.requests = append(p.requests, *req)
	} else {
		p.requests = append(p.requests, config.TurnStreamRequest{})
	}
	var r streamTurnRound
	if idx < len(p.rounds) {
		r = p.rounds[idx]
	}
	p.mu.Unlock()

	ch := make(chan config.TurnStreamEvent, 16)
	for _, delta := range r.reasoning {
		ch <- config.TurnStreamEvent{ReasoningDelta: delta}
	}
	if r.text != "" {
		ch <- config.TurnStreamEvent{TextDelta: r.text}
	}
	ch <- config.TurnStreamEvent{ToolCalls: r.calls, Usage: r.usage, Done: true}
	close(ch)
	return ch, nil
}

func (p *streamTurnProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "stream-turn-script", Provider: "openai"}
}

func TestNativeLoopSingleStreamTakeoverAndReasoning(t *testing.T) {
	t.Setenv("FORGE_NATIVE_LOOP", "")
	t.Setenv("FORGE_AUTO_MEMORY", "0")
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("note-body"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{
		Provider: "openai", APIKey: "sk-test", Model: "gpt-4o", BaseURL: "http://127.0.0.1:1/v1",
		Cwd: root, DataDir: root, MaxTurns: 4, Yes: true,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	provider := &streamTurnProvider{
		rounds: []streamTurnRound{
			{
				reasoning: []string{"plan ", "detail"},
				calls: []synth.FunctionCall{
					{ID: "s1", Name: "read_file", Arguments: `{"path":"notes.txt"}`},
				},
				usage: &synth.Usage{PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12},
			},
			{
				reasoning: []string{"final reason"},
				text:      "single-stream answer",
				usage:     &synth.Usage{PromptTokens: 14, CompletionTokens: 3, TotalTokens: 17},
			},
		},
	}
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	if !eng.shouldUseNativeLoop() {
		t.Fatal("expected native loop for a NativeToolStreamer provider")
	}

	var thoughts strings.Builder
	var tokens strings.Builder
	out, err := eng.RunTurn(context.Background(), "read notes", nil,
		func(s string) { tokens.WriteString(s) },
		func(s string) { thoughts.WriteString(s) },
		nil,
	)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if out.Answer != "single-stream answer" || out.ToolCalls != 1 {
		t.Fatalf("unexpected output: %+v", out)
	}
	if provider.streamTurns != 2 || provider.legacyStreams != 0 || provider.legacyCallTools != 0 {
		t.Fatalf("turn calls=%d legacyStream=%d legacyCallTools=%d, want 2/0/0",
			provider.streamTurns, provider.legacyStreams, provider.legacyCallTools)
	}
	if got := thoughts.String(); got != "plan detailfinal reason" {
		t.Fatalf("onThought = %q", got)
	}
	if out.Reasoning != "plan detailfinal reason" {
		t.Fatalf("TurnOutput.Reasoning = %q", out.Reasoning)
	}
	if got := eng.ProviderReasoning(); got != "plan detailfinal reason" {
		t.Fatalf("ProviderReasoning = %q", got)
	}
	recs := eng.Cost.Records()
	if len(recs) != 2 {
		t.Fatalf("cost records = %d, want 2 (one per round, no usage double count)", len(recs))
	}
	var totalTokens int
	for _, rec := range recs {
		totalTokens += rec.TotalTokens
	}
	if totalTokens != 29 {
		t.Fatalf("recorded total tokens = %d, want 29", totalTokens)
	}
	if len(provider.requests) != 2 {
		t.Fatalf("requests = %d", len(provider.requests))
	}
	if len(provider.requests[0].Tools) == 0 {
		t.Fatal("first StreamTurn request must carry advertised tools")
	}
	sawToolResult := false
	for _, m := range provider.requests[1].Messages {
		if m.Role == "tool" && m.ToolCallID == "s1" && strings.Contains(m.Content, "note-body") {
			sawToolResult = true
		}
	}
	if !sawToolResult {
		t.Fatalf("second StreamTurn request missing tool result: %+v", provider.requests[1].Messages)
	}
}

type slowReadTool struct {
	name string
}

func (s slowReadTool) Name() string        { return s.name }
func (s slowReadTool) Description() string { return "deterministic slow read probe" }
func (s slowReadTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"delay_ms":{"type":"integer"}}}`)
}
func (s slowReadTool) Execute(ctx context.Context, raw json.RawMessage) (*synth.ToolResult, error) {
	var args struct {
		ID      string `json:"id"`
		DelayMS int    `json:"delay_ms"`
	}
	_ = json.Unmarshal(raw, &args)
	if args.DelayMS > 0 {
		select {
		case <-time.After(time.Duration(args.DelayMS) * time.Millisecond):
		case <-ctx.Done():
			return synth.NewToolErrorResult(ctx.Err().Error()), nil
		}
	}
	return synth.NewToolResult("slow-ok:" + args.ID), nil
}

func TestNativeLoopConcurrentReadOnlyLiveCallEvents(t *testing.T) {
	t.Setenv("FORGE_NATIVE_LOOP", "")
	root := t.TempDir()
	cfg := config.Load(config.Overrides{
		Provider: "openai", APIKey: "sk-test", Model: "gpt-4o", BaseURL: "http://127.0.0.1:1/v1",
		Cwd: root, DataDir: root, MaxTurns: 4, Yes: true,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	origAllowed := nativeParallelAllowed
	nativeParallelAllowed = func(tool synth.Tool, raw json.RawMessage) bool {
		if tool != nil && tool.Name() == "slow_read" {
			return true
		}
		return origAllowed(tool, raw)
	}
	t.Cleanup(func() { nativeParallelAllowed = origAllowed })

	provider := &nativeScriptProvider{
		rounds: []struct {
			content string
			calls   []synth.FunctionCall
		}{
			{calls: []synth.FunctionCall{
				{ID: "s1", Name: "slow_read", Arguments: `{"id":"1","delay_ms":200}`},
				{ID: "s2", Name: "slow_read", Arguments: `{"id":"2","delay_ms":100}`},
				{ID: "s3", Name: "slow_read", Arguments: `{"id":"3","delay_ms":50}`},
			}},
			{content: "all slow reads done"},
		},
	}
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	if err := eng.Registry.Register(slowReadTool{name: "slow_read"}); err != nil {
		t.Fatal(err)
	}

	type toolEventRecord struct {
		kind   string
		detail string
		at     time.Time
	}
	var mu sync.Mutex
	var events []toolEventRecord
	_, err = eng.RunTurn(context.Background(), "read three slowly", nil, nil, nil,
		func(kind, detail string) {
			mu.Lock()
			events = append(events, toolEventRecord{kind: kind, detail: detail, at: time.Now()})
			mu.Unlock()
		},
	)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}

	var callEvents, resultEvents, progressEvents []toolEventRecord
	for _, ev := range events {
		switch ev.kind {
		case "call":
			callEvents = append(callEvents, ev)
		case "result":
			resultEvents = append(resultEvents, ev)
		case "progress":
			progressEvents = append(progressEvents, ev)
		}
	}
	readyAt := provider.firstCallReturn()
	if len(callEvents) != 3 {
		t.Fatalf("call events = %d, want 3: %+v", len(callEvents), events)
	}
	if readyAt.IsZero() {
		t.Fatal("provider never reported the tool-call round timestamp")
	}
	if elapsed := callEvents[0].at.Sub(readyAt); elapsed >= 20*time.Millisecond {
		t.Fatalf("first call event latency = %v, want <20ms (call events must fire before the concurrent batch starts)", elapsed)
	}
	for i := 1; i < len(callEvents); i++ {
		if callEvents[i].at.Before(callEvents[0].at) {
			t.Fatalf("call events out of order: %+v", callEvents)
		}
	}
	if len(progressEvents) != 3 {
		t.Fatalf("progress events = %d, want 3: %+v", len(progressEvents), events)
	}
	if firstResult := resultEvents[0].at; progressEvents[len(progressEvents)-1].at.After(firstResult) {
		t.Fatalf("progress events were not emitted before results: progress=%+v results=%+v", progressEvents, resultEvents)
	}
	if len(resultEvents) != 3 ||
		resultEvents[0].detail != "slow-ok:1" ||
		resultEvents[1].detail != "slow-ok:2" ||
		resultEvents[2].detail != "slow-ok:3" {
		t.Fatalf("results not in deterministic call order: %+v", resultEvents)
	}
	if len(provider.toolMessages) != 1 || len(provider.toolMessages[0]) != 3 {
		t.Fatalf("tool messages = %+v", provider.toolMessages)
	}
	for i, wantID := range []string{"s1", "s2", "s3"} {
		msg := provider.toolMessages[0][i]
		if msg.ToolCallID != wantID || !strings.Contains(msg.Content, fmt.Sprintf("slow-ok:%d", i+1)) {
			t.Fatalf("tool message %d = %+v, want id=%s in call order", i, msg, wantID)
		}
	}
}

func TestNativeLoopSingleRoundSingleHTTPPost(t *testing.T) {
	t.Setenv("FORGE_NATIVE_LOOP", "")
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_AUTO_MEMORY", "0")
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		posts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"check \"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc1\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"hello.txt\\\"}\"}}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":4,\"total_tokens\":14}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	cfg := config.Load(config.Overrides{
		Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "gpt-4o",
		Cwd: root, DataDir: root, MaxTurns: 1, Yes: true,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	out, err := eng.RunTurn(context.Background(), "read hello", nil, nil, nil, nil)
	if err == nil {
		t.Fatal("expected max-turns error after the single consumed round")
	}
	if out == nil || out.ToolCalls != 1 {
		t.Fatalf("unexpected output: %+v", out)
	}
	if got := posts.Load(); got != 1 {
		t.Fatalf("HTTP POSTs = %d, want 1 for one tool-calling round", got)
	}
	if got := eng.ProviderReasoning(); got != "check " {
		t.Fatalf("ReasoningDelta not forwarded/buffered: %q", got)
	}
}

func TestNativeLoopDemoAndMockProvidersUseAdapter(t *testing.T) {
	t.Setenv("FORGE_NATIVE_LOOP", "")
	for _, providerName := range []string{"demo", "mock"} {
		t.Run(providerName, func(t *testing.T) {
			root := t.TempDir()
			cfg := config.Load(config.Overrides{
				Provider: providerName, Model: "synth-demo", Cwd: root, DataDir: root, Yes: true,
			})
			eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer eng.Close()
			if !eng.shouldUseNativeLoop() {
				t.Fatalf("%s provider must run through the native loop adapter", providerName)
			}
			out, err := eng.RunTurn(context.Background(), "hello", nil, nil, nil, nil)
			if err != nil {
				t.Fatalf("RunTurn: %v", err)
			}
			if out == nil || strings.TrimSpace(out.Answer) == "" {
				t.Fatalf("empty answer from %s adapter: %+v", providerName, out)
			}
		})
	}
}

func TestNativeLoopTurnStreamThinkingEnabledMatchesConfig(t *testing.T) {
	t.Setenv("FORGE_NATIVE_LOOP", "")
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_AUTO_MEMORY", "0")
	for _, tc := range []struct {
		name       string
		effort     config.ThinkingEffort
		wantEffort string
	}{
		{name: "enabled", effort: config.ThinkingHigh, wantEffort: "high"},
		{name: "off", effort: config.ThinkingOff, wantEffort: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			var mu sync.Mutex
			var bodies []map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"data":[]}`))
					return
				}
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				bodies = append(bodies, body)
				mu.Unlock()
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"thinking ok\"}}]}\n\n")
				fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2,\"total_tokens\":7}}\n\n")
				fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer srv.Close()
			cfg := config.Load(config.Overrides{
				Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "gpt-4o",
				ThinkingEffort: tc.effort, Cwd: root, DataDir: root, MaxTurns: 2, Yes: true,
			})
			if cfg.ThinkingEffort != tc.effort {
				t.Fatalf("cfg ThinkingEffort = %q, want %q", cfg.ThinkingEffort, tc.effort)
			}
			eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer eng.Close()
			if !eng.shouldUseNativeLoop() {
				t.Fatal("expected native loop for the OpenAI provider")
			}
			out, err := eng.RunTurn(context.Background(), "hi", nil, nil, nil, nil)
			if err != nil {
				t.Fatalf("RunTurn: %v", err)
			}
			if out == nil || out.Answer != "thinking ok" {
				t.Fatalf("unexpected output: %+v", out)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(bodies) != 1 {
				t.Fatalf("HTTP POST bodies = %d, want 1", len(bodies))
			}
			got, has := bodies[0]["reasoning_effort"].(string)
			if tc.wantEffort == "" {
				if _, ok := bodies[0]["reasoning_effort"]; ok {
					t.Fatalf("reasoning_effort sent with ThinkingEffort=off: %+v", bodies[0])
				}
				return
			}
			if !has || got != tc.wantEffort {
				t.Fatalf("wire reasoning_effort = %q (present=%v), want %q", got, has, tc.wantEffort)
			}
		})
	}
}

type blockingBashTool struct {
	started chan struct{}
}

func (b *blockingBashTool) Name() string        { return "bash" }
func (b *blockingBashTool) Description() string { return "blocking bash test tool" }
func (b *blockingBashTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"}}}`)
}
func (b *blockingBashTool) Execute(ctx context.Context, _ json.RawMessage) (*synth.ToolResult, error) {
	select {
	case <-b.started:
	default:
		close(b.started)
	}
	<-ctx.Done()
	return synth.NewToolErrorResult("canceled"), nil
}

type steerBashTestStreamer struct {
	mu       sync.Mutex
	round    int
	messages [][]synth.ChatMessage
}

func (s *steerBashTestStreamer) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "steer-bash-fake", SupportsTools: true}
}
func (s *steerBashTestStreamer) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "done"}, nil
}
func (s *steerBashTestStreamer) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk)
	close(ch)
	return ch, nil
}
func (s *steerBashTestStreamer) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return &synth.ToolCallResponse{Content: "done"}, nil
}
func (s *steerBashTestStreamer) StreamTurn(_ context.Context, req *config.TurnStreamRequest) (<-chan config.TurnStreamEvent, error) {
	s.mu.Lock()
	s.round++
	r := s.round
	s.messages = append(s.messages, append([]synth.ChatMessage(nil), req.Messages...))
	s.mu.Unlock()
	ch := make(chan config.TurnStreamEvent, 2)
	if r == 1 {
		ch <- config.TurnStreamEvent{
			ToolCalls: []synth.FunctionCall{{ID: "b1", Name: "bash", Arguments: `{"command":"sleep 30"}`}},
			Done:      true,
		}
	} else {
		ch <- config.TurnStreamEvent{TextDelta: "steered after bash cancel"}
		ch <- config.TurnStreamEvent{Done: true}
	}
	close(ch)
	return ch, nil
}

func TestNativeLoopInterruptBashAndSteer(t *testing.T) {
	root := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: root, DataDir: root, MaxTurns: 4, Yes: true})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	started := make(chan struct{})
	reg := synth.NewToolRegistry()
	_ = reg.Register(&blockingBashTool{started: started})
	streamer := &steerBashTestStreamer{}
	eng.metaMu.Lock()
	eng.loopProvider = streamer
	eng.loopSysPrompt = "sys"
	eng.Registry = reg
	eng.metaMu.Unlock()

	go func() {
		<-started
		eng.InterruptToolAndSteer("改跑精简测试")
	}()

	var answerBuf, finalBuf strings.Builder
	var completeText string
	var toolCalls int
	err = eng.runNativeLoopAttempt(context.Background(), synth.Message{Content: "run"}, newTurnHandoffState(), &answerBuf, &finalBuf, &completeText, &toolCalls, nil, nil, nil)
	if err != nil {
		t.Fatalf("runNativeLoopAttempt: %v", err)
	}
	if completeText != "steered after bash cancel" {
		t.Fatalf("completeText = %q", completeText)
	}
	streamer.mu.Lock()
	defer streamer.mu.Unlock()
	if len(streamer.messages) < 2 {
		t.Fatalf("expected 2 rounds, got %d", len(streamer.messages))
	}
	round2 := streamer.messages[1]
	foundToolInterrupt, foundSteerUser := false, false
	for _, m := range round2 {
		if m.Role == "tool" && strings.Contains(m.Content, steeringInterruptedLabel) {
			foundToolInterrupt = true
		}
		if m.Role == "user" && strings.Contains(m.Content, "改跑精简测试") {
			foundSteerUser = true
		}
	}
	if !foundToolInterrupt || !foundSteerUser {
		t.Fatalf("round2 missing interrupt=%v or steer=%v: %+v", foundToolInterrupt, foundSteerUser, round2)
	}
}

func TestAnthropicDeferredToolsForRequest(t *testing.T) {
	root := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "anthropic", APIKey: "sk-ant", Cwd: root, DataDir: root, DeferTools: true, Yes: true})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	// Disabled unless FORGE_ANTHROPIC_DEFER_LOADING=1.
	t.Setenv("FORGE_ANTHROPIC_DEFER_LOADING", "")
	if got := eng.anthropicDeferredToolsForRequest(); got != nil {
		t.Fatalf("expected nil when env unset, got %+v", got)
	}

	t.Setenv("FORGE_ANTHROPIC_DEFER_LOADING", "1")
	got := eng.anthropicDeferredToolsForRequest()
	if len(got) == 0 {
		t.Fatal("expected deferred non-core tools when FORGE_ANTHROPIC_DEFER_LOADING=1")
	}
	if got["read_file"] || got["tool_search"] {
		t.Fatalf("core tools must not be deferred: %+v", got)
	}
	if !got["multi_edit"] {
		t.Fatalf("expected non-core tool multi_edit in DeferredTools: %+v", got)
	}
}
