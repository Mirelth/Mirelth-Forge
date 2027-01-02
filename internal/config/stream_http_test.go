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
	"time"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// recordingSSE returns a provider bound to a scripted SSE endpoint.
func recordingSSE(t *testing.T, handler func(w http.ResponseWriter, attempt int)) (*toolStreamProvider, *atomic.Int32) {
	t.Helper()
	return recordingSSEWithBase(t, &stubProvider{}, handler)
}

func recordingSSEWithBase(t *testing.T, base *stubProvider, handler func(w http.ResponseWriter, attempt int)) (*toolStreamProvider, *atomic.Int32) {
	t.Helper()
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(attempts.Add(1))
		handler(w, n)
	}))
	t.Cleanup(srv.Close)
	p := newToolStreamProvider(base, Config{
		Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "k", Model: "m",
	}).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())
	return p, &attempts
}

func recordingAnthropicSSEWithBase(t *testing.T, base *stubProvider, handler func(w http.ResponseWriter, attempt int)) (*toolStreamProvider, *atomic.Int32) {
	t.Helper()
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(attempts.Add(1))
		handler(w, n)
	}))
	t.Cleanup(srv.Close)
	p := newToolStreamProvider(base, Config{
		Provider: "anthropic", BaseURL: srv.URL, APIKey: "sk-ant", Model: "claude-test",
	}).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())
	return p, &attempts
}

func writeOpenAIFrame(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"` + text + `"}}]}` + "\n\n"))
}

func TestStreamRetries429ThenSucceeds(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "3")
	p, attempts := recordingSSE(t, func(w http.ResponseWriter, n int) {
		if n == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"slow down"}}`))
			return
		}
		writeOpenAIFrame(w, "hello")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	})

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var got strings.Builder
	for c := range ch {
		if c.Error != "" {
			t.Fatalf("stream error: %s", c.Error)
		}
		got.WriteString(c.Content)
	}
	if got.String() != "hello" {
		t.Fatalf("content = %q", got.String())
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
}

func TestStreamFailsFastOnQuota429AndLongRetryAfter(t *testing.T) {
	cases := []struct {
		name       string
		retryAfter string
		body       string
	}{
		{
			name: "weekly_credit_limit",
			body: `{"error":{"type":"rate_limit_error","message":"You've used 100% of your 7-day allowance (weekly_credit_limit)"}}`,
		},
		{
			name:       "long_retry_after",
			retryAfter: "279108",
			body:       `{"error":{"message":"slow down"}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FORGE_STREAM_TOOLS", "")
			t.Setenv("FORGE_STREAM_RETRIES", "3")
			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				attempts.Add(1)
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			_, err := doStreamRequest(context.Background(), func() (*http.Request, error) {
				return http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, nil)
			}, newStreamBudget(3))
			if err == nil {
				t.Fatal("expected HTTP 429 error")
			}
			if attempts.Load() != 1 {
				t.Fatalf("attempts = %d, want 1 (fail fast without retry/sleep)", attempts.Load())
			}
			if streamErrorFallbackAllowed(err) {
				t.Fatalf("expected non-streaming fallback disallowed for %v", err)
			}
		})
	}
}

func TestStreamRetryExhaustedReturnsError(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	p, attempts := recordingSSE(t, func(w http.ResponseWriter, n int) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	streamErr := drainError(t, ch)
	if !strings.Contains(streamErr, "503") {
		t.Fatalf("stream error = %q, want HTTP 503", streamErr)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
}

func TestEmptyStreamIsErrorAfterRetries(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	p, attempts := recordingSSE(t, func(w http.ResponseWriter, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
	})
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	streamErr := drainError(t, ch)
	if !strings.Contains(streamErr, "without content") {
		t.Fatalf("stream error = %q", streamErr)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
}

func TestTruncatedStreamWithContentErrors(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "1")
	p, _ := recordingSSE(t, func(w http.ResponseWriter, n int) {
		writeOpenAIFrame(w, "partial")
	})
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var streamErr string
	for c := range ch {
		if c.Error != "" {
			streamErr = c.Error
		}
	}
	if !strings.Contains(streamErr, "truncated") {
		t.Fatalf("streamErr = %q, want truncation error", streamErr)
	}
}

func TestStreamRequestsUsageAndAcceptsRejectionFallback(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	// The compatibility retry without stream_options consumes the shared
	// FORGE_STREAM_RETRIES budget, so two attempts must fit in the budget.
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	p, attempts := recordingSSE(t, func(w http.ResponseWriter, n int) {
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"unknown field stream_options"}}`))
			return
		}
		writeOpenAIFrame(w, "ok")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	})
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var got strings.Builder
	for c := range ch {
		if c.Error != "" {
			t.Fatalf("stream error: %s", c.Error)
		}
		got.WriteString(c.Content)
	}
	if got.String() != "ok" {
		t.Fatalf("content = %q", got.String())
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2 (stream_options fallback)", attempts.Load())
	}
}

func TestIdleStreamTimesOut(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	// Even with a full retry budget the idle timeout must not be retried; a
	// second attempt would just wait through another watchdog window.
	t.Setenv("FORGE_STREAM_RETRIES", "3")
	t.Setenv("FORGE_STREAM_IDLE_TIMEOUT", "1")
	done := make(chan struct{})
	p, attempts := recordingSSE(t, func(w http.ResponseWriter, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	})
	start := time.Now()
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var streamErr string
	for c := range ch {
		if c.Error != "" {
			streamErr = c.Error
		}
	}
	close(done)
	elapsed := time.Since(start)
	if streamErr == "" {
		t.Fatalf("idle stream should surface a read error, elapsed=%s", elapsed)
	}
	if !strings.Contains(streamErr, "idle timeout") {
		t.Fatalf("stream error = %q, want an idle timeout", streamErr)
	}
	// The idle timeout is not retried: it must not look like an empty or
	// truncated stream and trigger another attempt with its own backoff and
	// watchdog window. The non-streaming fallback may still run (the stub base
	// returns no content here, so the error text keeps the idle timeout cause).
	if got := attempts.Load(); got != 1 {
		t.Fatalf("attempts = %d, want 1", got)
	}
	if elapsed > 2500*time.Millisecond {
		t.Fatalf("idle watchdog too slow: %s", elapsed)
	}
}

func TestIdleTimeoutFallsBackToNonStreamingWithoutRetry(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "3")
	t.Setenv("FORGE_STREAM_IDLE_TIMEOUT", "1")
	done := make(chan struct{})
	base := &stubProvider{tools: &synth.ToolCallResponse{
		Content: "idle fallback",
		Usage:   synth.Usage{PromptTokens: 3, CompletionTokens: 2, TotalTokens: 5},
	}}
	p, attempts := recordingSSEWithBase(t, base, func(w http.ResponseWriter, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	})
	defer close(done)
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, usage := drainChunks(t, ch)
	if content != "idle fallback" {
		t.Fatalf("content = %q, want idle fallback", content)
	}
	if usage == nil || usage.TotalTokens != 5 {
		t.Fatalf("usage = %+v, want total 5", usage)
	}
	if attempts.Load() != 1 {
		t.Fatalf("attempts = %d, want 1 (idle timeout must not be retried)", attempts.Load())
	}
	if base.callToolsHits.Load() != 1 {
		t.Fatalf("CallTools hits = %d, want 1", base.callToolsHits.Load())
	}
}

// stalledBody models a provider connection whose read stays parked: Close
// returns without unblocking Read, the way a half-open gateway can keep a
// transport read waiting after the watchdog closes the body.
type stalledBody struct {
	started chan struct{}
	release chan struct{}
	closes  atomic.Int32
}

func newStalledBody() *stalledBody {
	return &stalledBody{started: make(chan struct{}, 1), release: make(chan struct{})}
}

func (b *stalledBody) Read([]byte) (int, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	<-b.release
	return 0, io.EOF
}

func (b *stalledBody) Close() error {
	b.closes.Add(1)
	return nil
}

func TestIdleBodyReadTimesOutWithBlockedPeer(t *testing.T) {
	body := newStalledBody()
	ib := newIdleBody(body, 50*time.Millisecond)
	defer ib.Close()
	defer close(body.release)

	done := make(chan error, 1)
	go func() {
		_, err := ib.Read(make([]byte, 64))
		done <- err
	}()
	select {
	case <-body.started:
	case <-time.After(2 * time.Second):
		t.Fatal("read did not start")
	}
	select {
	case err := <-done:
		if !errors.Is(err, errStreamIdle) {
			t.Fatalf("Read error = %v, want errStreamIdle", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Read stayed blocked after the idle timeout")
	}
}

func TestIdleBodyCancelUnblocksAttempt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	body := newStalledBody()
	ib := newIdleBody(&cancelBody{ReadCloser: body, cancel: cancel}, 50*time.Millisecond)
	defer ib.Close()
	defer close(body.release)

	done := make(chan error, 1)
	go func() {
		_, err := ib.Read(make([]byte, 64))
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, errStreamIdle) {
			t.Fatalf("Read error = %v, want errStreamIdle", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Read stayed blocked after the idle timeout")
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("idle timeout did not cancel the request context")
	}
}

func TestIdleBodyProgressKeepsStreamAlive(t *testing.T) {
	pr, pw := io.Pipe()
	ib := newIdleBody(pr, 3*time.Second)
	defer ib.Close()

	go func() {
		for i := 0; i < 5; i++ {
			_, _ = pw.Write([]byte("x"))
			time.Sleep(20 * time.Millisecond)
		}
		_ = pw.Close()
	}()

	var got strings.Builder
	buf := make([]byte, 8)
	for {
		n, err := ib.Read(buf)
		got.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
	}
	if got.String() != "xxxxx" {
		t.Fatalf("content = %q, want xxxxx", got.String())
	}
}

func TestIdleBodyCloseIsTerminalAndReleasesBody(t *testing.T) {
	body := newStalledBody()
	ib := newIdleBody(body, time.Hour)
	if err := ib.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := ib.Read(make([]byte, 4)); err == nil {
		t.Fatal("Read after Close should fail")
	}
	if got := body.closes.Load(); got != 1 {
		t.Fatalf("underlying body closed %d times, want 1", got)
	}
}

func drainError(t *testing.T, ch <-chan synth.Chunk) string {
	t.Helper()
	var streamErr string
	for c := range ch {
		if c.Error != "" {
			streamErr = c.Error
		}
	}
	if streamErr == "" {
		t.Fatal("expected an error chunk, got none")
	}
	return streamErr
}

func TestAzureStreamUsesApiKeyHeader(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "1")
	var gotAuth, gotKey, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotKey, gotPath = r.Header.Get("Authorization"), r.Header.Get("api-key"), r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"azure ok\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()
	p := newToolStreamProvider(&stubProvider{}, Config{
		Provider: "azure", BaseURL: srv.URL + "/openai/deployments/dep", APIKey: "azkey", Model: "dep",
	}).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	for c := range ch {
		if c.Error != "" {
			t.Fatalf("stream error: %s", c.Error)
		}
		got.WriteString(c.Content)
	}
	if got.String() != "azure ok" {
		t.Fatalf("content = %q", got.String())
	}
	if gotKey != "azkey" || gotAuth != "" {
		t.Fatalf("api-key=%q authorization=%q", gotKey, gotAuth)
	}
	if gotPath != "/openai/deployments/dep/chat/completions" {
		t.Fatalf("path = %q", gotPath)
	}
}

func TestVertexStreamParsesFunctionCalls(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "1")
	var gotKey, gotQuery, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("x-goog-api-key")
		gotQuery = r.URL.RawQuery
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Let me "}]}}]}` + "\n\n"))
		_, _ = w.Write([]byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"check."},{"functionCall":{"name":"read_file","args":{"path":"a.txt"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}}` + "\n\n"))
	}))
	defer srv.Close()
	p := newToolStreamProvider(&stubProvider{}, Config{
		Provider: "vertex", BaseURL: srv.URL + "/models/gemini-test", APIKey: "gk", Model: "gemini-test",
	}).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatal(err)
	}
	var content strings.Builder
	var usage *synth.Usage
	for c := range ch {
		if c.Error != "" {
			t.Fatalf("stream error: %s", c.Error)
		}
		content.WriteString(c.Content)
		if c.Usage != nil {
			u := *c.Usage
			usage = &u
		}
	}
	if content.String() != "Let me check." {
		t.Fatalf("content = %q", content.String())
	}
	if usage == nil || usage.TotalTokens != 7 {
		t.Fatalf("usage = %+v", usage)
	}
	if gotKey != "gk" || strings.Contains(gotQuery, "key=") || !strings.Contains(gotQuery, "alt=sse") {
		t.Fatalf("header key=%q query=%q", gotKey, gotQuery)
	}
	if !strings.HasSuffix(gotPath, ":streamGenerateContent") {
		t.Fatalf("path = %q", gotPath)
	}
	resp, err := p.CallTools(context.Background(), &synth.ToolCallRequest{Messages: testMessages(), Tools: testTools()})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "read_file" {
		t.Fatalf("tool calls = %+v", resp.ToolCalls)
	}
}

func TestStreamInBandErrorRetriesWithoutDuplicatingPartialContent(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "3")
	p, attempts := recordingSSE(t, func(w http.ResponseWriter, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"partial-"}}]}` + "\n\n"))
			_, _ = w.Write([]byte(`data: {"error":{"message":"upstream stream reset","type":"server_error"}}` + "\n\n"))
			return
		}
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"complete"}}]}` + "\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	})

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var got strings.Builder
	for c := range ch {
		if c.Error != "" {
			t.Fatalf("stream error: %s", c.Error)
		}
		got.WriteString(c.Content)
	}
	if got.String() != "complete" {
		t.Fatalf("content = %q, want the retried turn without duplicated partial output", got.String())
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
}

func TestTruncatedStreamRetriesThenSucceeds(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "3")
	p, attempts := recordingSSE(t, func(w http.ResponseWriter, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			writeOpenAIFrame(w, "broken-")
			return
		}
		writeOpenAIFrame(w, "recovered")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	})

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var got strings.Builder
	for c := range ch {
		if c.Error != "" {
			t.Fatalf("stream error: %s", c.Error)
		}
		got.WriteString(c.Content)
	}
	if got.String() != "recovered" {
		t.Fatalf("content = %q, want recovered", got.String())
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
}

func TestConnectionResetMidStreamRetriesThenSucceeds(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "3")
	p, attempts := recordingSSE(t, func(w http.ResponseWriter, n int) {
		if n == 1 {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Errorf("response writer does not support hijacking")
				return
			}
			conn, bufrw, err := hj.Hijack()
			if err != nil {
				t.Errorf("Hijack: %v", err)
				return
			}
			body := `data: {"choices":[{"delta":{"content":"cut"}}]}` + "\n\n"
			// Declare more bytes than are sent, then drop the connection so the
			// client observes an unexpected EOF while reading the stream.
			_, _ = bufrw.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nContent-Length: 4096\r\n\r\n" + body)
			_ = bufrw.Flush()
			_ = conn.Close()
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeOpenAIFrame(w, "reconnected")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	})

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var got strings.Builder
	for c := range ch {
		if c.Error != "" {
			t.Fatalf("stream error: %s", c.Error)
		}
		got.WriteString(c.Content)
	}
	if got.String() != "reconnected" {
		t.Fatalf("content = %q, want reconnected", got.String())
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
}

func TestAnthropicMidStreamErrorRetriesCleanly(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	p, attempts := recordingAnthropicSSEWithBase(t, &stubProvider{}, func(w http.ResponseWriter, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			_, _ = w.Write([]byte("data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":5}}}\n\n"))
			_, _ = w.Write([]byte("data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n"))
			_, _ = w.Write([]byte("data: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n"))
			return
		}
		_, _ = w.Write([]byte("data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":7}}}\n\n"))
		_, _ = w.Write([]byte("data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"full\"}}\n\n"))
		_, _ = w.Write([]byte("data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":4}}\n\n"))
		_, _ = w.Write([]byte("data: {\"type\":\"message_stop\"}\n\n"))
	})

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var got strings.Builder
	var usage *synth.Usage
	for c := range ch {
		if c.Error != "" {
			t.Fatalf("stream error: %s", c.Error)
		}
		got.WriteString(c.Content)
		if c.Usage != nil {
			u := *c.Usage
			usage = &u
		}
	}
	if got.String() != "full" {
		t.Fatalf("content = %q, want full", got.String())
	}
	if usage == nil || usage.PromptTokens != 7 || usage.CompletionTokens != 4 {
		t.Fatalf("usage = %+v", usage)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
}

func TestStreamFallsBackToCallToolsAfterRetriesExhausted(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	base := &stubProvider{tools: &synth.ToolCallResponse{
		Content:   "fallback answer",
		ToolCalls: []synth.FunctionCall{{ID: "call_fb", Name: "read_file", Arguments: `{"path":"x.go"}`}},
		Usage:     synth.Usage{PromptTokens: 10, CompletionTokens: 4, TotalTokens: 14},
	}}
	p, attempts := recordingSSEWithBase(t, base, func(w http.ResponseWriter, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			writeOpenAIFrame(w, "partial")
			return
		}
		_, _ = w.Write([]byte(`data: {"error":{"message":"temporary backend failure","type":"server_error"}}` + "\n\n"))
	})

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var got strings.Builder
	var usage *synth.Usage
	for c := range ch {
		if c.Error != "" {
			t.Fatalf("stream error: %s", c.Error)
		}
		got.WriteString(c.Content)
		if c.Usage != nil {
			u := *c.Usage
			usage = &u
		}
	}
	if got.String() != "fallback answer" {
		t.Fatalf("content = %q, want fallback answer", got.String())
	}
	if usage == nil || usage.TotalTokens != 14 {
		t.Fatalf("usage = %+v, want total 14", usage)
	}
	if attempts.Load() != 2 {
		t.Fatalf("stream attempts = %d, want 2", attempts.Load())
	}
	if base.callToolsHits.Load() != 1 {
		t.Fatalf("fallback CallTools hits = %d, want 1", base.callToolsHits.Load())
	}

	resp, err := p.CallTools(context.Background(), &synth.ToolCallRequest{Messages: testMessages(), Tools: testTools()})
	if err != nil {
		t.Fatalf("CallTools: %v", err)
	}
	if resp.Content != "fallback answer" || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "call_fb" {
		t.Fatalf("cached fallback response = %+v", resp)
	}
	if resp.Usage.TotalTokens != 0 {
		t.Fatalf("cached fallback usage must be zero, got %+v", resp.Usage)
	}
	if base.callToolsHits.Load() != 1 {
		t.Fatalf("CallTools delegated again after fallback: hits = %d", base.callToolsHits.Load())
	}
}

func TestStream5xxExhaustionFallsBackToNonStreaming(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	base := &stubProvider{tools: &synth.ToolCallResponse{
		Content: "recovered via calltools",
		Usage:   synth.Usage{PromptTokens: 3, CompletionTokens: 2, TotalTokens: 5},
	}}
	p, attempts := recordingSSEWithBase(t, base, func(w http.ResponseWriter, n int) {
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"upstream unavailable"}}`))
	})

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var got strings.Builder
	for c := range ch {
		if c.Error != "" {
			t.Fatalf("stream error: %s", c.Error)
		}
		got.WriteString(c.Content)
	}
	if got.String() != "recovered via calltools" {
		t.Fatalf("content = %q", got.String())
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
	if base.callToolsHits.Load() != 1 {
		t.Fatalf("fallback CallTools hits = %d, want 1", base.callToolsHits.Load())
	}
}

func TestPermanentStatusErrorNotRetriedOrFallenBack(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "4")
	base := &stubProvider{tools: &synth.ToolCallResponse{Content: "should not be used"}}
	p, attempts := recordingSSEWithBase(t, base, func(w http.ResponseWriter, n int) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
	})

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	streamErr := drainError(t, ch)
	if !strings.Contains(streamErr, "401") {
		t.Fatalf("stream error = %q, want HTTP 401", streamErr)
	}
	if attempts.Load() != 1 {
		t.Fatalf("attempts = %d, want 1 (permanent error must not retry)", attempts.Load())
	}
	if base.callToolsHits.Load() != 0 {
		t.Fatalf("fallback CallTools hits = %d, want 0 for a permanent error", base.callToolsHits.Load())
	}
}

func TestPermanentInBandErrorNotRetriedOrFallenBack(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "4")
	base := &stubProvider{tools: &synth.ToolCallResponse{Content: "should not be used"}}
	p, attempts := recordingSSEWithBase(t, base, func(w http.ResponseWriter, n int) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"error":{"type":"invalid_request_error","code":"invalid_request_error","message":"bad tool schema"}}` + "\n\n"))
	})

	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	streamErr := drainError(t, ch)
	if !strings.Contains(streamErr, "bad tool schema") {
		t.Fatalf("stream error = %q", streamErr)
	}
	if attempts.Load() != 1 {
		t.Fatalf("attempts = %d, want 1 (permanent in-band error must not retry)", attempts.Load())
	}
	if base.callToolsHits.Load() != 0 {
		t.Fatalf("fallback CallTools hits = %d, want 0 for a permanent error", base.callToolsHits.Load())
	}
}

func TestDelegatedStreamRetriesMidStreamError(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	base := &stubProvider{streamResults: [][]synth.Chunk{
		{{Content: "partial-"}, {Error: "provider stream read failed: connection reset by peer"}},
		{{Content: "recovered", Done: true}},
	}}
	p := newToolStreamProvider(base, Config{Provider: "mock", Model: "m"}).(*toolStreamProvider)
	// No tool definitions advertised: Stream delegates to the wrapped provider.
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, _ := drainChunks(t, ch)
	if content != "recovered" {
		t.Fatalf("content = %q, want recovered", content)
	}
	if base.streamCalls.Load() != 2 {
		t.Fatalf("stream calls = %d, want 2", base.streamCalls.Load())
	}
}

func TestDelegatedStreamFallsBackToComplete(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	base := &stubProvider{
		streamErr: errors.New("connection refused"),
		completeResp: &synth.CompletionResponse{
			Content: "complete fallback",
			Usage:   synth.Usage{PromptTokens: 7, CompletionTokens: 3, TotalTokens: 10},
		},
	}
	p := newToolStreamProvider(base, Config{Provider: "mock", Model: "m"}).(*toolStreamProvider)
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, usage := drainChunks(t, ch)
	if content != "complete fallback" {
		t.Fatalf("content = %q, want complete fallback", content)
	}
	if usage == nil || usage.TotalTokens != 10 {
		t.Fatalf("usage = %+v, want total 10", usage)
	}
	if base.completeHits.Load() != 1 {
		t.Fatalf("Complete hits = %d, want 1", base.completeHits.Load())
	}
	if base.streamCalls.Load() != 2 {
		t.Fatalf("stream calls = %d, want 2 (open errors use FORGE_STREAM_RETRIES)", base.streamCalls.Load())
	}
}

func TestDelegatedTruncatedStreamRetriesThenSucceeds(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	base := &stubProvider{streamResults: [][]synth.Chunk{
		{{Content: "partial-"}}, // channel closes without a Done chunk
		{{Content: "recovered", Done: true}},
	}}
	p := newToolStreamProvider(base, Config{Provider: "mock", Model: "m"}).(*toolStreamProvider)
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, _ := drainChunks(t, ch)
	if content != "recovered" {
		t.Fatalf("content = %q, want recovered", content)
	}
	if base.streamCalls.Load() != 2 {
		t.Fatalf("stream calls = %d, want 2", base.streamCalls.Load())
	}
	if base.completeHits.Load() != 0 {
		t.Fatalf("Complete hits = %d, want 0", base.completeHits.Load())
	}
}

func TestDelegatedPermanentOpenErrorNotRetried(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "3")
	base := &stubProvider{streamErr: errors.New("HTTP 401: unauthorized api key")}
	p := newToolStreamProvider(base, Config{Provider: "mock", Model: "m"}).(*toolStreamProvider)
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	streamErr := drainError(t, ch)
	if !strings.Contains(streamErr, "401") {
		t.Fatalf("stream error = %q, want permanent 401", streamErr)
	}
	if base.streamCalls.Load() != 1 {
		t.Fatalf("stream calls = %d, want 1", base.streamCalls.Load())
	}
	if base.completeHits.Load() != 0 {
		t.Fatalf("Complete hits = %d, want 0", base.completeHits.Load())
	}
}

func TestDelegatedIdleTimeoutNotRetriedFallsBackToComplete(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "3")
	base := &stubProvider{
		streamResults: [][]synth.Chunk{
			{{Error: "provider stream read failed: provider stream idle timeout"}},
		},
		completeResp: &synth.CompletionResponse{
			Content: "idle fallback",
			Usage:   synth.Usage{PromptTokens: 2, CompletionTokens: 1, TotalTokens: 3},
		},
	}
	p := newToolStreamProvider(base, Config{Provider: "mock", Model: "m"}).(*toolStreamProvider)
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, usage := drainChunks(t, ch)
	if content != "idle fallback" {
		t.Fatalf("content = %q, want idle fallback", content)
	}
	if usage == nil || usage.TotalTokens != 3 {
		t.Fatalf("usage = %+v, want total 3", usage)
	}
	if base.streamCalls.Load() != 1 {
		t.Fatalf("stream calls = %d, want 1 (idle timeout must not be retried)", base.streamCalls.Load())
	}
	if base.completeHits.Load() != 1 {
		t.Fatalf("Complete hits = %d, want 1", base.completeHits.Load())
	}
}

func TestDelegatedResilientProviderOpenAttemptsWithinBudget(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "3")
	base := &stubProvider{completeErr: errors.New("HTTP 503: service unavailable")}
	rp, err := synth.NewResilientProvider(base, synth.DefaultResilientConfig())
	if err != nil {
		t.Fatalf("NewResilientProvider: %v", err)
	}
	p := newToolStreamProvider(rp, Config{Provider: "gemini", Model: "m"}).(*toolStreamProvider)
	p.streamSource = base
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	streamErr := drainError(t, ch)
	if !strings.Contains(streamErr, "503") {
		t.Fatalf("stream error = %q, want 503", streamErr)
	}
	if got := base.completeHits.Load(); got != 3 {
		t.Fatalf("Complete attempts = %d, want FORGE_STREAM_RETRIES (3)", got)
	}
	if base.streamCalls.Load() != 0 {
		t.Fatalf("stream calls = %d, want 0 for delegated Complete path", base.streamCalls.Load())
	}
	if base.callToolsHits.Load() != 0 {
		t.Fatalf("CallTools hits = %d, want 0", base.callToolsHits.Load())
	}
}

func TestDelegatedStreamSourceOwnsRetryBudget(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	base := &stubProvider{completeErr: errors.New("connection refused")}
	rp, err := synth.NewResilientProvider(base, synth.DefaultResilientConfig())
	if err != nil {
		t.Fatalf("NewResilientProvider: %v", err)
	}
	p := newToolStreamProvider(rp, Config{Provider: "gemini", Model: "m"}).(*toolStreamProvider)
	p.streamSource = base
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	streamErr := drainError(t, ch)
	if !strings.Contains(streamErr, "connection refused") {
		t.Fatalf("stream error = %q, want connection refused", streamErr)
	}
	if got := base.completeHits.Load(); got != 2 {
		t.Fatalf("Complete attempts = %d, want 2 (FORGE_STREAM_RETRIES budget owned once)", got)
	}
	if base.streamCalls.Load() != 0 {
		t.Fatalf("stream calls = %d, want 0", base.streamCalls.Load())
	}
}

func TestNativeAnthropicErrorTypeIncludedInDelegatedError(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "3")
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"bad field\"}}\n\n")
	}))
	defer srv.Close()
	np, err := newAnthropicProvider(synth.Config{APIKey: "sk-ant-test", BaseURL: srv.URL, Model: "claude-test"})
	if err != nil {
		t.Fatalf("newAnthropicProvider: %v", err)
	}
	p := newToolStreamProvider(np, Config{Provider: "anthropic", Model: "claude-test", BaseURL: srv.URL}).(*toolStreamProvider)
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	streamErr := drainError(t, ch)
	if !strings.Contains(streamErr, "invalid_request_error") || !strings.Contains(streamErr, "bad field") {
		t.Fatalf("stream error = %q, want type and message preserved", streamErr)
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d, want 1 (permanent error must not be retried or fallen back)", requests.Load())
	}
}

func realOpenAIDelegatedProvider(t *testing.T, srvURL string) *toolStreamProvider {
	t.Helper()
	base, err := synth.NewOpenAIProvider(synth.Config{APIKey: "sk-test", BaseURL: srvURL, Model: "gpt-test"})
	if err != nil {
		t.Fatalf("NewOpenAIProvider: %v", err)
	}
	rp, err := synth.NewResilientProvider(base, synth.DefaultResilientConfig())
	if err != nil {
		t.Fatalf("NewResilientProvider: %v", err)
	}
	p := newToolStreamProvider(rp, Config{
		Provider: "openai", BaseURL: srvURL, APIKey: "sk-test", Model: "gpt-test",
	}).(*toolStreamProvider)
	p.streamSource = base
	return p
}

// Real Synth OpenAI provider closes with Chunk{Done:true} on scanner errors and
// missing [DONE]; delegated streams must still detect the truncation and retry.
func TestDelegatedRealOpenAIProviderRetriesTruncatedStream(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	var attempts atomic.Int32
	var sawTools atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), `"tools"`) {
			sawTools.Store(true)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			writeOpenAIFrame(w, "partial-")
			return // EOF without [DONE] or finish_reason
		}
		writeOpenAIFrame(w, "recovered")
		_, _ = w.Write([]byte(`data: {"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":2,"total_tokens":6}}` + "\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	p := realOpenAIDelegatedProvider(t, srv.URL)
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, usage := drainChunks(t, ch)
	if content != "recovered" {
		t.Fatalf("content = %q, want recovered", content)
	}
	if usage == nil || usage.TotalTokens != 6 {
		t.Fatalf("usage = %+v, want total 6", usage)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
	if sawTools.Load() {
		t.Fatal("delegated stream must not send tool schemas")
	}
}

func TestDelegatedRealOpenAIProviderRetriesMidStreamDisconnect(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := attempts.Add(1)
		if n == 1 {
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "hijack unsupported", http.StatusInternalServerError)
				return
			}
			conn, buf, err := hj.Hijack()
			if err != nil {
				return
			}
			// Declare more bytes than sent so the client sees a read error.
			_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nContent-Length: 4096\r\n\r\n")
			_, _ = buf.WriteString("data: {\"choices\":[{\"delta\":{\"content\":\"partial-\"}}]}\n\n")
			_ = buf.Flush()
			_ = conn.Close()
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		writeOpenAIFrame(w, "recovered")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	p := realOpenAIDelegatedProvider(t, srv.URL)
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, _ := drainChunks(t, ch)
	if content != "recovered" {
		t.Fatalf("content = %q, want recovered", content)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
}

func TestDelegatedAnthropicProviderRetriesTruncatedStream(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			_, _ = io.WriteString(w, `data: {"type":"message_start","message":{"usage":{"input_tokens":5,"cache_creation_input_tokens":10,"cache_read_input_tokens":100}}}`+"\n\n")
			_, _ = io.WriteString(w, "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"partial-\"}}\n\n")
			return // EOF without message_stop
		}
		_, _ = io.WriteString(w, `data: {"type":"message_start","message":{"usage":{"input_tokens":7,"cache_creation_input_tokens":20,"cache_read_input_tokens":200}}}`+"\n\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"recovered\"}}\n\n")
		_, _ = io.WriteString(w, `data: {"type":"message_delta","usage":{"output_tokens":4},"delta":{"stop_reason":"end_turn"}}`+"\n\n")
		_, _ = io.WriteString(w, `data: {"type":"message_stop"}`+"\n\n")
	}))
	defer srv.Close()
	np, err := newAnthropicProvider(synth.Config{APIKey: "sk-ant-test", BaseURL: srv.URL, Model: "claude-test"})
	if err != nil {
		t.Fatalf("newAnthropicProvider: %v", err)
	}
	p := newToolStreamProvider(np, Config{
		Provider: "anthropic", Model: "claude-test", BaseURL: srv.URL, APIKey: "sk-ant-test",
	}).(*toolStreamProvider)
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, usage := drainChunks(t, ch)
	if content != "recovered" {
		t.Fatalf("content = %q, want recovered", content)
	}
	if usage == nil || usage.TotalTokens != 231 {
		t.Fatalf("usage = %+v, want total 231", usage)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
	cs := p.CacheStats()
	if cs.CacheCreationTokens != 20 || cs.CacheReadTokens != 200 {
		t.Fatalf("cache stats = %+v, want creation=20 read=200", cs)
	}
}

func TestVertexTruncatedStreamRetriesThenSucceeds(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			// Partial frame without finishReason, then a clean EOF.
			_, _ = w.Write([]byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"partial-"}]}}]}` + "\n\n"))
			return
		}
		_, _ = w.Write([]byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"recovered"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}}` + "\n\n"))
	}))
	defer srv.Close()
	p := newToolStreamProvider(&stubProvider{}, Config{
		Provider: "vertex", BaseURL: srv.URL + "/models/gemini-test", APIKey: "gk", Model: "gemini-test",
	}).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, usage := drainChunks(t, ch)
	if content != "recovered" {
		t.Fatalf("content = %q, want recovered", content)
	}
	if usage == nil || usage.TotalTokens != 7 {
		t.Fatalf("usage = %+v, want total 7", usage)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
}

func TestVertexTruncatedStreamWithContentErrors(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "1")
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"partial"}]}}]}` + "\n\n"))
	}))
	defer srv.Close()
	p := newToolStreamProvider(&stubProvider{}, Config{
		Provider: "vertex", BaseURL: srv.URL + "/models/gemini-test", APIKey: "gk", Model: "gemini-test",
	}).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	streamErr := drainError(t, ch)
	if !strings.Contains(streamErr, "finishReason") {
		t.Fatalf("stream error = %q, want missing finishReason truncation error", streamErr)
	}
	if attempts.Load() != 1 {
		t.Fatalf("attempts = %d, want 1", attempts.Load())
	}
}

func TestDelegatedCompleteEmptyResponseRetriesThenSucceeds(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	base := &stubProvider{completeResults: []*synth.CompletionResponse{
		{Content: ""},
		{Content: "recovered", Usage: synth.Usage{PromptTokens: 3, CompletionTokens: 2, TotalTokens: 5}},
	}}
	p := newToolStreamProvider(base, Config{Provider: "gemini", Model: "m"}).(*toolStreamProvider)
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, usage := drainChunks(t, ch)
	if content != "recovered" {
		t.Fatalf("content = %q, want recovered", content)
	}
	if usage == nil || usage.TotalTokens != 5 {
		t.Fatalf("usage = %+v, want total 5", usage)
	}
	if base.completeHits.Load() != 2 {
		t.Fatalf("Complete attempts = %d, want 2 (empty 200 must retry)", base.completeHits.Load())
	}
}

func TestDelegatedCompleteEmptyResponseErrorsAfterRetries(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	base := &stubProvider{}
	p := newToolStreamProvider(base, Config{Provider: "gemini", Model: "m"}).(*toolStreamProvider)
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	streamErr := drainError(t, ch)
	if !strings.Contains(streamErr, "without content") {
		t.Fatalf("stream error = %q, want empty stream error", streamErr)
	}
	if base.completeHits.Load() != 2 {
		t.Fatalf("Complete attempts = %d, want 2", base.completeHits.Load())
	}
}

func TestDelegatedCompleteEmptyResponseFallsBackToCallTools(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "0")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	base := &stubProvider{tools: &synth.ToolCallResponse{
		Content: "tool fallback",
		Usage:   synth.Usage{PromptTokens: 4, CompletionTokens: 1, TotalTokens: 5},
	}}
	p := newToolStreamProvider(base, Config{Provider: "gemini", Model: "m"}).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	content, _ := drainChunks(t, ch)
	if content != "tool fallback" {
		t.Fatalf("content = %q, want tool fallback", content)
	}
	if base.completeHits.Load() != 2 {
		t.Fatalf("Complete attempts = %d, want 2", base.completeHits.Load())
	}
	if base.callToolsHits.Load() != 1 {
		t.Fatalf("CallTools hits = %d, want 1", base.callToolsHits.Load())
	}
}

func TestLiveStreamEmitsBeforeServerDone(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_LIVE", "")
	t.Setenv("FORGE_STREAM_RETRIES", "2")
	gate := make(chan struct{})
	firstSent := make(chan struct{}, 1)
	p, attempts := recordingSSE(t, func(w http.ResponseWriter, _ int) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"first-\"}}]}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case firstSent <- struct{}{}:
		default:
		}
		<-gate
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"second\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"a.go\\\"}\"}}]}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	})

	ctx := WithLiveStream(context.Background(), true)
	ch, err := p.Stream(ctx, &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	<-firstSent

	select {
	case chunk, ok := <-ch:
		if !ok {
			t.Fatal("channel closed before first live chunk")
		}
		if chunk.Content != "first-" {
			t.Fatalf("first chunk = %+v, want Content='first-'", chunk)
		}
	case <-time.After(2 * time.Second):
		close(gate)
		t.Fatal("live stream buffered first chunk until server closed")
	}

	close(gate)
	var rest strings.Builder
	var usage *synth.Usage
	for c := range ch {
		if c.Error != "" {
			t.Fatalf("unexpected stream error: %s", c.Error)
		}
		rest.WriteString(c.Content)
		if c.Usage != nil {
			u := *c.Usage
			usage = &u
		}
	}
	if rest.String() != "second" {
		t.Fatalf("rest = %q, want second", rest.String())
	}
	if usage == nil || usage.TotalTokens != 15 {
		t.Fatalf("usage = %+v, want total 15", usage)
	}
	resp, err := p.CallTools(ctx, &synth.ToolCallRequest{Messages: testMessages(), Tools: testTools()})
	if err != nil {
		t.Fatalf("CallTools: %v", err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "c1" {
		t.Fatalf("cached tool calls = %+v", resp.ToolCalls)
	}
	if attempts.Load() != 1 {
		t.Fatalf("HTTP attempts = %d, want 1", attempts.Load())
	}
}

func TestLiveStreamRetriesBeforeFirstVisibleTokenAndStopsAfter(t *testing.T) {
	t.Run("retry_before_visible", func(t *testing.T) {
		t.Setenv("FORGE_STREAM_TOOLS", "")
		t.Setenv("FORGE_STREAM_LIVE", "")
		t.Setenv("FORGE_STREAM_RETRIES", "3")
		p, attempts := recordingSSE(t, func(w http.ResponseWriter, n int) {
			w.Header().Set("Content-Type", "text/event-stream")
			if n == 1 {
				return
			}
			writeOpenAIFrame(w, "recovered")
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		})
		ch, err := p.Stream(WithLiveStream(context.Background(), true), &synth.CompletionRequest{Messages: testMessages()})
		if err != nil {
			t.Fatalf("Stream: %v", err)
		}
		content, _ := drainChunks(t, ch)
		if content != "recovered" {
			t.Fatalf("content = %q, want recovered", content)
		}
		if attempts.Load() != 2 {
			t.Fatalf("attempts = %d, want 2", attempts.Load())
		}
	})

	t.Run("no_retry_after_visible", func(t *testing.T) {
		t.Setenv("FORGE_STREAM_TOOLS", "")
		t.Setenv("FORGE_STREAM_LIVE", "")
		t.Setenv("FORGE_STREAM_RETRIES", "3")
		p, attempts := recordingSSE(t, func(w http.ResponseWriter, n int) {
			w.Header().Set("Content-Type", "text/event-stream")
			writeOpenAIFrame(w, "partial-")
			_, _ = w.Write([]byte(`data: {"error":{"message":"upstream reset","type":"server_error"}}` + "\n\n"))
		})
		ch, err := p.Stream(WithLiveStream(context.Background(), true), &synth.CompletionRequest{Messages: testMessages()})
		if err != nil {
			t.Fatalf("Stream: %v", err)
		}
		var got strings.Builder
		var streamErr string
		for c := range ch {
			got.WriteString(c.Content)
			if c.Error != "" {
				streamErr = c.Error
			}
		}
		if got.String() != "partial-" {
			t.Fatalf("content = %q, want partial- (no duplication)", got.String())
		}
		if streamErr == "" {
			t.Fatal("expected error after partial live output")
		}
		if attempts.Load() != 1 {
			t.Fatalf("attempts = %d, want 1 (must not retry after emitting visible token)", attempts.Load())
		}
	})
}

func TestIdleBodySmallReadPreservesLeftoverAndEOF(t *testing.T) {
	pr, pw := io.Pipe()
	ib := newIdleBody(pr, 2*time.Second)
	defer ib.Close()
	go func() {
		_, _ = pw.Write([]byte("abcdef"))
		_ = pw.Close()
	}()
	var got strings.Builder
	buf := make([]byte, 2)
	for {
		n, err := ib.Read(buf)
		got.Write(buf[:n])
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
	}
	if got.String() != "abcdef" {
		t.Fatalf("content = %q, want abcdef", got.String())
	}
}

func TestVertexSafetyFinishReasonSurfacesWithoutRetry(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "3")
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"candidates":[{"content":{"role":"model","parts":[]},"finishReason":"SAFETY"}]}` + "\n\n"))
	}))
	defer srv.Close()
	p := newToolStreamProvider(&stubProvider{}, Config{
		Provider: "vertex", BaseURL: srv.URL + "/models/gemini-test", APIKey: "gk", Model: "gemini-test",
	}).(*toolStreamProvider)
	ch, err := p.StreamTurn(context.Background(), &TurnStreamRequest{Messages: testMessages(), Tools: testTools()})
	if err != nil {
		t.Fatal(err)
	}
	var errMsg string
	for ev := range ch {
		if ev.Error != "" {
			errMsg = ev.Error
		}
	}
	if !strings.Contains(strings.ToLower(errMsg), "safety") {
		t.Fatalf("error = %q, want safety refusal", errMsg)
	}
	if requests.Load() != 1 {
		t.Fatalf("requests = %d, want 1 (no retries on safety refusal)", requests.Load())
	}
}

func TestVertexProviderSafetyFinishReasonReturnsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[]},"finishReason":"RECITATION"}]}`))
	}))
	defer srv.Close()
	p, err := newVertexProvider(synth.Config{APIKey: "gk", BaseURL: srv.URL + "/models/gemini-test", Model: "gemini-test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Complete(context.Background(), &synth.CompletionRequest{Messages: testMessages()}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "recitation") {
		t.Fatalf("Complete error = %v, want recitation refusal", err)
	}
}
