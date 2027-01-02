package config

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestVertexCachedContentPayload(t *testing.T) {
	t.Setenv("FORGE_VERTEX_CACHED_CONTENT", "cachedContents/abc123")
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`))
	}))
	defer srv.Close()
	p, err := newVertexProvider(synth.Config{APIKey: "gk", BaseURL: srv.URL + "/models/gemini-test", Model: "gemini-test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Complete(context.Background(), &synth.CompletionRequest{Messages: []synth.ChatMessage{{Role: "user", Content: "hi"}}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := body["cachedContent"].(string); got != "cachedContents/abc123" {
		t.Fatalf("cachedContent = %v, want cachedContents/abc123; body=%v", body["cachedContent"], body)
	}
}

func TestBedrockCachePointAndToolOrdering(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDEXAMPLE")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_REGION", "us-east-1")
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		_, _ = w.Write([]byte(`{"output":{"message":{"role":"assistant","content":[{"text":"done"}]}},"usage":{"inputTokens":1,"outputTokens":1,"totalTokens":2}}`))
	}))
	defer srv.Close()
	p, err := newBedrockProvider(synth.Config{
		BaseURL: srv.URL, Model: "anthropic.claude",
		Extra: map[string]any{"prompt_caching": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	msgs := []synth.ChatMessage{
		{Role: "system", Content: "system prompt"},
		{Role: "user", Content: "hello"},
	}
	tools := []synth.ToolDefinition{
		{Type: "function", Function: synth.FunctionDefinition{Name: "z_read", Parameters: map[string]any{"type": "object"}}},
		{Type: "function", Function: synth.FunctionDefinition{Name: "a_grep", Parameters: map[string]any{"type": "object"}}},
	}
	if _, err := p.CallTools(context.Background(), &synth.ToolCallRequest{Messages: msgs, Tools: tools}); err != nil {
		t.Fatal(err)
	}
	sys, _ := body["system"].([]any)
	if len(sys) < 2 {
		t.Fatalf("system blocks missing cachePoint: %+v", body["system"])
	}
	foundSysCache := false
	for _, b := range sys {
		bm, _ := b.(map[string]any)
		if cp, ok := bm["cachePoint"].(map[string]any); ok && cp["type"] == "default" {
			foundSysCache = true
		}
	}
	if !foundSysCache {
		t.Fatalf("system cachePoint missing: %+v", sys)
	}
	ms, _ := body["messages"].([]any)
	lastMsg, _ := ms[len(ms)-1].(map[string]any)
	content, _ := lastMsg["content"].([]any)
	foundMsgCache := false
	for _, c := range content {
		cm, _ := c.(map[string]any)
		if cp, ok := cm["cachePoint"].(map[string]any); ok && cp["type"] == "default" {
			foundMsgCache = true
		}
	}
	if !foundMsgCache {
		t.Fatalf("message cachePoint missing: %+v", lastMsg)
	}
	toolConfig, _ := body["toolConfig"].(map[string]any)
	toolList, _ := toolConfig["tools"].([]any)
	if len(toolList) != 2 {
		t.Fatalf("tools = %+v", toolList)
	}
	first := toolList[0].(map[string]any)["toolSpec"].(map[string]any)["name"]
	second := toolList[1].(map[string]any)["toolSpec"].(map[string]any)["name"]
	if first != "a_grep" || second != "z_read" {
		t.Fatalf("tools not sorted by name: %v, %v", first, second)
	}
}
