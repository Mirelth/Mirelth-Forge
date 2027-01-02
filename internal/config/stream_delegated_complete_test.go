package config

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// newDelegatedTestProvider wraps a real Synth provider the same way
// BuildProvider does: the Resilient wrapper serves the public interface and
// streamSource points at the raw provider so Forge's retry budget is spent
// once.
func newDelegatedTestProvider(t *testing.T, provider string, base synth.Provider, srvURL, apiKey, model string) *toolStreamProvider {
	t.Helper()
	rp, err := synth.NewResilientProvider(base, synth.DefaultResilientConfig())
	if err != nil {
		t.Fatalf("NewResilientProvider: %v", err)
	}
	p := newToolStreamProvider(rp, Config{
		Provider: provider, BaseURL: srvURL, APIKey: apiKey, Model: model,
	}).(*toolStreamProvider)
	p.streamSource = base
	return p
}

func TestDelegatedGeminiRealProviderRetriesTruncatedResponse(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	var attempts atomic.Int32
	var sawStreamPath atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if strings.Contains(r.URL.Path, "streamGenerateContent") {
			sawStreamPath.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			// Truncated JSON response: Complete must fail to parse and retry.
			_, _ = io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"partial`)
			return
		}
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"recovered"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5}}`)
	}))
	defer srv.Close()

	base, err := synth.NewGeminiProvider(synth.Config{APIKey: "gk", BaseURL: srv.URL, Model: "gemini-test"})
	if err != nil {
		t.Fatalf("NewGeminiProvider: %v", err)
	}
	p := newDelegatedTestProvider(t, "gemini", base, srv.URL, "gk", "gemini-test")
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Model: "gemini-test", Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, usage := drainChunks(t, ch)
	if content != "recovered" {
		t.Fatalf("content = %q, want recovered", content)
	}
	if usage == nil || usage.PromptTokens != 3 || usage.CompletionTokens != 2 || usage.TotalTokens != 5 {
		t.Fatalf("usage = %+v, want prompt=3 completion=2 total=5", usage)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
	if sawStreamPath.Load() {
		t.Fatal("delegated Gemini path must not call streamGenerateContent")
	}
}

func TestDelegatedCohereRealProviderRetriesTruncatedResponse(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	var attempts atomic.Int32
	var sawStreaming atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), `"stream":true`) {
			sawStreaming.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_, _ = io.WriteString(w, `{"message":{"content":[{"text":"partial`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"resp_1","message":{"role":"assistant","content":[{"type":"text","text":"recovered"}]},"usage":{"tokens":{"input_tokens":3,"output_tokens":2}},"finish_reason":"COMPLETE"}`)
	}))
	defer srv.Close()

	base, err := synth.NewCohereProvider(synth.Config{APIKey: "ck", BaseURL: srv.URL, Model: "command-r-plus"})
	if err != nil {
		t.Fatalf("NewCohereProvider: %v", err)
	}
	p := newDelegatedTestProvider(t, "cohere", base, srv.URL, "ck", "command-r-plus")
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Model: "command-r-plus", Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, usage := drainChunks(t, ch)
	if content != "recovered" {
		t.Fatalf("content = %q, want recovered", content)
	}
	if usage == nil || usage.PromptTokens != 3 || usage.CompletionTokens != 2 || usage.TotalTokens != 5 {
		t.Fatalf("usage = %+v, want prompt=3 completion=2 total=5", usage)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
	if sawStreaming.Load() {
		t.Fatal("delegated Cohere path must use the non-streaming Complete request")
	}
}

func TestDelegatedOllamaRealProviderRetriesTruncatedResponse(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	var attempts atomic.Int32
	var sawStreaming atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), `"stream":true`) {
			sawStreaming.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_, _ = io.WriteString(w, `{"message":{"content":"partial`)
			return
		}
		_, _ = io.WriteString(w, `{"model":"llama3","message":{"role":"assistant","content":"recovered"},"done":true,"prompt_eval_count":3,"eval_count":2}`)
	}))
	defer srv.Close()

	base, err := synth.NewOllamaProvider(synth.Config{BaseURL: srv.URL, Model: "llama3"})
	if err != nil {
		t.Fatalf("NewOllamaProvider: %v", err)
	}
	p := newDelegatedTestProvider(t, "ollama", base, srv.URL, "", "llama3")
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Model: "llama3", Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, usage := drainChunks(t, ch)
	if content != "recovered" {
		t.Fatalf("content = %q, want recovered", content)
	}
	if usage == nil || usage.PromptTokens != 3 || usage.CompletionTokens != 2 || usage.TotalTokens != 5 {
		t.Fatalf("usage = %+v, want prompt=3 completion=2 total=5", usage)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
	if sawStreaming.Load() {
		t.Fatal("delegated Ollama path must use the non-streaming Complete request")
	}
}

func TestDelegatedCompletePermanentErrorNotRetried(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "4")
	base := &stubProvider{completeErr: errors.New("HTTP 401: unauthorized api key")}
	p := newToolStreamProvider(base, Config{Provider: "gemini", Model: "m"}).(*toolStreamProvider)
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	streamErr := drainError(t, ch)
	if !strings.Contains(streamErr, "401") {
		t.Fatalf("stream error = %q, want 401", streamErr)
	}
	if base.completeHits.Load() != 1 {
		t.Fatalf("Complete attempts = %d, want 1", base.completeHits.Load())
	}
	if base.callToolsHits.Load() != 0 {
		t.Fatalf("CallTools hits = %d, want 0", base.callToolsHits.Load())
	}
}

func TestDelegatedCompleteWithToolsDisabledDoesNotCache(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "0")
	base := &stubProvider{completeResp: &synth.CompletionResponse{
		Content: "legacy stream",
		Usage:   synth.Usage{PromptTokens: 4, CompletionTokens: 2, TotalTokens: 6},
	}}
	p := newToolStreamProvider(base, Config{Provider: "gemini", Model: "m"}).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, usage := drainChunks(t, ch)
	if content != "legacy stream" {
		t.Fatalf("content = %q, want legacy stream", content)
	}
	if usage == nil || usage.TotalTokens != 6 {
		t.Fatalf("usage = %+v, want total 6", usage)
	}
	if base.completeHits.Load() != 1 || base.streamCalls.Load() != 0 {
		t.Fatalf("complete=%d stream=%d, want 1/0", base.completeHits.Load(), base.streamCalls.Load())
	}
	if base.callToolsHits.Load() != 0 {
		t.Fatalf("CallTools hits during Stream = %d, want 0", base.callToolsHits.Load())
	}
	// The legacy workflow issues CallTools itself; it must not be served from a
	// stale cache populated by the delegated Complete replay.
	if _, err := p.CallTools(context.Background(), &synth.ToolCallRequest{
		Messages: testMessages(), Tools: testTools(),
	}); err != nil {
		t.Fatalf("CallTools: %v", err)
	}
	if base.callToolsHits.Load() != 1 {
		t.Fatalf("CallTools hits = %d, want 1", base.callToolsHits.Load())
	}
}

func TestStreamWithRetrySharedBudgetNeverExceedsRetries(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "3")
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n == 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeOpenAIFrame(w, "partial-")
		// EOF without [DONE]: truncated stream on both 1 and 3.
	}))
	defer srv.Close()
	p := newToolStreamProvider(&stubProvider{}, Config{
		Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "k", Model: "m",
	}).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	streamErr := drainError(t, ch)
	if !strings.Contains(streamErr, "truncated") {
		t.Fatalf("stream error = %q, want truncation error", streamErr)
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("provider requests = %d, want 3 (shared FORGE_STREAM_RETRIES budget)", got)
	}
}

func TestStreamWithRetrySharedBudgetCarriesToNextPhase(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "4")
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		switch n {
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			w.Header().Set("Content-Type", "text/event-stream")
			writeOpenAIFrame(w, "partial-")
		default:
			w.Header().Set("Content-Type", "text/event-stream")
			writeOpenAIFrame(w, "recovered")
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer srv.Close()
	p := newToolStreamProvider(&stubProvider{}, Config{
		Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "k", Model: "m",
	}).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, _ := drainChunks(t, ch)
	if content != "recovered" {
		t.Fatalf("content = %q, want recovered", content)
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("provider requests = %d, want 3", got)
	}
}

func TestStreamOptionsFallbackRespectsSharedBudget(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "1")
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"unknown field stream_options"}}`)
	}))
	defer srv.Close()
	p := newToolStreamProvider(&stubProvider{}, Config{
		Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "k", Model: "m",
	}).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	streamErr := drainError(t, ch)
	if !strings.Contains(streamErr, "400") {
		t.Fatalf("stream error = %q, want HTTP 400", streamErr)
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("provider requests = %d, want 1 (shared FORGE_STREAM_RETRIES budget)", got)
	}
}
