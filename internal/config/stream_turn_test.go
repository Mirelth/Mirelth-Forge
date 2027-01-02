package config

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func collectTurnEvents(t *testing.T, ch <-chan TurnStreamEvent) []TurnStreamEvent {
	t.Helper()
	var events []TurnStreamEvent
	for ev := range ch {
		events = append(events, ev)
	}
	return events
}

func seedFingerprintCache(p *toolStreamProvider, msgs []synth.ChatMessage, tools []synth.ToolDefinition) (string, *cachedToolResult) {
	key := requestFingerprint(msgs, tools)
	entry := &cachedToolResult{key: key, resp: &synth.ToolCallResponse{Content: "sentinel"}}
	p.cached[key] = entry
	p.cacheOrder = []string{key}
	return key, entry
}

func assertFingerprintCacheUntouched(t *testing.T, p *toolStreamProvider, key string, sentinel *cachedToolResult) {
	t.Helper()
	if got := p.cached[key]; got != sentinel {
		t.Fatalf("fingerprint cache entry read/overwritten: got %+v, want sentinel %p", got, sentinel)
	}
	if len(p.cached) != 1 {
		t.Fatalf("fingerprint cache written: %d entries, want only sentinel", len(p.cached))
	}
	if len(p.cacheOrder) != 1 || p.cacheOrder[0] != key {
		t.Fatalf("fingerprint cache order mutated: %v", p.cacheOrder)
	}
}

func TestStreamTurnOpenAISinglePostOrderingAndAccounting(t *testing.T) {
	for _, live := range []bool{false, true} {
		live := live
		name := "buffered"
		if live {
			name = "live"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("FORGE_STREAM_TOOLS", "")
			t.Setenv("FORGE_REASONING_STRATEGY", "")
			t.Setenv("FORGE_REASONING_REPLAY", "")
			t.Setenv("FORGE_STREAM_RETRIES", "")
			t.Setenv("FORGE_STREAM_LIVE", "")

			var requests atomic.Int32
			var mu sync.Mutex
			var bodies []map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					t.Errorf("method = %s, want POST", r.Method)
				}
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode body: %v", err)
				}
				mu.Lock()
				bodies = append(bodies, body)
				mu.Unlock()
				requests.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"Think \"}}]}\n\n")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning\":\"hard\"}}]}\n\n")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Let me \"}}]}\n\n")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"look.\"}}]}\n\n")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\"}}]}}]}\n\n")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"\\\"main.go\\\"}\"}}]}}]}\n\n")
				fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":20,\"total_tokens\":120,\"prompt_tokens_details\":{\"cached_tokens\":64}}}\n\n")
				fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer srv.Close()

			base := &stubProvider{}
			cfg := Config{
				Provider:       "openai",
				BaseURL:        srv.URL + "/v1",
				APIKey:         "sk-test",
				Model:          "gpt-config",
				ThinkingEffort: ThinkingHigh,
			}
			p := newToolStreamProvider(base, cfg).(*toolStreamProvider)
			p.SetToolDefinitions(testTools())
			sentinelKey, sentinel := seedFingerprintCache(p, testMessages(), testTools())

			temp := 0.3
			req := &TurnStreamRequest{
				Model:           "gpt-turn",
				Messages:        testMessages(),
				Tools:           testTools(),
				Temperature:     &temp,
				MaxTokens:       777,
				ThinkingEnabled: true,
			}
			streamer := AsNativeToolStreamer(p)
			if _, ok := streamer.(*toolStreamProvider); !ok {
				t.Fatalf("AsNativeToolStreamer returned %T, want *toolStreamProvider", streamer)
			}
			ctx := context.Background()
			if live {
				ctx = WithLiveStream(ctx, true)
			}
			ch, err := streamer.StreamTurn(ctx, req)
			if err != nil {
				t.Fatalf("StreamTurn: %v", err)
			}
			events := collectTurnEvents(t, ch)
			for _, ev := range events {
				if ev.Error != "" {
					t.Fatalf("turn stream error: %s", ev.Error)
				}
			}
			if got := requests.Load(); got != 1 {
				t.Fatalf("HTTP POSTs = %d, want 1", got)
			}
			if base.streamCalls.Load() != 0 || base.callToolsHits.Load() != 0 || base.completeHits.Load() != 0 {
				t.Fatalf("delegated provider calls: stream=%d callTools=%d complete=%d, want 0",
					base.streamCalls.Load(), base.callToolsHits.Load(), base.completeHits.Load())
			}
			assertFingerprintCacheUntouched(t, p, sentinelKey, sentinel)

			if len(events) != 5 {
				t.Fatalf("events = %+v, want 5 events", events)
			}
			if events[0].ReasoningDelta != "Think " || events[1].ReasoningDelta != "hard" {
				t.Fatalf("reasoning deltas = %q, %q", events[0].ReasoningDelta, events[1].ReasoningDelta)
			}
			if events[2].TextDelta != "Let me " || events[3].TextDelta != "look." {
				t.Fatalf("text deltas = %q, %q", events[2].TextDelta, events[3].TextDelta)
			}
			final := events[4]
			if !final.Done {
				t.Fatalf("final event not Done: %+v", final)
			}
			if len(final.ToolCalls) != 1 || final.ToolCalls[0].ID != "call_1" ||
				final.ToolCalls[0].Name != "read_file" || final.ToolCalls[0].Arguments != `{"path":"main.go"}` {
				t.Fatalf("tool calls = %+v", final.ToolCalls)
			}
			if final.Usage == nil || final.Usage.PromptTokens != 100 || final.Usage.CompletionTokens != 20 || final.Usage.TotalTokens != 120 {
				t.Fatalf("final usage = %+v", final.Usage)
			}
			if final.Cache != (CacheStats{CacheReadTokens: 64}) {
				t.Fatalf("final cache = %+v, want read=64", final.Cache)
			}
			usageEvents := 0
			cacheEvents := 0
			for i, ev := range events {
				if ev.Usage != nil {
					usageEvents++
				}
				if ev.Cache != (CacheStats{}) {
					cacheEvents++
				}
				if len(ev.ToolCalls) > 0 && !ev.Done {
					t.Fatalf("tool calls emitted before terminal event: %+v", ev)
				}
				if ev.Done && i != len(events)-1 {
					t.Fatalf("multiple Done events: %+v", events)
				}
			}
			if usageEvents != 1 || cacheEvents != 1 {
				t.Fatalf("usage events = %d, cache events = %d, want 1 each", usageEvents, cacheEvents)
			}
			if cs := p.CacheStats(); cs != (CacheStats{CacheReadTokens: 64}) {
				t.Fatalf("cumulative cache stats = %+v, want read=64 booked once", cs)
			}
			if miss := p.CacheMissTokens(); miss != 36 {
				t.Fatalf("cache miss = %d, want 36", miss)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(bodies) != 1 {
				t.Fatalf("captured bodies = %d, want 1", len(bodies))
			}
			body := bodies[0]
			if got, _ := body["model"].(string); got != "gpt-turn" {
				t.Fatalf("wire model = %q, want gpt-turn", got)
			}
			if got, _ := body["max_tokens"].(float64); got != 777 {
				t.Fatalf("wire max_tokens = %v, want 777", got)
			}
			if got, _ := body["temperature"].(float64); got != 0.3 {
				t.Fatalf("wire temperature = %v, want 0.3", got)
			}
			if got, _ := body["reasoning_effort"].(string); got != "high" {
				t.Fatalf("wire reasoning_effort = %q, want high", got)
			}
			wireTools, _ := body["tools"].([]any)
			if len(wireTools) != 1 {
				t.Fatalf("wire tools = %+v, want 1", wireTools)
			}
		})
	}
}

func TestStreamTurnAnthropicOrderingAndCacheOnce(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_REASONING_STRATEGY", "")
	t.Setenv("FORGE_REASONING_REPLAY", "")
	t.Setenv("FORGE_STREAM_RETRIES", "")

	var requests atomic.Int32
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		requests.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":9,\"cache_creation_input_tokens\":12,\"cache_read_input_tokens\":512}}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"plan \"}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"answer\"}}\n\n")
		fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"read_file\"}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"path\\\":\"}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"\\\"main.go\\\"}\"}}\n\n")
		fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":5,\"cache_creation_input_tokens\":12,\"cache_read_input_tokens\":512},\"delta\":{\"stop_reason\":\"tool_use\"}}\n\n")
		fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srv.Close()

	base := &stubProvider{}
	cfg := Config{Provider: "anthropic", BaseURL: srv.URL, APIKey: "sk-ant", Model: "claude-config"}
	p := newToolStreamProvider(base, cfg).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())

	temp := 0.2
	req := &TurnStreamRequest{
		Model:       "claude-turn",
		Messages:    testMessages(),
		Tools:       testTools(),
		Temperature: &temp,
		MaxTokens:   4096,
	}
	ch, err := p.StreamTurn(context.Background(), req)
	if err != nil {
		t.Fatalf("StreamTurn: %v", err)
	}
	events := collectTurnEvents(t, ch)
	for _, ev := range events {
		if ev.Error != "" {
			t.Fatalf("turn stream error: %s", ev.Error)
		}
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("HTTP POSTs = %d, want 1", got)
	}
	if base.callToolsHits.Load() != 0 || base.streamCalls.Load() != 0 {
		t.Fatalf("delegated provider calls: callTools=%d stream=%d, want 0", base.callToolsHits.Load(), base.streamCalls.Load())
	}
	if len(p.cached) != 0 || len(p.cacheOrder) != 0 {
		t.Fatalf("fingerprint cache used: %+v %v", p.cached, p.cacheOrder)
	}
	if len(events) != 3 {
		t.Fatalf("events = %+v, want 3", events)
	}
	if events[0].ReasoningDelta != "plan " || events[1].TextDelta != "answer" {
		t.Fatalf("deltas = %+v", events[:2])
	}
	final := events[2]
	if !final.Done {
		t.Fatalf("final not Done: %+v", final)
	}
	if len(final.ToolCalls) != 1 || final.ToolCalls[0].ID != "toolu_1" ||
		final.ToolCalls[0].Name != "read_file" || final.ToolCalls[0].Arguments != `{"path":"main.go"}` {
		t.Fatalf("tool calls = %+v", final.ToolCalls)
	}
	if final.Usage == nil || final.Usage.PromptTokens != 533 || final.Usage.CompletionTokens != 5 || final.Usage.TotalTokens != 538 {
		t.Fatalf("final usage = %+v", final.Usage)
	}
	if final.Cache != (CacheStats{CacheReadTokens: 512, CacheCreationTokens: 12}) {
		t.Fatalf("final cache = %+v", final.Cache)
	}
	usageEvents := 0
	for _, ev := range events {
		if ev.Usage != nil {
			usageEvents++
		}
	}
	if usageEvents != 1 {
		t.Fatalf("usage events = %d, want 1", usageEvents)
	}
	if cs := p.CacheStats(); cs != (CacheStats{CacheReadTokens: 512, CacheCreationTokens: 12}) {
		t.Fatalf("cumulative cache stats = %+v, want booked once", cs)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("captured bodies = %d, want 1", len(bodies))
	}
	body := bodies[0]
	if got, _ := body["model"].(string); got != "claude-turn" {
		t.Fatalf("wire model = %q, want claude-turn", got)
	}
	if got, _ := body["max_tokens"].(float64); got != 4096 {
		t.Fatalf("wire max_tokens = %v, want 4096", got)
	}
	if got, _ := body["temperature"].(float64); got != 0.2 {
		t.Fatalf("wire temperature = %v, want 0.2", got)
	}
}

func TestStreamTurnOpenAIThinkingDisabledOmitsReasoningEffort(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_REASONING_STRATEGY", "")
	var requests atomic.Int32
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		requests.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"plain\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cfg := Config{Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "gpt-test", ThinkingEffort: ThinkingHigh}
	p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)
	ch, err := p.StreamTurn(context.Background(), &TurnStreamRequest{
		Messages:        testMessages(),
		Tools:           testTools(),
		ThinkingEnabled: false,
	})
	if err != nil {
		t.Fatalf("StreamTurn: %v", err)
	}
	events := collectTurnEvents(t, ch)
	if len(events) != 2 || events[0].TextDelta != "plain" || !events[1].Done {
		t.Fatalf("events = %+v", events)
	}
	if requests.Load() != 1 {
		t.Fatalf("HTTP POSTs = %d, want 1", requests.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if _, ok := bodies[0]["reasoning_effort"]; ok {
		t.Fatalf("reasoning_effort sent while ThinkingEnabled=false: %+v", bodies[0])
	}
}

func TestStreamTurnFallbackDoesNotTouchFingerprintCache(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "1")
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "temporary outage", http.StatusInternalServerError)
	}))
	defer srv.Close()

	base := &stubProvider{tools: &synth.ToolCallResponse{
		Content:   "fallback answer",
		ToolCalls: []synth.FunctionCall{{ID: "c1", Name: "read_file", Arguments: `{"path":"a.go"}`}},
		Usage:     synth.Usage{PromptTokens: 5, CompletionTokens: 4, TotalTokens: 9},
	}}
	cfg := Config{Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "gpt-test"}
	p := newToolStreamProvider(base, cfg).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())
	sentinelKey, sentinel := seedFingerprintCache(p, testMessages(), testTools())

	ch, err := p.StreamTurn(context.Background(), &TurnStreamRequest{
		Messages: testMessages(),
		Tools:    testTools(),
	})
	if err != nil {
		t.Fatalf("StreamTurn: %v", err)
	}
	events := collectTurnEvents(t, ch)
	for _, ev := range events {
		if ev.Error != "" {
			t.Fatalf("turn stream error: %s", ev.Error)
		}
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("HTTP POSTs = %d, want 1 (retry budget 1)", got)
	}
	if base.callToolsHits.Load() != 1 {
		t.Fatalf("fallback CallTools = %d, want 1", base.callToolsHits.Load())
	}
	assertFingerprintCacheUntouched(t, p, sentinelKey, sentinel)
	if len(events) != 2 || events[0].TextDelta != "fallback answer" {
		t.Fatalf("events = %+v", events)
	}
	final := events[1]
	if !final.Done || len(final.ToolCalls) != 1 || final.ToolCalls[0].ID != "c1" {
		t.Fatalf("final = %+v", final)
	}
	usageEvents := 0
	for _, ev := range events {
		if ev.Usage != nil {
			usageEvents++
			if ev.Usage.TotalTokens != 9 {
				t.Fatalf("usage = %+v, want total 9", ev.Usage)
			}
		}
	}
	if usageEvents != 1 {
		t.Fatalf("usage events = %d, want 1", usageEvents)
	}
}

func TestLegacyProviderStreamerAdapter(t *testing.T) {
	stream := []synth.Chunk{
		{Content: "hello "},
		{Content: "world", Done: true, Usage: &synth.Usage{PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12}},
	}
	base := &stubProvider{
		streamResults: [][]synth.Chunk{stream},
		tools: &synth.ToolCallResponse{
			Content:   "hello world",
			ToolCalls: []synth.FunctionCall{{ID: "c1", Name: "read_file", Arguments: `{"path":"a.go"}`}},
			Usage:     synth.Usage{PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12},
		},
	}
	streamer := AsNativeToolStreamer(base)
	if _, ok := streamer.(*legacyProviderStreamer); !ok {
		t.Fatalf("AsNativeToolStreamer returned %T, want *legacyProviderStreamer", streamer)
	}
	ch, err := streamer.StreamTurn(context.Background(), &TurnStreamRequest{
		Model:    "legacy",
		Messages: testMessages(),
		Tools:    testTools(),
	})
	if err != nil {
		t.Fatalf("StreamTurn: %v", err)
	}
	events := collectTurnEvents(t, ch)
	for _, ev := range events {
		if ev.Error != "" {
			t.Fatalf("turn stream error: %s", ev.Error)
		}
	}
	if base.streamCalls.Load() != 1 || base.callToolsHits.Load() != 1 {
		t.Fatalf("legacy calls: stream=%d callTools=%d, want 1 each", base.streamCalls.Load(), base.callToolsHits.Load())
	}
	var text strings.Builder
	for _, ev := range events {
		text.WriteString(ev.TextDelta)
	}
	if text.String() != "hello world" {
		t.Fatalf("text = %q", text.String())
	}
	final := events[len(events)-1]
	if !final.Done || len(final.ToolCalls) != 1 || final.ToolCalls[0].ID != "c1" {
		t.Fatalf("final = %+v", final)
	}
	if final.Usage == nil || final.Usage.TotalTokens != 12 {
		t.Fatalf("final usage = %+v", final.Usage)
	}
	usageEvents := 0
	for _, ev := range events {
		if ev.Usage != nil {
			usageEvents++
		}
	}
	if usageEvents != 1 {
		t.Fatalf("usage events = %d, want 1 (no stream+CallTools double count)", usageEvents)
	}

	// When the provider stream reports no usage, the CallTools usage is used
	// once and CallTools content is not re-emitted over streamed text.
	fallbackUsage := &stubProvider{
		streamResults: [][]synth.Chunk{{{Content: "streamed", Done: true}}},
		tools: &synth.ToolCallResponse{
			Content: "streamed",
			Usage:   synth.Usage{PromptTokens: 3, CompletionTokens: 3, TotalTokens: 6},
		},
	}
	ch2, err := AsNativeToolStreamer(fallbackUsage).StreamTurn(context.Background(), &TurnStreamRequest{
		Messages: testMessages(),
		Tools:    testTools(),
	})
	if err != nil {
		t.Fatalf("StreamTurn fallback usage: %v", err)
	}
	events2 := collectTurnEvents(t, ch2)
	var text2 strings.Builder
	usageEvents2 := 0
	for _, ev := range events2 {
		text2.WriteString(ev.TextDelta)
		if ev.Usage != nil {
			usageEvents2++
			if ev.Usage.TotalTokens != 6 {
				t.Fatalf("fallback usage = %+v, want total 6", ev.Usage)
			}
		}
	}
	if text2.String() != "streamed" {
		t.Fatalf("text = %q, want streamed once", text2.String())
	}
	if usageEvents2 != 1 {
		t.Fatalf("usage events = %d, want 1", usageEvents2)
	}

	demo := AsNativeToolStreamer(synth.NewDemoProvider())
	if _, ok := demo.(*legacyProviderStreamer); !ok {
		t.Fatalf("demo provider adapter = %T, want *legacyProviderStreamer", demo)
	}
	demoCh, err := demo.StreamTurn(context.Background(), &TurnStreamRequest{
		Messages: []synth.ChatMessage{{Role: "user", Content: "hello"}},
	})
	if err != nil {
		t.Fatalf("demo StreamTurn: %v", err)
	}
	demoEvents := collectTurnEvents(t, demoCh)
	if len(demoEvents) == 0 {
		t.Fatal("demo StreamTurn produced no events")
	}
	for _, ev := range demoEvents {
		if ev.Error != "" {
			t.Fatalf("demo stream error: %s", ev.Error)
		}
	}
	if !demoEvents[len(demoEvents)-1].Done {
		t.Fatalf("demo stream did not finish with Done: %+v", demoEvents)
	}
}

func TestStreamTurnGeminiToolImagePreservesInlineData(t *testing.T) {
	for _, live := range []bool{false, true} {
		live := live
		name := "buffered"
		if live {
			name = "live"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("FORGE_STREAM_TOOLS", "")
			t.Setenv("FORGE_STREAM_RETRIES", "")
			t.Setenv("FORGE_STREAM_LIVE", "")

			path, data := p17TestPNG(t, t.TempDir(), "one.png")
			msgs := []synth.ChatMessage{
				{Role: "system", Content: "sys"},
				{Role: "user", Content: "look"},
				{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: "c1", Name: "computer_screenshot", Arguments: `{}`}}},
				{Role: "tool", ToolCallID: "c1", Content: "[screenshot] " + path + "\n" + FormatToolImageMarker(p17ToolImageRef(path, "computer_screenshot"))},
			}
			var requests atomic.Int32
			var mu sync.Mutex
			var bodies []map[string]any
			var paths []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := requests.Add(1)
				raw, _ := io.ReadAll(r.Body)
				var body map[string]any
				_ = json.Unmarshal(raw, &body)
				mu.Lock()
				bodies = append(bodies, body)
				paths = append(paths, r.URL.Path)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if n == 1 {
					fmt.Fprint(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"looking"},{"functionCall":{"name":"computer_click","args":{"x":1,"y":2}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}}`)
					return
				}
				fmt.Fprint(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"plain gemini"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":6,"candidatesTokenCount":3,"totalTokenCount":9}}`)
			}))
			defer srv.Close()

			cfg := Config{Provider: "gemini", BaseURL: srv.URL, APIKey: "gk", Model: "gemini-config"}
			p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)
			p.SetToolDefinitions(testTools())
			sentinelKey, sentinel := seedFingerprintCache(p, msgs, testTools())

			temp := 0.35
			ctx := context.Background()
			if live {
				ctx = WithLiveStream(ctx, true)
			}

			// Tool-enabled round: native inlineData payload plus tool declarations.
			ch, err := p.StreamTurn(ctx, &TurnStreamRequest{
				Model:           "gemini-turn",
				Messages:        msgs,
				Tools:           testTools(),
				Temperature:     &temp,
				MaxTokens:       777,
				ThinkingEnabled: true,
			})
			if err != nil {
				t.Fatalf("StreamTurn tool round: %v", err)
			}
			events := collectTurnEvents(t, ch)
			for _, ev := range events {
				if ev.Error != "" {
					t.Fatalf("tool round stream error: %s", ev.Error)
				}
			}
			if len(events) != 2 || events[0].TextDelta != "looking" || !events[1].Done {
				t.Fatalf("tool round events = %+v", events)
			}
			final := events[1]
			if len(final.ToolCalls) != 1 || final.ToolCalls[0].Name != "computer_click" || final.ToolCalls[0].Arguments != `{"x":1,"y":2}` {
				t.Fatalf("tool call = %+v", final.ToolCalls)
			}
			if final.Usage == nil || final.Usage.TotalTokens != 7 {
				t.Fatalf("tool round usage = %+v", final.Usage)
			}

			// No-tool round: must still take the native inlineData path.
			ch2, err := p.StreamTurn(ctx, &TurnStreamRequest{
				Model:           "gemini-plain",
				Messages:        msgs,
				Tools:           []synth.ToolDefinition{},
				Temperature:     &temp,
				MaxTokens:       555,
				ThinkingEnabled: true,
			})
			if err != nil {
				t.Fatalf("StreamTurn no-tool round: %v", err)
			}
			events2 := collectTurnEvents(t, ch2)
			for _, ev := range events2 {
				if ev.Error != "" {
					t.Fatalf("no-tool round stream error: %s", ev.Error)
				}
			}
			if len(events2) != 2 || events2[0].TextDelta != "plain gemini" || !events2[1].Done {
				t.Fatalf("no-tool round events = %+v", events2)
			}
			if len(events2[1].ToolCalls) != 0 || events2[1].Usage == nil || events2[1].Usage.TotalTokens != 9 {
				t.Fatalf("no-tool final = %+v", events2[1])
			}
			if got := requests.Load(); got != 2 {
				t.Fatalf("HTTP POSTs = %d, want 2 (one per round)", got)
			}
			if len(p.cached) != 1 {
				t.Fatalf("fingerprint cache written: %d entries", len(p.cached))
			}
			assertFingerprintCacheUntouched(t, p, sentinelKey, sentinel)

			wantData := base64.StdEncoding.EncodeToString(data)
			hasInline := func(body map[string]any) bool {
				contents, _ := body["contents"].([]any)
				for _, c := range contents {
					cm, _ := c.(map[string]any)
					parts, _ := cm["parts"].([]any)
					for _, part := range parts {
						pm, _ := part.(map[string]any)
						inline, ok := pm["inlineData"].(map[string]any)
						if ok && inline["mimeType"] == "image/png" && inline["data"] == wantData {
							return true
						}
					}
				}
				return false
			}

			mu.Lock()
			defer mu.Unlock()
			if len(bodies) != 2 || len(paths) != 2 {
				t.Fatalf("captured requests = %d, want 2", len(bodies))
			}
			if !strings.Contains(paths[0], "/models/gemini-turn:generateContent") {
				t.Fatalf("tool round path = %q, want request model override", paths[0])
			}
			if !strings.Contains(paths[1], "/models/gemini-plain:generateContent") {
				t.Fatalf("no-tool round path = %q, want request model override", paths[1])
			}
			for i, body := range bodies {
				if !hasInline(body) {
					t.Fatalf("round %d payload dropped inlineData image part: %+v", i+1, body)
				}
				gen, _ := body["generationConfig"].(map[string]any)
				if got, _ := gen["temperature"].(float64); got != 0.35 {
					t.Fatalf("round %d temperature = %v, want 0.35", i+1, got)
				}
			}
			if gen, _ := bodies[0]["generationConfig"].(map[string]any); gen["maxOutputTokens"] != float64(777) {
				t.Fatalf("tool round maxOutputTokens = %v, want 777", gen["maxOutputTokens"])
			}
			if _, ok := bodies[0]["tools"]; !ok {
				t.Fatalf("tool round missing tools: %+v", bodies[0])
			}
			if gen, _ := bodies[1]["generationConfig"].(map[string]any); gen["maxOutputTokens"] != float64(555) {
				t.Fatalf("no-tool round maxOutputTokens = %v, want 555", gen["maxOutputTokens"])
			}
			if _, ok := bodies[1]["tools"]; ok {
				t.Fatalf("no-tool round unexpectedly sent tools: %+v", bodies[1])
			}
		})
	}
}

func TestStreamTurnGeminiToolImageFallbackPreservesInlineData(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "1")
	t.Setenv("FORGE_STREAM_LIVE", "")
	path, data := p17TestPNG(t, t.TempDir(), "one.png")
	msgs := []synth.ChatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "look"},
		{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: "c1", Name: "computer_screenshot", Arguments: `{}`}}},
		{Role: "tool", ToolCallID: "c1", Content: "[screenshot] " + path + "\n" + FormatToolImageMarker(p17ToolImageRef(path, "computer_screenshot"))},
	}
	var requests atomic.Int32
	var mu sync.Mutex
	var bodies []map[string]any
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		bodies = append(bodies, body)
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"message":"bad gateway"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"recovered"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2,"totalTokenCount":6}}`)
	}))
	defer srv.Close()

	cfg := Config{Provider: "gemini", BaseURL: srv.URL, APIKey: "gk", Model: "gemini-config"}
	p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())
	temp := 0.4
	ch, err := p.StreamTurn(context.Background(), &TurnStreamRequest{
		Model:           "gemini-fallback",
		Messages:        msgs,
		Tools:           testTools(),
		Temperature:     &temp,
		MaxTokens:       321,
		ThinkingEnabled: true,
	})
	if err != nil {
		t.Fatalf("StreamTurn: %v", err)
	}
	events := collectTurnEvents(t, ch)
	for _, ev := range events {
		if ev.Error != "" {
			t.Fatalf("turn stream error: %s", ev.Error)
		}
	}
	if len(events) != 2 || events[0].TextDelta != "recovered" || !events[1].Done {
		t.Fatalf("events = %+v", events)
	}
	if events[1].Usage == nil || events[1].Usage.TotalTokens != 6 {
		t.Fatalf("usage = %+v", events[1].Usage)
	}
	if got := requests.Load(); got != 2 {
		t.Fatalf("HTTP POSTs = %d, want 2 (initial attempt + fallback)", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("captured bodies = %d, want 2", len(bodies))
	}
	wantData := base64.StdEncoding.EncodeToString(data)
	for i, body := range bodies {
		if !strings.Contains(paths[i], "/models/gemini-fallback:generateContent") {
			t.Fatalf("request %d path = %q, want request model override", i+1, paths[i])
		}
		contents, _ := body["contents"].([]any)
		var sawInline bool
		for _, c := range contents {
			cm, _ := c.(map[string]any)
			parts, _ := cm["parts"].([]any)
			for _, part := range parts {
				pm, _ := part.(map[string]any)
				if inline, ok := pm["inlineData"].(map[string]any); ok &&
					inline["mimeType"] == "image/png" && inline["data"] == wantData {
					sawInline = true
				}
			}
		}
		if !sawInline {
			t.Fatalf("request %d dropped inlineData image part: %+v", i+1, body)
		}
		gen, _ := body["generationConfig"].(map[string]any)
		if gen["maxOutputTokens"] != float64(321) {
			t.Fatalf("request %d maxOutputTokens = %v, want 321", i+1, gen["maxOutputTokens"])
		}
	}
}

func TestStreamTurnReasoningOnlyClassificationConsistency(t *testing.T) {
	for _, live := range []bool{false, true} {
		live := live
		name := "buffered"
		if live {
			name = "live"
		}
		t.Run(name, func(t *testing.T) {
			newReasoningServer := func(requests *atomic.Int32) *httptest.Server {
				return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					requests.Add(1)
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"thought\"}}]}\n\n")
					fmt.Fprint(w, "data: [DONE]\n\n")
				}))
			}
			ctxFor := func() context.Context {
				ctx := context.Background()
				if live {
					ctx = WithLiveStream(ctx, true)
				}
				return ctx
			}

			t.Run("reasoning_enabled", func(t *testing.T) {
				t.Setenv("FORGE_STREAM_TOOLS", "")
				t.Setenv("FORGE_REASONING_STRATEGY", "")
				t.Setenv("FORGE_REASONING_REPLAY", "")
				t.Setenv("FORGE_STREAM_RETRIES", "1")
				t.Setenv("FORGE_STREAM_LIVE", "")
				var requests atomic.Int32
				srv := newReasoningServer(&requests)
				defer srv.Close()
				p := newToolStreamProvider(&stubProvider{}, Config{
					Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "gpt-test",
				}).(*toolStreamProvider)
				p.SetToolDefinitions(testTools())
				ch, err := p.StreamTurn(ctxFor(), &TurnStreamRequest{Messages: testMessages(), Tools: testTools()})
				if err != nil {
					t.Fatalf("StreamTurn: %v", err)
				}
				events := collectTurnEvents(t, ch)
				if len(events) != 2 || events[0].ReasoningDelta != "thought" || !events[1].Done {
					t.Fatalf("events = %+v, want ReasoningDelta then Done", events)
				}
				if requests.Load() != 1 {
					t.Fatalf("HTTP POSTs = %d, want 1", requests.Load())
				}
			})

			t.Run("reasoning_disabled", func(t *testing.T) {
				t.Setenv("FORGE_STREAM_TOOLS", "")
				t.Setenv("FORGE_REASONING_STRATEGY", "off")
				t.Setenv("FORGE_REASONING_REPLAY", "")
				t.Setenv("FORGE_STREAM_RETRIES", "1")
				t.Setenv("FORGE_STREAM_LIVE", "")
				var requests atomic.Int32
				srv := newReasoningServer(&requests)
				defer srv.Close()
				p := newToolStreamProvider(&stubProvider{}, Config{
					Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "gpt-test",
				}).(*toolStreamProvider)
				p.SetToolDefinitions(testTools())
				ch, err := p.StreamTurn(ctxFor(), &TurnStreamRequest{Messages: testMessages(), Tools: testTools()})
				if err != nil {
					t.Fatalf("StreamTurn: %v", err)
				}
				events := collectTurnEvents(t, ch)
				if len(events) != 1 || events[0].Error == "" || events[0].Done {
					t.Fatalf("events = %+v, want reasoning-only stream classified empty with Error", events)
				}
				if requests.Load() != 1 {
					t.Fatalf("HTTP POSTs = %d, want 1", requests.Load())
				}
			})
		})
	}
}

func TestScopedToolProviderStreamTurnForwardsScopedTools(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_REASONING_STRATEGY", "")
	var requests atomic.Int32
	var mu sync.Mutex
	var toolNames []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var body struct {
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		for _, def := range body.Tools {
			toolNames = append(toolNames, def.Function.Name)
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"scoped-ok\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	shared := newToolStreamProvider(&stubProvider{}, Config{
		Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "gpt-test",
	}).(*toolStreamProvider)
	shared.SetToolDefinitions([]synth.ToolDefinition{
		{Type: "function", Function: synth.FunctionDefinition{Name: "main_only"}},
	})
	defs := []synth.ToolDefinition{
		{Type: "function", Function: synth.FunctionDefinition{Name: "worker_tool", Description: "scoped"}},
	}
	scoped := ScopedToolProvider(shared, defs)
	streamer, ok := scoped.(NativeToolStreamer)
	if !ok {
		t.Fatalf("ScopedToolProvider does not implement NativeToolStreamer: %T", scoped)
	}
	ch, err := streamer.StreamTurn(context.Background(), &TurnStreamRequest{
		Messages: []synth.ChatMessage{{Role: "user", Content: "task"}},
	})
	if err != nil {
		t.Fatalf("StreamTurn: %v", err)
	}
	events := collectTurnEvents(t, ch)
	for _, ev := range events {
		if ev.Error != "" {
			t.Fatalf("turn stream error: %s", ev.Error)
		}
	}
	if requests.Load() != 1 {
		t.Fatalf("HTTP POSTs = %d, want 1", requests.Load())
	}
	var text strings.Builder
	for _, ev := range events {
		text.WriteString(ev.TextDelta)
	}
	if text.String() != "scoped-ok" {
		t.Fatalf("text = %q", text.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(toolNames) != 1 || toolNames[0] != "worker_tool" {
		t.Fatalf("wire tools = %v, want [worker_tool]", toolNames)
	}
	if len(shared.cached) != 0 || len(shared.cacheOrder) != 0 {
		t.Fatalf("shared fingerprint cache mutated: %+v %v", shared.cached, shared.cacheOrder)
	}
}

func TestStreamTurnAnthropicExtendedAndInterleavedThinking(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	var mu sync.Mutex
	var bodies []map[string]any
	var betas []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		bodies = append(bodies, body)
		betas = append(betas, r.Header.Get("anthropic-beta"))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10}}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"hmm\"}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":4}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srv.Close()

	cfg := Config{Provider: "anthropic", BaseURL: srv.URL, APIKey: "sk-ant", Model: "claude-sonnet-4", ThinkingEffort: ThinkingMedium}
	p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)

	// 1. Thinking enabled with tools: emits thinking block, omits temperature, adds interleaved beta header.
	ch, err := p.StreamTurn(context.Background(), &TurnStreamRequest{
		Messages:        testMessages(),
		Tools:           testTools(),
		MaxTokens:       4096,
		Temperature:     floatPtr(0.3),
		ThinkingEnabled: true,
	})
	if err != nil {
		t.Fatalf("StreamTurn enabled: %v", err)
	}
	_ = collectTurnEvents(t, ch)

	// 2. Thinking disabled: omits thinking and beta header, preserves temperature.
	ch2, err := p.StreamTurn(context.Background(), &TurnStreamRequest{
		Messages:        testMessages(),
		Tools:           testTools(),
		MaxTokens:       4096,
		Temperature:     floatPtr(0.3),
		ThinkingEnabled: false,
	})
	if err != nil {
		t.Fatalf("StreamTurn disabled: %v", err)
	}
	_ = collectTurnEvents(t, ch2)

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2", len(bodies))
	}
	th, ok := bodies[0]["thinking"].(map[string]any)
	if !ok || th["type"] != "enabled" || th["budget_tokens"] != float64(3072) {
		t.Fatalf("enabled thinking payload = %+v (want clamped budget 3072 for max_tokens 4096)", bodies[0]["thinking"])
	}
	if _, hasTemp := bodies[0]["temperature"]; hasTemp {
		t.Fatalf("temperature must be omitted when thinking is enabled: %+v", bodies[0])
	}
	if betas[0] != anthropicInterleavedThinkingBeta {
		t.Fatalf("anthropic-beta = %q, want %q", betas[0], anthropicInterleavedThinkingBeta)
	}
	if _, hasThinking := bodies[1]["thinking"]; hasThinking {
		t.Fatalf("thinking must be omitted when disabled: %+v", bodies[1])
	}
	if betas[1] != "" {
		t.Fatalf("anthropic-beta must be empty when disabled, got %q", betas[1])
	}
	if got, _ := bodies[1]["temperature"].(float64); got != 0.3 {
		t.Fatalf("disabled temperature = %v, want 0.3", got)
	}
}

func floatPtr(v float64) *float64 { return &v }

func TestStreamTurnAnthropicDeferredToolsAndMergedBetas(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	var mu sync.Mutex
	var body map[string]any
	var beta string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		body = b
		beta = r.Header.Get("anthropic-beta")
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10}}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srv.Close()

	cfg := Config{Provider: "anthropic", BaseURL: srv.URL, APIKey: "sk-ant", Model: "claude-sonnet-4", ThinkingEffort: ThinkingLow}
	p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)
	ch, err := p.StreamTurn(context.Background(), &TurnStreamRequest{
		Messages:        testMessages(),
		Tools:           testTools(),
		MaxTokens:       4096,
		ThinkingEnabled: true,
		DeferredTools:   map[string]bool{"read_file": true},
	})
	if err != nil {
		t.Fatalf("StreamTurn: %v", err)
	}
	_ = collectTurnEvents(t, ch)

	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(beta, anthropicInterleavedThinkingBeta) || !strings.Contains(beta, anthropicAdvancedToolUseBeta) {
		t.Fatalf("expected merged betas, got %q", beta)
	}
	rawTools, _ := body["tools"].([]any)
	if len(rawTools) != 1 {
		t.Fatalf("tools = %+v", body["tools"])
	}
	toolObj, _ := rawTools[0].(map[string]any)
	if toolObj["defer_loading"] != true {
		t.Fatalf("expected defer_loading=true on read_file, got %+v", toolObj)
	}
}

func TestLiveTurnStreamEmitsToolCallDeltaBeforeDone(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c_live\",\"function\":{\"name\":\"write_file\",\"arguments\":\"{\\\"path\\\":\\\"a\"}}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\".go\\\"}\"}}]}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cfg := Config{Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "gpt-test"}
	p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)
	ch, err := p.StreamTurn(WithToolCallDeltas(WithLiveStream(context.Background(), true), true), &TurnStreamRequest{
		Messages: testMessages(),
		Tools:    testTools(),
	})
	if err != nil {
		t.Fatalf("StreamTurn: %v", err)
	}
	events := collectTurnEvents(t, ch)
	deltas := 0
	doneIdx := -1
	for i, ev := range events {
		if ev.ToolCallDelta != nil {
			deltas++
			if doneIdx >= 0 {
				t.Fatalf("ToolCallDelta arrived after Done: %+v", events)
			}
		}
		if ev.Done {
			doneIdx = i
			if len(ev.ToolCalls) != 1 || ev.ToolCalls[0].Arguments != `{"path":"a.go"}` {
				t.Fatalf("unexpected accumulated tool call: %+v", ev.ToolCalls)
			}
		}
	}
	if deltas < 2 || doneIdx < 0 {
		t.Fatalf("expected >=2 ToolCallDelta before Done, got deltas=%d events=%+v", deltas, events)
	}
}
