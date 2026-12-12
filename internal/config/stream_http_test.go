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

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// recordingSSE returns a provider bound to a scripted SSE endpoint.
func recordingSSE(t *testing.T, handler func(w http.ResponseWriter, attempt int)) (*toolStreamProvider, *atomic.Int32) {
	t.Helper()
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(attempts.Add(1))
		handler(w, n)
	}))
	t.Cleanup(srv.Close)
	p := newToolStreamProvider(&stubProvider{}, Config{
		Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "k", Model: "m",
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
	t.Setenv("FORGE_STREAM_RETRIES", "1")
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
	t.Setenv("FORGE_STREAM_RETRIES", "1")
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
	// The idle timeout is terminal: it must not look like an empty stream and
	// trigger another attempt with its own backoff and watchdog window.
	if got := attempts.Load(); got != 1 {
		t.Fatalf("attempts = %d, want 1", got)
	}
	if elapsed > 2500*time.Millisecond {
		t.Fatalf("idle watchdog too slow: %s", elapsed)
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
		gotKey = r.URL.Query().Get("key")
		gotQuery = r.URL.RawQuery
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Let me "}]}}]}` + "\n\n"))
		_, _ = w.Write([]byte(`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"check."},{"functionCall":{"name":"read_file","args":{"path":"a.txt"}}}]}}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2,"totalTokenCount":7}}` + "\n\n"))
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
	if gotKey != "gk" || !strings.Contains(gotQuery, "alt=sse") {
		t.Fatalf("key=%q query=%q", gotKey, gotQuery)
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
