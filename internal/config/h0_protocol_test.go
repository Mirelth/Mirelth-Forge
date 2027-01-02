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

func anthropicThinkingTestRequest(t *testing.T, srvURL string, thinking bool) *TurnStreamRequest {
	return &TurnStreamRequest{
		Messages: []synth.ChatMessage{
			{Role: "user", Content: "fix it"},
		},
		Tools:           testTools(),
		MaxTokens:       4096,
		ThinkingEnabled: thinking,
	}
}

func TestAnthropicInterleavedThinkingSignatureReplay(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "1")
	var mu sync.Mutex
	var bodies []map[string]any
	round := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		bodies = append(bodies, body)
		round++
		cur := round
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if cur == 1 {
			fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10}}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"plan \"}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"sig_abc\"}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"answer\"}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"content_block_start\",\"index\":2,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"read_file\"}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":2,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"path\\\":\\\"main.go\\\"}\"}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":5},\"delta\":{\"stop_reason\":\"tool_use\"}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"message_stop\"}\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10}}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"done\"}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":2},\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srv.Close()

	cfg := Config{Provider: "anthropic", BaseURL: srv.URL, APIKey: "sk-ant", Model: "claude-sonnet-4", ThinkingEffort: ThinkingMedium}
	p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)

	ch, err := p.StreamTurn(context.Background(), anthropicThinkingTestRequest(t, srv.URL, true))
	if err != nil {
		t.Fatal(err)
	}
	events := collectTurnEvents(t, ch)
	if len(events) == 0 || !events[len(events)-1].Done {
		t.Fatalf("first round events = %+v", events)
	}
	final := events[len(events)-1]
	if len(final.ToolCalls) != 1 || final.ToolCalls[0].ID != "toolu_1" {
		t.Fatalf("first round tool calls = %+v", final.ToolCalls)
	}

	// Round two replays the assistant tool-use message plus its tool result.
	nextReq := &TurnStreamRequest{
		Messages: []synth.ChatMessage{
			{Role: "user", Content: "fix it"},
			{Role: "assistant", Content: "answer", ToolCalls: final.ToolCalls},
			{Role: "tool", ToolCallID: "toolu_1", Content: "file body"},
		},
		Tools:           testTools(),
		MaxTokens:       4096,
		ThinkingEnabled: true,
	}
	ch2, err := p.StreamTurn(context.Background(), nextReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = collectTurnEvents(t, ch2)

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2", len(bodies))
	}
	msgs, _ := bodies[1]["messages"].([]any)
	if len(msgs) < 2 {
		t.Fatalf("round two messages = %+v", bodies[1]["messages"])
	}
	assistant, _ := msgs[1].(map[string]any)
	blocks, _ := assistant["content"].([]any)
	if len(blocks) < 2 {
		t.Fatalf("assistant blocks = %+v", blocks)
	}
	first, _ := blocks[0].(map[string]any)
	if first["type"] != "thinking" || first["thinking"] != "plan " || first["signature"] != "sig_abc" {
		t.Fatalf("replayed thinking block = %+v, want thinking+signature", first)
	}
	foundToolUse := false
	for _, b := range blocks {
		bm, _ := b.(map[string]any)
		if bm["type"] == "tool_use" && bm["id"] == "toolu_1" {
			foundToolUse = true
		}
	}
	if !foundToolUse {
		t.Fatalf("tool_use block missing after thinking replay: %+v", blocks)
	}
}

func TestAnthropicMessageDeltaRecomputesPromptTokens(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":100}}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":5,\"cache_creation_input_tokens\":20,\"cache_read_input_tokens\":300},\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srv.Close()
	cfg := Config{Provider: "anthropic", BaseURL: srv.URL, APIKey: "sk-ant", Model: "claude-sonnet-4"}
	p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)
	ch, err := p.StreamTurn(context.Background(), &TurnStreamRequest{
		Messages:  testMessages(),
		Tools:     testTools(),
		MaxTokens: 4096,
	})
	if err != nil {
		t.Fatal(err)
	}
	events := collectTurnEvents(t, ch)
	final := events[len(events)-1]
	if final.Usage == nil || final.Usage.PromptTokens != 420 || final.Usage.CompletionTokens != 5 || final.Usage.TotalTokens != 425 {
		t.Fatalf("usage = %+v, want prompt=420 completion=5 total=425", final.Usage)
	}
	if final.Cache.CacheCreationTokens != 20 || final.Cache.CacheReadTokens != 300 {
		t.Fatalf("cache = %+v, want 20/300", final.Cache)
	}
}

func TestAnthropicStreamUserAgentUsesVersion(t *testing.T) {
	var ua string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua = r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1}}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"x\"}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srv.Close()
	p, err := newAnthropicProvider(synth.Config{APIKey: "k", BaseURL: srv.URL, Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: []synth.ChatMessage{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	if ua == "forge-go/0.3.1" || !strings.HasPrefix(ua, "forge-go/") || ua == "forge-go/" {
		t.Fatalf("User-Agent = %q, want forge-go/<current version>", ua)
	}
}

func TestOpenAIResponsesPayloadTemperatureAndProjectedImages(t *testing.T) {
	t.Setenv("FORGE_TOOL_IMAGE_WINDOW", "1")
	t.Setenv("FORGE_PROMPT_CACHE_KEY", "")
	marker := FormatToolImageMarker(ToolImageRef{Path: "/nonexistent/shot.png", MIME: "image/png", Source: "screenshot", Status: "ready"})
	msgs := []synth.ChatMessage{
		{Role: "user", Content: "look"},
		{Role: "tool", ToolCallID: "c1", Content: "older " + marker},
		{Role: "tool", ToolCallID: "c2", Content: "latest " + marker},
	}
	_, input := openAIResponsesInput(msgs)
	raw, _ := json.Marshal(input)
	if strings.Contains(string(raw), toolImageMarkerOpen) {
		t.Fatalf("signed image marker leaked into Responses input: %s", raw)
	}
	if !strings.Contains(string(raw), "tool-image folded") {
		t.Fatalf("expected folded summary in Responses input: %s", raw)
	}
	cfg := Config{Provider: "openai", Model: "gpt-5", BaseURL: "https://api.openai.com/v1", Cwd: "/repo"}
	p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)
	temp := 0.4
	payload := p.openAIResponsesPayload(context.Background(), &synth.CompletionRequest{
		Messages:    msgs,
		Temperature: &temp,
	}, nil)
	if got, _ := payload["temperature"].(float64); got != 0.4 {
		t.Fatalf("temperature = %v, want 0.4 in %+v", payload["temperature"], payload)
	}
}

func TestOpenAIResponsesAzureEndpointAndNonStreamJSON(t *testing.T) {
	t.Setenv("FORGE_OPENAI_WIRE_API", "responses")
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "1")
	t.Setenv("FORGE_AZURE_API_VERSION", "2025-03-11")
	var gotPath, gotQuery, gotKey, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		gotKey, gotAuth = r.Header.Get("api-key"), r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"output":[
				{"type":"message","content":[{"type":"output_text","text":"hello "}]},
				{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"a.go\"}"}
			],
			"usage":{"input_tokens":40,"output_tokens":7,"total_tokens":47,"input_tokens_details":{"cached_tokens":30}}
		}`))
	}))
	defer srv.Close()
	cfg := Config{Provider: "azure", BaseURL: srv.URL + "/openai/deployments/dep", APIKey: "azkey", Model: "dep"}
	p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)
	ch, err := p.StreamTurn(context.Background(), &TurnStreamRequest{
		Messages:  testMessages(),
		Tools:     testTools(),
		MaxTokens: 1024,
	})
	if err != nil {
		t.Fatal(err)
	}
	events := collectTurnEvents(t, ch)
	if len(events) != 2 || events[0].TextDelta != "hello " || !events[1].Done {
		t.Fatalf("events = %+v", events)
	}
	final := events[1]
	if len(final.ToolCalls) != 1 || final.ToolCalls[0].ID != "call_1" || final.ToolCalls[0].Name != "read_file" || final.ToolCalls[0].Arguments != `{"path":"a.go"}` {
		t.Fatalf("tool calls = %+v", final.ToolCalls)
	}
	if final.Usage == nil || final.Usage.PromptTokens != 40 || final.Usage.CompletionTokens != 7 || final.Cache.CacheReadTokens != 30 {
		t.Fatalf("usage/cache = %+v / %+v", final.Usage, final.Cache)
	}
	if gotPath != "/openai/deployments/dep/responses" || !strings.Contains(gotQuery, "api-version=2025-03-11") {
		t.Fatalf("path=%q query=%q", gotPath, gotQuery)
	}
	if gotKey != "azkey" || gotAuth != "" {
		t.Fatalf("api-key=%q auth=%q", gotKey, gotAuth)
	}
}

func TestOpenAIResponsesDoneEventsAndIncomplete(t *testing.T) {
	t.Setenv("FORGE_OPENAI_WIRE_API", "responses")
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "1")
	t.Setenv("FORGE_PROMPT_CACHE_KEY", "")

	var mode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if mode.Load() == 0 {
			fmt.Fprint(w, "data: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"id\":\"fc_a\",\"call_id\":\"call_a\",\"name\":\"read_file\"}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"response.function_call_arguments.done\",\"output_index\":0,\"item_id\":\"fc_a\",\"arguments\":\"{\\\"path\\\":\\\"b.go\\\"}\"}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":5,\"output_tokens\":2,\"total_tokens\":7}}}\n\n")
			return
		}
		if mode.Load() == 1 {
			fmt.Fprint(w, "data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"id\":\"fc_b\",\"call_id\":\"call_b\",\"name\":\"grep\",\"arguments\":\"{\\\"pattern\\\":\\\"x\\\"}\"}}\n\n")
			fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":8,\"output_tokens\":3,\"total_tokens\":11}}}\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"response.incomplete\",\"response\":{\"incomplete_details\":{\"reason\":\"max_output_tokens\"},\"usage\":{\"input_tokens\":8,\"output_tokens\":3,\"total_tokens\":11}}}\n\n")
	}))
	defer srv.Close()
	cfg := Config{Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "gpt-5"}
	p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)

	ch, err := p.StreamTurn(context.Background(), &TurnStreamRequest{Messages: testMessages(), Tools: testTools()})
	if err != nil {
		t.Fatal(err)
	}
	events := collectTurnEvents(t, ch)
	final := events[len(events)-1]
	if !final.Done || len(final.ToolCalls) != 1 || final.ToolCalls[0].Arguments != `{"path":"b.go"}` {
		t.Fatalf("function_call_arguments.done final = %+v", final)
	}

	mode.Store(1)
	ch2, err := p.StreamTurn(context.Background(), &TurnStreamRequest{Messages: testMessages(), Tools: testTools()})
	if err != nil {
		t.Fatal(err)
	}
	events2 := collectTurnEvents(t, ch2)
	sawCall := false
	for _, ev := range events2 {
		for _, tc := range ev.ToolCalls {
			if tc.Name == "grep" && tc.Arguments == `{"pattern":"x"}` {
				sawCall = true
			}
		}
	}
	if !sawCall {
		t.Fatalf("output_item.done call missing: %+v", events2)
	}

	mode.Store(2)
	ch3, err := p.StreamTurn(context.Background(), &TurnStreamRequest{Messages: testMessages(), Tools: testTools()})
	if err != nil {
		t.Fatal(err)
	}
	events3 := collectTurnEvents(t, ch3)
	sawErr := false
	for _, ev := range events3 {
		if strings.Contains(ev.Error, "incomplete") && strings.Contains(ev.Error, "max_output_tokens") {
			sawErr = true
		}
	}
	if !sawErr {
		t.Fatalf("response.incomplete error missing: %+v", events3)
	}
}

func TestOpenAIPromptCacheKeyAzureOpenAIAndSession(t *testing.T) {
	t.Setenv("FORGE_PROMPT_CACHE_KEY", "")
	base := Config{Provider: "azure-openai", Model: "gpt-5", Cwd: "/repo"}
	pA := newToolStreamProvider(&stubProvider{}, base).(*toolStreamProvider)
	req := &synth.CompletionRequest{Messages: testMessages()}
	kA, _ := pA.openAIPayload(context.Background(), req, nil)["prompt_cache_key"].(string)
	if !strings.HasPrefix(kA, "forge-") {
		t.Fatalf("azure-openai prompt_cache_key = %q", kA)
	}
	base2 := base
	base2.ResumeSession = "session-2"
	pC := newToolStreamProvider(&stubProvider{}, base2).(*toolStreamProvider)
	kC, _ := pC.openAIPayload(context.Background(), req, nil)["prompt_cache_key"].(string)
	if kA == kC || !strings.HasPrefix(kC, "forge-") {
		t.Fatalf("session binding failed: %q vs %q", kA, kC)
	}
}
