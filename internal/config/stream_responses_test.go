package config

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestOpenAIResponsesStreamTurnParsingAndCache(t *testing.T) {
	t.Setenv("FORGE_OPENAI_WIRE_API", "responses")
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_PROMPT_CACHE_KEY", "")

	var mu sync.Mutex
	var gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		gotPath = r.URL.Path
		gotBody = body
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"think \"}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"checking\"}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"id\":\"fc_1\",\"call_id\":\"call_r1\",\"name\":\"read_file\",\"arguments\":\"\"}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"response.function_call_arguments.delta\",\"output_index\":0,\"item_id\":\"fc_1\",\"delta\":\"{\\\"path\\\":\\\"a.go\\\"}\"}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":100,\"output_tokens\":20,\"total_tokens\":120,\"input_tokens_details\":{\"cached_tokens\":80}}}}\n\n")
	}))
	defer srv.Close()

	cfg := Config{Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "gpt-5", Cwd: "/repo", ThinkingEffort: ThinkingMedium}
	p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)
	ch, err := p.StreamTurn(context.Background(), &TurnStreamRequest{
		Messages:        testMessages(),
		Tools:           testTools(),
		MaxTokens:       2048,
		ThinkingEnabled: true,
	})
	if err != nil {
		t.Fatalf("StreamTurn responses: %v", err)
	}
	events := collectTurnEvents(t, ch)
	if len(events) != 3 {
		t.Fatalf("events = %+v, want 3 (reasoning, text, done)", events)
	}
	if events[0].ReasoningDelta != "think " || events[1].TextDelta != "checking" {
		t.Fatalf("deltas = %+v", events[:2])
	}
	final := events[2]
	if !final.Done || len(final.ToolCalls) != 1 || final.ToolCalls[0].ID != "call_r1" || final.ToolCalls[0].Name != "read_file" || final.ToolCalls[0].Arguments != `{"path":"a.go"}` {
		t.Fatalf("final = %+v", final)
	}
	if final.Usage == nil || final.Usage.PromptTokens != 100 || final.Usage.CompletionTokens != 20 || final.Cache.CacheReadTokens != 80 {
		t.Fatalf("usage/cache = %+v / %+v", final.Usage, final.Cache)
	}

	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/v1/responses" {
		t.Fatalf("path = %q, want /v1/responses", gotPath)
	}
	if key, _ := gotBody["prompt_cache_key"].(string); !strings.HasPrefix(key, "forge-") {
		t.Fatalf("missing prompt_cache_key: %+v", gotBody)
	}
	if _, ok := gotBody["instructions"].(string); !ok {
		t.Fatalf("missing instructions: %+v", gotBody)
	}
	if maxOut, _ := gotBody["max_output_tokens"].(float64); maxOut != 2048 {
		t.Fatalf("max_output_tokens = %v, want 2048", maxOut)
	}
}

func TestOpenAIResponsesInputConvertsToolMessages(t *testing.T) {
	instructions, input := openAIResponsesInput([]synth.ChatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "calling", ToolCalls: []synth.FunctionCall{{ID: "c1", Name: "grep", Arguments: `{"pattern":"x"}`}}},
		{Role: "tool", ToolCallID: "c1", Content: "hit"},
	})
	if instructions != "sys" || len(input) != 4 {
		t.Fatalf("instructions=%q input=%+v", instructions, input)
	}
	if input[2]["type"] != "function_call" || input[3]["type"] != "function_call_output" {
		t.Fatalf("unexpected tool wire items: %+v", input[2:])
	}
}
