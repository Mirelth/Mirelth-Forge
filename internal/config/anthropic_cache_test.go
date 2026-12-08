package config

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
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
