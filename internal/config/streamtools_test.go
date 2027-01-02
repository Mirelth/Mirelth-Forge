package config

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// stubProvider implements synth.Provider and counts delegated calls.
type stubProvider struct {
	streamCalls     atomic.Int32
	callToolsHits   atomic.Int32
	completeHits    atomic.Int32
	streamErr       error
	streamResults   [][]synth.Chunk
	tools           *synth.ToolCallResponse
	toolsErr        error
	completeResp    *synth.CompletionResponse
	completeResults []*synth.CompletionResponse
	completeErr     error
}

func (s *stubProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	n := int(s.completeHits.Add(1))
	if s.completeErr != nil {
		return nil, s.completeErr
	}
	if n <= len(s.completeResults) && s.completeResults[n-1] != nil {
		return s.completeResults[n-1], nil
	}
	if s.completeResp != nil {
		return s.completeResp, nil
	}
	return &synth.CompletionResponse{}, nil
}

func (s *stubProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	n := int(s.streamCalls.Add(1))
	if s.streamErr != nil {
		return nil, s.streamErr
	}
	ch := make(chan synth.Chunk, 4)
	if n <= len(s.streamResults) {
		for _, c := range s.streamResults[n-1] {
			ch <- c
		}
		close(ch)
		return ch, nil
	}
	ch <- synth.Chunk{Content: "fallback", Done: true}
	close(ch)
	return ch, nil
}

func (s *stubProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	s.callToolsHits.Add(1)
	if s.toolsErr != nil {
		return nil, s.toolsErr
	}
	if s.tools != nil {
		return s.tools, nil
	}
	return &synth.ToolCallResponse{}, nil
}

func (s *stubProvider) Info() synth.ModelInfo { return synth.ModelInfo{Name: "stub"} }

func sseServer(t *testing.T, count *atomic.Int32, body func(http.ResponseWriter)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if ct := r.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
			t.Errorf("unexpected content type %q", ct)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		body(w)
	}))
}

func drainChunks(t *testing.T, ch <-chan synth.Chunk) (string, *synth.Usage) {
	t.Helper()
	var b strings.Builder
	var usage *synth.Usage
	for c := range ch {
		if c.Error != "" {
			t.Fatalf("stream error: %s", c.Error)
		}
		b.WriteString(c.Content)
		if c.Usage != nil {
			u := *c.Usage
			usage = &u
		}
	}
	return b.String(), usage
}

func testTools() []synth.ToolDefinition {
	return []synth.ToolDefinition{{
		Type: "function",
		Function: synth.FunctionDefinition{
			Name:        "read_file",
			Description: "read a file",
			Parameters:  map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}},
		},
	}}
}

func testMessages() []synth.ChatMessage {
	return []synth.ChatMessage{
		{Role: "system", Content: "you are forge"},
		{Role: "user", Content: "read main.go"},
	}
}

func TestOpenAIStreamUsesOneRequestAndServesCallToolsFromCache(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	var requests atomic.Int32
	srv := sseServer(t, &requests, func(w http.ResponseWriter) {
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Let me \"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"look.\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\"}}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"\\\"main.go\\\"}\"}}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7,\"total_tokens\":18}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	defer srv.Close()

	base := &stubProvider{}
	cfg := Config{Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "gpt-test"}
	p := newToolStreamProvider(base, cfg).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, usage := drainChunks(t, ch)
	if content != "Let me look." {
		t.Fatalf("content = %q", content)
	}
	if usage == nil || usage.TotalTokens != 18 {
		t.Fatalf("usage = %+v", usage)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}

	resp, err := p.CallTools(context.Background(), &synth.ToolCallRequest{Messages: testMessages(), Tools: testTools()})
	if err != nil {
		t.Fatalf("CallTools: %v", err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "read_file" ||
		resp.ToolCalls[0].Arguments != `{"path":"main.go"}` || resp.ToolCalls[0].ID != "call_1" {
		t.Fatalf("tool calls = %+v", resp.ToolCalls)
	}
	if resp.Content != "Let me look." {
		t.Fatalf("cached content = %q", resp.Content)
	}
	if resp.Usage.TotalTokens != 0 {
		t.Fatalf("cached usage must be zero to avoid double counting, got %+v", resp.Usage)
	}
	if base.callToolsHits.Load() != 0 {
		t.Fatalf("delegated CallTools %d times, want 0", base.callToolsHits.Load())
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("requests after CallTools = %d, want 1", got)
	}
}

func TestAnthropicStreamUsesOneRequest(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	var requests atomic.Int32
	srv := sseServer(t, &requests, func(w http.ResponseWriter) {
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":9}}}\n\n")
		fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"read_file\"}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"path\\\":\"}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"\\\"main.go\\\"}\"}}\n\n")
		fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":5}}\n\n")
		fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	})
	defer srv.Close()

	base := &stubProvider{}
	cfg := Config{Provider: "anthropic", BaseURL: srv.URL, APIKey: "sk-ant", Model: "claude-test"}
	p := newToolStreamProvider(base, cfg).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	_, usage := drainChunks(t, ch)
	if usage == nil || usage.PromptTokens != 9 || usage.CompletionTokens != 5 {
		t.Fatalf("usage = %+v", usage)
	}

	resp, err := p.CallTools(context.Background(), &synth.ToolCallRequest{Messages: testMessages(), Tools: testTools()})
	if err != nil {
		t.Fatalf("CallTools: %v", err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Arguments != `{"path":"main.go"}` {
		t.Fatalf("tool calls = %+v", resp.ToolCalls)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
}

func TestSyntheticProtocolUsesSingleCallTools(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	base := &stubProvider{tools: &synth.ToolCallResponse{
		Content:   "done thinking",
		ToolCalls: []synth.FunctionCall{{ID: "g1", Name: "read_file", Arguments: `{"path":"a.go"}`}},
		Usage:     synth.Usage{PromptTokens: 4, CompletionTokens: 2, TotalTokens: 6},
	}}
	cfg := Config{Provider: "gemini", BaseURL: "https://example.invalid", Model: "gemini-test"}
	p := newToolStreamProvider(base, cfg).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, usage := drainChunks(t, ch)
	if content != "done thinking" || usage == nil || usage.TotalTokens != 6 {
		t.Fatalf("content=%q usage=%+v", content, usage)
	}
	if base.callToolsHits.Load() != 1 {
		t.Fatalf("CallTools hits = %d, want 1", base.callToolsHits.Load())
	}

	resp, err := p.CallTools(context.Background(), &synth.ToolCallRequest{Messages: testMessages(), Tools: testTools()})
	if err != nil {
		t.Fatalf("CallTools: %v", err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "g1" {
		t.Fatalf("cached tool calls = %+v", resp.ToolCalls)
	}
	if base.callToolsHits.Load() != 1 {
		t.Fatalf("cached CallTools delegated again: %d", base.callToolsHits.Load())
	}
}

func TestMismatchedConversationDelegatesToProvider(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	base := &stubProvider{tools: &synth.ToolCallResponse{Content: "second"}}
	cfg := Config{Provider: "gemini", Model: "m"}
	p := newToolStreamProvider(base, cfg).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())

	ch, _ := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	drainChunks(t, ch)

	other := []synth.ChatMessage{{Role: "user", Content: "different conversation"}}
	if _, err := p.CallTools(context.Background(), &synth.ToolCallRequest{Messages: other, Tools: testTools()}); err != nil {
		t.Fatalf("CallTools: %v", err)
	}
	if base.callToolsHits.Load() != 2 {
		t.Fatalf("delegated calls = %d, want 2", base.callToolsHits.Load())
	}
}

func TestStreamToolsDisabledFallsBackToProviderStream(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "0")
	base := &stubProvider{}
	p := newToolStreamProvider(base, Config{Provider: "mock"}).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, _ := drainChunks(t, ch)
	if content != "fallback" || base.streamCalls.Load() != 1 {
		t.Fatalf("expected provider fallback, content=%q calls=%d", content, base.streamCalls.Load())
	}
}

func TestToolDefinitionsFromRegistry(t *testing.T) {
	defs := []map[string]any{{
		"type": "function",
		"function": map[string]any{
			"name":        "grep",
			"description": "search",
			"parameters":  map[string]any{"type": "object"},
		},
	}}
	out := ToolDefinitionsFromRegistry(defs)
	if len(out) != 1 || out[0].Function.Name != "grep" || out[0].Function.Parameters == nil {
		t.Fatalf("converted = %+v", out)
	}
	raw, _ := json.Marshal(out[0].Function.Parameters)
	if string(raw) != `{"type":"object"}` {
		t.Fatalf("parameters = %s", raw)
	}
}

func TestToolCallAccumulatorIndexReusePreservesBothCalls(t *testing.T) {
	acc := newToolCallAccumulator()
	acc.add(toolCallDelta{Index: 0, ID: "call_a", Name: "read_file", Arguments: `{"path":"a.go"`})
	acc.add(toolCallDelta{Index: 0, Arguments: `}`})
	acc.add(toolCallDelta{Index: 0, ID: "call_b", Name: "grep", Arguments: `{"pattern":"foo"}`})

	calls := acc.result()
	if len(calls) != 2 {
		t.Fatalf("expected 2 calls, got %d: %+v", len(calls), calls)
	}
	if calls[0].ID != "call_a" || calls[0].Name != "read_file" || calls[0].Arguments != `{"path":"a.go"}` {
		t.Fatalf("call[0] = %+v", calls[0])
	}
	if calls[1].ID != "call_b" || calls[1].Name != "grep" || calls[1].Arguments != `{"pattern":"foo"}` {
		t.Fatalf("call[1] = %+v", calls[1])
	}
}

func TestToolStreamProviderConcurrentCacheAndScopedTools(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var body struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
			return
		}
		if len(body.Tools) != 1 {
			t.Errorf("expected exactly 1 scoped tool on wire, got %d (%+v)", len(body.Tools), body.Tools)
			return
		}
		toolName := body.Tools[0].Function.Name
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"id_%s\",\"function\":{\"name\":\"%s\",\"arguments\":\"{}\"}}]}}]}\n\n", toolName, toolName)
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	base := &stubProvider{}
	shared := newToolStreamProvider(base, Config{
		Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "gpt-test",
	}).(*toolStreamProvider)
	// Shared default tools must NOT leak into ScopedToolProvider callers.
	shared.SetToolDefinitions([]synth.ToolDefinition{
		{Type: "function", Function: synth.FunctionDefinition{Name: "main_only_a"}},
		{Type: "function", Function: synth.FunctionDefinition{Name: "main_only_b"}},
	})

	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		i := i
		toolName := fmt.Sprintf("worker_tool_%d", i)
		defs := []synth.ToolDefinition{{
			Type:     "function",
			Function: synth.FunctionDefinition{Name: toolName, Description: "scoped"},
		}}
		msgs := []synth.ChatMessage{{Role: "user", Content: fmt.Sprintf("task %d", i)}}
		scoped := ScopedToolProvider(shared, defs)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ch, err := scoped.Stream(context.Background(), &synth.CompletionRequest{Messages: msgs})
			if err != nil {
				errs <- fmt.Errorf("worker %d Stream: %w", i, err)
				return
			}
			for c := range ch {
				if c.Error != "" {
					errs <- fmt.Errorf("worker %d chunk err: %s", i, c.Error)
					return
				}
			}
			resp, err := scoped.CallTools(context.Background(), &synth.ToolCallRequest{Messages: msgs, Tools: defs})
			if err != nil {
				errs <- fmt.Errorf("worker %d CallTools: %w", i, err)
				return
			}
			if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != toolName {
				errs <- fmt.Errorf("worker %d got calls %+v, want %s", i, resp.ToolCalls, toolName)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := requests.Load(); got != 4 {
		t.Fatalf("HTTP requests = %d, want 4 (no cache clobbering or double requests)", got)
	}
	if got := base.callToolsHits.Load(); got != 0 {
		t.Fatalf("delegated CallTools = %d, want 0", got)
	}
}
