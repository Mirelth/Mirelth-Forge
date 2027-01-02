package config

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

type shortEOFReader struct {
	data []byte
	done bool
}

func (r *shortEOFReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	r.done = true
	n := copy(p, r.data)
	return n, io.EOF
}

func (r *shortEOFReader) Close() error { return nil }

func TestAuditIdleBodyShortBufferEOFAndRepeatRead(t *testing.T) {
	ib := newIdleBody(&shortEOFReader{data: []byte("0123456789")}, 2*time.Second)
	defer ib.Close()

	var got bytes.Buffer
	buf := make([]byte, 4)
	for {
		n, err := ib.Read(buf)
		if n > 0 {
			got.Write(buf[:n])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
	}
	if got.String() != "0123456789" {
		t.Fatalf("got %q, want %q", got.String(), "0123456789")
	}
	// Second Read after EOF must return io.EOF immediately (no deadlock).
	done := make(chan error, 1)
	go func() {
		_, err := ib.Read(buf)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, io.EOF) {
			t.Fatalf("second read err = %v, want io.EOF", err)
		}
	case <-time.After(time.Second):
		t.Fatal("second Read after EOF deadlocked")
	}
}

func TestAuditOpenAICacheMissSlot(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"model\":\"gpt-4o\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":5,\"prompt_tokens_details\":{\"cached_tokens\":30}}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cfg := Config{Provider: "openai", BaseURL: srv.URL, APIKey: "sk-test", Model: "gpt-4o"}
	p := &toolStreamProvider{cfg: cfg}
	ctx, tel := WithStreamTelemetry(context.Background())
	ch, err := p.StreamTurn(ctx, &TurnStreamRequest{
		Model:    "gpt-4o",
		Messages: []synth.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	snap := tel.Snapshot()
	if snap.CacheCreate != 0 {
		t.Fatalf("CacheCreate = %d, want 0 (cacheMiss must not land in cacheCreate)", snap.CacheCreate)
	}
	if snap.CacheRead != 30 || snap.CacheMiss != 70 {
		t.Fatalf("cache stats = read:%d miss:%d, want read:30 miss:70", snap.CacheRead, snap.CacheMiss)
	}
}

type stubMultimodal struct {
	synth.MultimodalProvider
	lastText string
	calls    int
}

func (s *stubMultimodal) StreamMultimodal(ctx context.Context, req *synth.CompletionRequestExt) (<-chan synth.Chunk, error) {
	s.calls++
	if req != nil && len(req.Messages) > 0 && len(req.Messages[0].Contents) > 0 {
		s.lastText = req.Messages[0].Contents[0].Text
	}
	ch := make(chan synth.Chunk, 1)
	ch <- synth.Chunk{Done: true}
	close(ch)
	return ch, nil
}

func TestAuditPreSendBlockAndMultimodalRedact(t *testing.T) {
	orig := outboundRedactor
	SetOutboundRedactor(func(s string) (string, int) {
		if strings.Contains(s, "SECRET_TOKEN") {
			return strings.ReplaceAll(s, "SECRET_TOKEN", "[REDACTED]"), 1
		}
		return s, 0
	})
	defer SetOutboundRedactor(orig)

	stub := &stubMultimodal{}
	blockMM := &presendMultimodalProvider{
		MultimodalProvider: stub,
		cfg:                Config{Provider: "openai", BaseURL: "https://api.openai.com/v1", Model: "gpt-4o", PreSendBlock: true},
	}
	_, err := blockMM.StreamMultimodal(context.Background(), &synth.CompletionRequestExt{
		Messages: []*synth.ChatMessageExt{{Role: "user", Contents: []*synth.MultimodalContent{synth.NewTextContent("key=SECRET_TOKEN")}}},
	})
	if err == nil || stub.calls != 0 {
		t.Fatalf("PreSendBlock should block cloud multimodal call, err=%v calls=%d", err, stub.calls)
	}

	redactMM := &presendMultimodalProvider{
		MultimodalProvider: stub,
		cfg:                Config{Provider: "openai", BaseURL: "https://api.openai.com/v1", Model: "gpt-4o", PreSendRedact: true},
	}
	if _, err := redactMM.StreamMultimodal(context.Background(), &synth.CompletionRequestExt{
		Messages: []*synth.ChatMessageExt{{Role: "user", Contents: []*synth.MultimodalContent{synth.NewTextContent("key=SECRET_TOKEN")}}},
	}); err != nil {
		t.Fatalf("PreSendRedact unexpected err: %v", err)
	}
	if strings.Contains(stub.lastText, "SECRET_TOKEN") || !strings.Contains(stub.lastText, "[REDACTED]") {
		t.Fatalf("multimodal text not redacted: %q", stub.lastText)
	}
}

func TestAuditVertexCachedContentOmitsSystemAndTools(t *testing.T) {
	t.Setenv("FORGE_VERTEX_CACHED_CONTENT", "projects/p/locations/l/cachedContents/123")
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)
	}))
	defer srv.Close()

	p := &vertexProvider{cfg: synth.Config{BaseURL: srv.URL + "/v1/models/gemini-2.0-flash", APIKey: "k", Model: "gemini-2.0-flash"}, http: srv.Client()}
	_, _, err := p.call(context.Background(), []synth.ChatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "hi"},
	}, []synth.ToolDefinition{{Type: "function", Function: synth.FunctionDefinition{Name: "t"}}}, 64)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotBody, `"cachedContent"`) {
		t.Fatalf("expected cachedContent in payload: %s", gotBody)
	}
	if strings.Contains(gotBody, `"systemInstruction"`) || strings.Contains(gotBody, `"tools"`) {
		t.Fatalf("cachedContent payload must omit systemInstruction and tools: %s", gotBody)
	}
}
