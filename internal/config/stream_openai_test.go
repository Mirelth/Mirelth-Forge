package config

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestOpenAIUsageCacheCounterVariants(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		wantRead int
		wantMiss int
	}{
		{
			name:     "openai prompt_tokens_details cached_tokens",
			raw:      `{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105,"prompt_tokens_details":{"cached_tokens":64}}`,
			wantRead: 64,
			wantMiss: 36,
		},
		{
			name:     "deepseek hit and miss counters",
			raw:      `{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105,"prompt_cache_hit_tokens":40,"prompt_cache_miss_tokens":60}`,
			wantRead: 40,
			wantMiss: 60,
		},
		{
			name:     "deepseek miss only derives hit",
			raw:      `{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105,"prompt_cache_miss_tokens":25}`,
			wantRead: 75,
			wantMiss: 25,
		},
		{
			name:     "no cache telemetry",
			raw:      `{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105}`,
			wantRead: 0,
			wantMiss: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var u openAIUsage
			if err := json.Unmarshal([]byte(tc.raw), &u); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if got := u.cacheReadTokens(); got != tc.wantRead {
				t.Fatalf("cacheReadTokens = %d, want %d", got, tc.wantRead)
			}
			if got := u.cacheMissTokens(); got != tc.wantMiss {
				t.Fatalf("cacheMissTokens = %d, want %d", got, tc.wantMiss)
			}
		})
	}
}

func TestOpenAIStreamCacheUsageAndReasoningDeltas(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_REASONING_STRATEGY", "")
	t.Setenv("FORGE_REASONING_REPLAY", "")
	var requests atomic.Int32
	srv := sseServer(t, &requests, func(w http.ResponseWriter) {
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"Think \"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning\":\"hard\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Calling read_file.\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"main.go\\\"}\"}}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":20,\"total_tokens\":120,\"prompt_tokens_details\":{\"cached_tokens\":64}}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	defer srv.Close()

	cfg := Config{Provider: "deepseek", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "deepseek-reasoner"}
	p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())
	var thoughts []string
	p.SetReasoningHandler(func(delta string) { thoughts = append(thoughts, delta) })

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, usage := drainChunks(t, ch)
	if content != "Calling read_file." {
		t.Fatalf("content = %q", content)
	}
	if usage == nil || usage.PromptTokens != 100 || usage.CompletionTokens != 20 || usage.TotalTokens != 120 {
		t.Fatalf("usage = %+v", usage)
	}
	if got := strings.Join(thoughts, ""); got != "Think hard" {
		t.Fatalf("thoughts = %q, want %q", got, "Think hard")
	}
	cs := p.CacheStats()
	if cs.CacheReadTokens != 64 || cs.CacheCreationTokens != 0 {
		t.Fatalf("cache stats = %+v, want read=64 creation=0", cs)
	}
	if got := p.CacheMissTokens(); got != 36 {
		t.Fatalf("cache miss = %d, want 36", got)
	}

	resp, err := p.CallTools(context.Background(), &synth.ToolCallRequest{Messages: testMessages(), Tools: testTools()})
	if err != nil {
		t.Fatalf("CallTools: %v", err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "call_1" {
		t.Fatalf("cached tool calls = %+v", resp.ToolCalls)
	}
}

func TestOpenAIStreamDeepSeekCacheCounters(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_REASONING_STRATEGY", "")
	var requests atomic.Int32
	srv := sseServer(t, &requests, func(w http.ResponseWriter) {
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":90,\"completion_tokens\":10,\"total_tokens\":100,\"prompt_cache_hit_tokens\":30,\"prompt_cache_miss_tokens\":60}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	defer srv.Close()

	cfg := Config{Provider: "deepseek", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "deepseek-chat"}
	p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, _ := drainChunks(t, ch)
	if content != "ok" {
		t.Fatalf("content = %q", content)
	}
	if cs := p.CacheStats(); cs.CacheReadTokens != 30 {
		t.Fatalf("cache stats = %+v, want read=30", cs)
	}
	if got := p.CacheMissTokens(); got != 60 {
		t.Fatalf("cache miss = %d, want 60", got)
	}
}

func TestOpenAINonStreamJSONParsesCacheAndReasoning(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_REASONING_STRATEGY", "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"choices":[{"message":{
				"content":"done",
				"reasoning_content":"because",
				"tool_calls":[{"id":"call_1","function":{"name":"read_file","arguments":"{\"path\":\"a.go\"}"}}]
			}}],
			"usage":{"prompt_tokens":50,"completion_tokens":5,"total_tokens":55,"prompt_cache_hit_tokens":30,"prompt_cache_miss_tokens":20}
		}`))
	}))
	defer srv.Close()

	cfg := Config{Provider: "deepseek", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "deepseek-reasoner"}
	p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())
	var thoughts strings.Builder
	p.SetReasoningHandler(func(delta string) { thoughts.WriteString(delta) })

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, usage := drainChunks(t, ch)
	if content != "done" {
		t.Fatalf("content = %q", content)
	}
	if usage == nil || usage.PromptTokens != 50 || usage.CompletionTokens != 5 || usage.TotalTokens != 55 {
		t.Fatalf("usage = %+v", usage)
	}
	if thoughts.String() != "because" {
		t.Fatalf("thoughts = %q, want %q", thoughts.String(), "because")
	}
	if cs := p.CacheStats(); cs.CacheReadTokens != 30 {
		t.Fatalf("cache stats = %+v, want read=30", cs)
	}
	if got := p.CacheMissTokens(); got != 20 {
		t.Fatalf("cache miss = %d, want 20", got)
	}
	resp, err := p.CallTools(context.Background(), &synth.ToolCallRequest{Messages: testMessages(), Tools: testTools()})
	if err != nil {
		t.Fatalf("CallTools: %v", err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "read_file" {
		t.Fatalf("cached tool calls = %+v", resp.ToolCalls)
	}
}

func TestOpenAIStreamDoesNotBookCacheStatsOnTruncatedStream(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_REASONING_STRATEGY", "")
	t.Setenv("FORGE_STREAM_RETRIES", "1")
	var requests atomic.Int32
	srv := sseServer(t, &requests, func(w http.ResponseWriter) {
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":5,\"total_tokens\":105,\"prompt_tokens_details\":{\"cached_tokens\":64}}}\n\n")
		// Missing [DONE]: the attempt is truncated and must not book cache stats.
	})
	defer srv.Close()

	cfg := Config{Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "gpt-4o-mini"}
	p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var sawErr string
	for c := range ch {
		if c.Error != "" {
			sawErr = c.Error
		}
	}
	if sawErr == "" {
		t.Fatal("expected truncated stream to surface an error chunk")
	}
	if cs := p.CacheStats(); cs != (CacheStats{}) {
		t.Fatalf("truncated stream booked cache stats: %+v", cs)
	}
	if got := p.CacheMissTokens(); got != 0 {
		t.Fatalf("truncated stream booked cache miss: %d", got)
	}
}

func TestOpenAIReasoningReplayedWithinToolCallLoop(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_REASONING_STRATEGY", "")
	t.Setenv("FORGE_REASONING_REPLAY", "")
	var mu sync.Mutex
	var bodies []map[string]any
	var posts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		bodies = append(bodies, body)
		posts++
		n := posts
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"think-1\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Calling read_file.\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"main.go\\\"}\"}}]}}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"final\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cfg := Config{Provider: "deepseek", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "deepseek-reasoner"}
	p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("first Stream: %v", err)
	}
	if content, _ := drainChunks(t, ch); content != "Calling read_file." {
		t.Fatalf("first content = %q", content)
	}
	resp, err := p.CallTools(context.Background(), &synth.ToolCallRequest{Messages: testMessages(), Tools: testTools()})
	if err != nil || len(resp.ToolCalls) != 1 {
		t.Fatalf("CallTools: resp=%+v err=%v", resp, err)
	}

	msgs := []synth.ChatMessage{
		{Role: "system", Content: "you are forge"},
		{Role: "user", Content: "read main.go"},
		{Role: "assistant", Content: resp.Content, ToolCalls: resp.ToolCalls},
		{Role: "tool", ToolCallID: "call_1", Content: "package main"},
	}
	ch2, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: msgs})
	if err != nil {
		t.Fatalf("second Stream: %v", err)
	}
	if content, _ := drainChunks(t, ch2); content != "final" {
		t.Fatalf("second content = %q", content)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2", len(bodies))
	}
	firstMsgs := bodies[0]["messages"].([]any)
	if _, ok := firstMsgs[0].(map[string]any)["reasoning_content"]; ok {
		t.Fatal("system message unexpectedly carried reasoning_content")
	}
	secondMsgs := bodies[1]["messages"].([]any)
	assistant := secondMsgs[2].(map[string]any)
	if got, _ := assistant["reasoning_content"].(string); got != "think-1" {
		t.Fatalf("assistant reasoning_content = %q, want %q", got, "think-1")
	}
	if got, _ := assistant["content"].(string); got != "Calling read_file." {
		t.Fatalf("assistant content = %q", got)
	}
}

func TestOpenAIReasoningReplayStrategyAndNewUserTurn(t *testing.T) {
	t.Setenv("FORGE_REASONING_STRATEGY", "")
	t.Setenv("FORGE_REASONING_REPLAY", "")
	calls := []synth.FunctionCall{{ID: "call_1", Name: "read_file", Arguments: `{"path":"main.go"}`}}
	fp := assistantReasoningFingerprint("Calling read_file.", calls)
	msgs := []synth.ChatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "read main.go"},
		{Role: "assistant", Content: "Calling read_file.", ToolCalls: calls},
		{Role: "tool", ToolCallID: "call_1", Content: "package main"},
	}
	assistantMsg := func(t *testing.T, wire []map[string]any) map[string]any {
		t.Helper()
		for _, m := range wire {
			if m["role"] == "assistant" {
				return m
			}
		}
		t.Fatal("assistant message missing")
		return nil
	}

	// auto (default) replays for DeepSeek-style thinking targets.
	pDeep := newToolStreamProvider(&stubProvider{}, Config{Provider: "deepseek", Model: "deepseek-reasoner"}).(*toolStreamProvider)
	pDeep.p15Reasoning.store(fp, "think-1")
	if got, _ := assistantMsg(t, pDeep.openAIWireMessages(msgs))["reasoning_content"].(string); got != "think-1" {
		t.Fatalf("deepseek auto replay reasoning_content = %q", got)
	}
	// A new user turn resets the interleaved loop: reasoning_content must not be
	// sent back after the next user message (DeepSeek returns 400 otherwise).
	nextTurn := append(append([]synth.ChatMessage(nil), msgs...), synth.ChatMessage{Role: "user", Content: "next question"})
	if _, ok := assistantMsg(t, pDeep.openAIWireMessages(nextTurn))["reasoning_content"]; ok {
		t.Fatal("reasoning_content must not be replayed after a new user turn")
	}

	// auto does not replay for plain OpenAI models.
	pOpen := newToolStreamProvider(&stubProvider{}, Config{Provider: "openai", Model: "gpt-4o-mini"}).(*toolStreamProvider)
	pOpen.p15Reasoning.store(fp, "think-1")
	if _, ok := assistantMsg(t, pOpen.openAIWireMessages(msgs))["reasoning_content"]; ok {
		t.Fatal("openai auto must not replay reasoning_content")
	}
	// interleaved forces replay for any OpenAI-compatible provider.
	t.Setenv("FORGE_REASONING_STRATEGY", "interleaved")
	if got, _ := assistantMsg(t, pOpen.openAIWireMessages(msgs))["reasoning_content"].(string); got != "think-1" {
		t.Fatalf("interleaved replay reasoning_content = %q", got)
	}
	// off disables replay entirely.
	t.Setenv("FORGE_REASONING_STRATEGY", "off")
	if _, ok := assistantMsg(t, pOpen.openAIWireMessages(msgs))["reasoning_content"]; ok {
		t.Fatal("off strategy must not replay reasoning_content")
	}
	if _, ok := assistantMsg(t, pDeep.openAIWireMessages(msgs))["reasoning_content"]; ok {
		t.Fatal("off strategy must disable deepseek replay too")
	}
}

func TestOpenAIReasoningDisabledByStrategy(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_REASONING_STRATEGY", "off")
	var requests atomic.Int32
	srv := sseServer(t, &requests, func(w http.ResponseWriter) {
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"secret thought\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2,\"total_tokens\":12,\"prompt_tokens_details\":{\"cached_tokens\":4}}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	defer srv.Close()

	cfg := Config{Provider: "deepseek", BaseURL: srv.URL + "/v1", APIKey: "sk-test", Model: "deepseek-reasoner"}
	p := newToolStreamProvider(&stubProvider{}, cfg).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())
	var thoughts []string
	p.SetReasoningHandler(func(delta string) { thoughts = append(thoughts, delta) })

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if content, _ := drainChunks(t, ch); content != "answer" {
		t.Fatalf("content = %q", content)
	}
	if len(thoughts) != 0 {
		t.Fatalf("reasoning emitted while strategy=off: %q", strings.Join(thoughts, ""))
	}
	// Cache accounting is independent of the reasoning strategy.
	if cs := p.CacheStats(); cs.CacheReadTokens != 4 {
		t.Fatalf("cache stats = %+v, want read=4", cs)
	}
}

func TestToolDefinitionsFromRegistryDeterministicOrder(t *testing.T) {
	def := func(name, desc string) map[string]any {
		return map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        name,
				"description": desc,
				"parameters":  map[string]any{"type": "object"},
			},
		}
	}
	in := []map[string]any{
		def("zeta", "z"),
		def("alpha", "a"),
		def("middle", "m"),
		def("beta", "b"),
	}
	want := []string{"alpha", "beta", "middle", "zeta"}
	first := ToolDefinitionsFromRegistry(in)
	for run := 0; run < 5; run++ {
		got := ToolDefinitionsFromRegistry(in)
		if !reflect.DeepEqual(got, first) {
			t.Fatalf("run %d returned different definitions: %+v vs %+v", run, got, first)
		}
		names := make([]string, len(got))
		for i, td := range got {
			names[i] = td.Function.Name
		}
		if !reflect.DeepEqual(names, want) {
			t.Fatalf("run %d names = %v, want %v", run, names, want)
		}
	}
	// Stable sort keeps duplicate names in their original relative order.
	dup := []map[string]any{def("same", "first"), def("aaa", "a"), def("same", "second")}
	got := ToolDefinitionsFromRegistry(dup)
	if len(got) != 3 || got[0].Function.Name != "aaa" ||
		got[1].Function.Description != "first" || got[2].Function.Description != "second" {
		t.Fatalf("stable sort violated: %+v", got)
	}
}

func TestOpenAIToolPayloadSortsDefinitions(t *testing.T) {
	defs := []synth.ToolDefinition{
		{Type: "function", Function: synth.FunctionDefinition{Name: "z_read"}},
		{Type: "function", Function: synth.FunctionDefinition{Name: "a_edit"}},
	}
	payload := openAIToolPayload(defs)
	if len(payload) != 2 {
		t.Fatalf("payload len = %d", len(payload))
	}
	first := payload[0]["function"].(map[string]any)["name"]
	second := payload[1]["function"].(map[string]any)["name"]
	if first != "a_edit" || second != "z_read" {
		t.Fatalf("tool payload order = %v, %v; want a_edit, z_read", first, second)
	}
	if defs[0].Function.Name != "z_read" {
		t.Fatal("openAIToolPayload must not mutate caller slice")
	}
}

func TestOpenAIPromptCacheKey(t *testing.T) {
	t.Setenv("FORGE_PROMPT_CACHE_KEY", "")
	pOpen := newToolStreamProvider(&stubProvider{}, Config{Provider: "openai", Model: "gpt-5", Cwd: "/repo"}).(*toolStreamProvider)
	pAzure := newToolStreamProvider(&stubProvider{}, Config{Provider: "azure", Model: "gpt-5", Cwd: "/repo"}).(*toolStreamProvider)
	pDeep := newToolStreamProvider(&stubProvider{}, Config{Provider: "deepseek", Model: "deepseek-chat", Cwd: "/repo"}).(*toolStreamProvider)
	pOllama := newToolStreamProvider(&stubProvider{}, Config{Provider: "ollama", Model: "qwen2.5", Cwd: "/repo"}).(*toolStreamProvider)

	req := &synth.CompletionRequest{Messages: testMessages()}
	openKey, _ := pOpen.openAIPayload(context.Background(), req, nil)["prompt_cache_key"].(string)
	openKey2, _ := pOpen.openAIPayload(context.Background(), req, nil)["prompt_cache_key"].(string)
	if !strings.HasPrefix(openKey, "forge-") || openKey != openKey2 {
		t.Fatalf("openai prompt_cache_key = %q / %q, want deterministic forge-*", openKey, openKey2)
	}
	azureKey, _ := pAzure.openAIPayload(context.Background(), req, nil)["prompt_cache_key"].(string)
	if !strings.HasPrefix(azureKey, "forge-") || azureKey == openKey {
		t.Fatalf("azure prompt_cache_key = %q, want distinct forge-*", azureKey)
	}
	if _, ok := pDeep.openAIPayload(context.Background(), req, nil)["prompt_cache_key"]; ok {
		t.Fatal("deepseek must not receive prompt_cache_key by default")
	}
	if _, ok := pOllama.openAIPayload(context.Background(), req, nil)["prompt_cache_key"]; ok {
		t.Fatal("ollama must not receive prompt_cache_key by default")
	}

	t.Setenv("FORGE_PROMPT_CACHE_KEY", "off")
	if _, ok := pOpen.openAIPayload(context.Background(), req, nil)["prompt_cache_key"]; ok {
		t.Fatal("FORGE_PROMPT_CACHE_KEY=off must suppress prompt_cache_key")
	}
	t.Setenv("FORGE_PROMPT_CACHE_KEY", "custom-key-42")
	if got, _ := pDeep.openAIPayload(context.Background(), req, nil)["prompt_cache_key"].(string); got != "custom-key-42" {
		t.Fatalf("custom override = %q, want custom-key-42", got)
	}
}
