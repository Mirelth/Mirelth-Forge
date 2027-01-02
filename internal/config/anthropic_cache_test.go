package config

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestAnthropicNativePromptCachingAndStats(t *testing.T) {
	var captured map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &captured)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"msg_1",
			"model":"claude-sonnet-4-20250514",
			"role":"assistant",
			"content":[{"type":"text","text":"cached ok"}],
			"usage":{
				"input_tokens":100,
				"output_tokens":20,
				"cache_creation_input_tokens":500,
				"cache_read_input_tokens":1200
			}
		}`))
	}))
	defer srv.Close()

	p, err := BuildProvider(Config{
		Provider: "anthropic",
		Model:    "claude-sonnet-4-20250514",
		BaseURL:  srv.URL,
		APIKey:   "sk-ant-test-key",
	})
	if err != nil {
		t.Fatalf("BuildProvider: %v", err)
	}

	sysPrompt := "Static Base Prompt\n\n<persistent-memory>\n- mem1\n</persistent-memory>\n\n<environment>\nDate: 2026-12-08\n</environment>"
	resp, err := p.CallTools(context.Background(), &synth.ToolCallRequest{
		Model: "claude-sonnet-4-20250514",
		Messages: []synth.ChatMessage{
			{Role: "system", Content: sysPrompt},
			{Role: "user", Content: "first turn"},
			{Role: "assistant", Content: "first reply"},
			{Role: "user", Content: "second turn"},
		},
		Tools: []synth.ToolDefinition{
			{Type: "function", Function: synth.FunctionDefinition{Name: "read_file", Description: "read"}},
			{Type: "function", Function: synth.FunctionDefinition{Name: "edit_file", Description: "edit"}},
		},
	})
	if err != nil {
		t.Fatalf("CallTools: %v", err)
	}
	if resp.Usage.PromptTokens != 1800 {
		t.Fatalf("expected total PromptTokens=1800 (100+500+1200), got %d", resp.Usage.PromptTokens)
	}

	// Verify system blocks split static (cached) and dynamic (uncached)
	sysBlocks, ok := captured["system"].([]any)
	if !ok || len(sysBlocks) != 2 {
		t.Fatalf("expected 2 system content blocks, got %#v", captured["system"])
	}
	b0 := sysBlocks[0].(map[string]any)
	b1 := sysBlocks[1].(map[string]any)
	if b0["cache_control"] == nil || b1["cache_control"] != nil {
		t.Fatalf("expected static block cached and dynamic tail uncached: %#v", sysBlocks)
	}

	// Verify last tool has cache_control
	toolsArr := captured["tools"].([]any)
	lastTool := toolsArr[len(toolsArr)-1].(map[string]any)
	if lastTool["cache_control"] == nil {
		t.Fatalf("expected cache_control on last tool: %#v", lastTool)
	}

	// Verify CacheStatsProvider works even through ResilientProvider wrapper
	csp, ok := p.(CacheStatsProvider)
	if !ok {
		t.Fatal("expected BuildProvider(anthropic) to implement CacheStatsProvider")
	}
	cs := csp.CacheStats()
	if cs.CacheReadTokens != 1200 || cs.CacheCreationTokens != 500 {
		t.Fatalf("unexpected cache stats: %+v", cs)
	}

	// Verify streaming SSE also captures cache_read_input_tokens
	sseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(strings.Join([]string{
			`data: {"type":"message_start","message":{"usage":{"input_tokens":50,"cache_creation_input_tokens":10,"cache_read_input_tokens":400}}}`,
			`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}`,
			`data: {"type":"message_delta","usage":{"output_tokens":5}}`,
			`data: {"type":"message_stop"}`,
		}, "\n\n") + "\n\n"))
	}))
	defer sseSrv.Close()

	sp, err := newAnthropicProvider(synth.Config{APIKey: "sk-ant-test", BaseURL: sseSrv.URL, Model: "claude-sonnet-4-20250514"})
	if err != nil {
		t.Fatalf("newAnthropicProvider: %v", err)
	}
	ch, err := sp.Stream(context.Background(), &synth.CompletionRequest{
		Messages: []synth.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for range ch {
	}
	sc := sp.(CacheStatsProvider).CacheStats()
	if sc.CacheReadTokens != 400 || sc.CacheCreationTokens != 10 {
		t.Fatalf("unexpected stream cache stats: %+v", sc)
	}
}

func TestNativeAnthropicStreamCacheStatsBookedOnlyOnSuccess(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		switch n {
		case 1:
			_, _ = w.Write([]byte(strings.Join([]string{
				`data: {"type":"message_start","message":{"usage":{"input_tokens":50,"cache_creation_input_tokens":10,"cache_read_input_tokens":400}}}`,
				`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"partial"}}`,
				`data: {"type":"error","error":{"type":"overloaded_error","message":"overloaded"}}`,
			}, "\n\n") + "\n\n"))
		case 2:
			_, _ = w.Write([]byte(strings.Join([]string{
				`data: {"type":"message_start","message":{"usage":{"input_tokens":50,"cache_creation_input_tokens":15,"cache_read_input_tokens":450}}}`,
				`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"partial"}}`,
			}, "\n\n") + "\n\n"))
		default:
			_, _ = w.Write([]byte(strings.Join([]string{
				`data: {"type":"message_start","message":{"usage":{"input_tokens":20,"cache_creation_input_tokens":30,"cache_read_input_tokens":500}}}`,
				`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"ok"}}`,
				`data: {"type":"message_delta","usage":{"output_tokens":5},"delta":{"stop_reason":"end_turn"}}`,
				`data: {"type":"message_stop"}`,
			}, "\n\n") + "\n\n"))
		}
	}))
	defer srv.Close()

	sp, err := newAnthropicProvider(synth.Config{APIKey: "sk-ant-test", BaseURL: srv.URL, Model: "claude-sonnet-4-20250514"})
	if err != nil {
		t.Fatalf("newAnthropicProvider: %v", err)
	}
	csp := sp.(CacheStatsProvider)
	stream := func() []synth.Chunk {
		ch, err := sp.Stream(context.Background(), &synth.CompletionRequest{
			Messages: []synth.ChatMessage{{Role: "user", Content: "hi"}},
		})
		if err != nil {
			t.Fatalf("Stream: %v", err)
		}
		var chunks []synth.Chunk
		for c := range ch {
			chunks = append(chunks, c)
		}
		return chunks
	}
	hasError := func(chunks []synth.Chunk) bool {
		for _, c := range chunks {
			if c.Error != "" {
				return true
			}
		}
		return false
	}

	// Attempt 1: in-stream error after message_start must not book cache stats.
	if chunks := stream(); !hasError(chunks) {
		t.Fatalf("attempt 1 chunks = %+v, want error chunk", chunks)
	}
	if cs := csp.CacheStats(); cs != (CacheStats{}) {
		t.Fatalf("failed error attempt booked cache stats: %+v", cs)
	}
	// Attempt 2: truncated stream (no message_stop) must not book cache stats.
	if chunks := stream(); !hasError(chunks) {
		t.Fatalf("attempt 2 chunks = %+v, want error chunk", chunks)
	}
	if cs := csp.CacheStats(); cs != (CacheStats{}) {
		t.Fatalf("truncated attempt booked cache stats: %+v", cs)
	}
	// Attempt 3: completed stream books its cache stats exactly once.
	chunks := stream()
	if hasError(chunks) {
		t.Fatalf("success attempt returned error: %+v", chunks)
	}
	if !chunks[len(chunks)-1].Done {
		t.Fatalf("success attempt did not end with Done: %+v", chunks)
	}
	cs := csp.CacheStats()
	if cs.CacheCreationTokens != 30 || cs.CacheReadTokens != 500 {
		t.Fatalf("cache stats = %+v, want creation=30 read=500", cs)
	}
}

func TestAnthropicStreamCapturesMessageDeltaCacheStatsAndMaxTokens(t *testing.T) {
	if defaultAnthropicMaxTokens < 32768 {
		t.Fatalf("defaultAnthropicMaxTokens = %d, want >= 32768 for reasoning models", defaultAnthropicMaxTokens)
	}
	var gotMaxTokens float64
	sseSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if v, ok := body["max_tokens"].(float64); ok {
			gotMaxTokens = v
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(strings.Join([]string{
			`data: {"type":"message_start","message":{"usage":{"input_tokens":1022,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}}`,
			`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"ok"}}`,
			`data: {"type":"message_delta","usage":{"output_tokens":19,"cache_creation_input_tokens":12,"cache_read_input_tokens":512},"delta":{"stop_reason":"end_turn"}}`,
			`data: {"type":"message_stop"}`,
		}, "\n\n") + "\n\n"))
	}))
	defer sseSrv.Close()

	sp, err := newAnthropicProvider(synth.Config{APIKey: "sk-ant-test", BaseURL: sseSrv.URL, Model: "openkodo/deepseek-v4.1-flash-1214"})
	if err != nil {
		t.Fatalf("newAnthropicProvider: %v", err)
	}
	ch, err := sp.Stream(context.Background(), &synth.CompletionRequest{
		Messages: []synth.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for range ch {
	}
	if int(gotMaxTokens) != defaultAnthropicMaxTokens {
		t.Fatalf("Stream max_tokens = %v, want %d", gotMaxTokens, defaultAnthropicMaxTokens)
	}
	if cs := sp.(CacheStatsProvider).CacheStats(); cs.CacheCreationTokens != 12 || cs.CacheReadTokens != 512 {
		t.Fatalf("native Stream delta cache stats = %+v, want creation=12 read=512", cs)
	}

	gotMaxTokens = 0
	tsp := &toolStreamProvider{
		Provider: sp,
		cfg:      Config{Provider: "anthropic", APIKey: "sk-ant-test", BaseURL: sseSrv.URL, Model: "openkodo/deepseek-v4.1-flash-1214"},
	}
	tch, err := tsp.openAnthropicTools(context.Background(), &synth.CompletionRequest{
		Messages: []synth.ChatMessage{{Role: "user", Content: "hi"}},
	}, nil, newStreamBudget(1))
	if err != nil {
		t.Fatalf("openAnthropicTools: %v", err)
	}
	for range tch {
	}
	if int(gotMaxTokens) != defaultAnthropicMaxTokens {
		t.Fatalf("tool stream max_tokens = %v, want %d", gotMaxTokens, defaultAnthropicMaxTokens)
	}
	if cs := tsp.CacheStats(); cs.CacheCreationTokens != 24 || cs.CacheReadTokens != 1024 {
		t.Fatalf("tool stream delta cache stats = %+v, want creation=24 read=1024", cs)
	}
}
