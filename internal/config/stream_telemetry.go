package config

import (
	"context"
	"sync"
	"time"
)

type streamTelemetryKey struct{}

// StreamTelemetry collects per-round provider transport telemetry (TTFT,
// retries, 429/5xx counts, request id, response model, finish reason and cache
// counters). It is attached to the request context by the runtime so the HTTP
// streaming layer can report without coupling to runtime types. Billing is
// computed from usage independently; sampling a trace never changes it.
type StreamTelemetry struct {
	mu               sync.Mutex
	Attempts         int
	Retries          int
	Retry429         int
	Retry5xx         int
	BackoffMs        int64
	RequestID        string
	ResponseModel    string
	FinishReason     string
	LastStatus       int
	PromptTokens     int
	CompletionTokens int
	CacheRead        int
	CacheCreate      int
	CacheMiss        int
}

// WithStreamTelemetry attaches a fresh telemetry collector to ctx and returns
// the derived context plus the collector for post-round inspection.
func WithStreamTelemetry(ctx context.Context) (context.Context, *StreamTelemetry) {
	if ctx == nil {
		ctx = context.Background()
	}
	t := &StreamTelemetry{}
	return context.WithValue(ctx, streamTelemetryKey{}, t), t
}

// StreamTelemetryFromContext returns the collector attached to ctx, if any.
func StreamTelemetryFromContext(ctx context.Context) *StreamTelemetry {
	if ctx == nil {
		return nil
	}
	t, _ := ctx.Value(streamTelemetryKey{}).(*StreamTelemetry)
	return t
}

func (t *StreamTelemetry) addAttempt() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.Attempts++
	t.mu.Unlock()
}

func (t *StreamTelemetry) recordHTTPStatus(status int) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.LastStatus = status
	t.mu.Unlock()
}

func (t *StreamTelemetry) recordRetry(status int, wait time.Duration) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.Retries++
	if status == 429 {
		t.Retry429++
	} else if status >= 500 {
		t.Retry5xx++
	}
	if wait > 0 {
		t.BackoffMs += wait.Milliseconds()
	}
	t.mu.Unlock()
}

func (t *StreamTelemetry) recordRequestID(id string) {
	if t == nil || id == "" {
		return
	}
	t.mu.Lock()
	if t.RequestID == "" {
		t.RequestID = id
	}
	t.mu.Unlock()
}

func (t *StreamTelemetry) recordResponseModel(model string) {
	if t == nil || model == "" {
		return
	}
	t.mu.Lock()
	t.ResponseModel = model
	t.mu.Unlock()
}

func (t *StreamTelemetry) recordFinishReason(reason string) {
	if t == nil || reason == "" {
		return
	}
	t.mu.Lock()
	t.FinishReason = reason
	t.mu.Unlock()
}

func (t *StreamTelemetry) recordUsage(prompt, completion, cacheRead, cacheCreate, cacheMiss int) {
	if t == nil {
		return
	}
	t.mu.Lock()
	if prompt > 0 {
		t.PromptTokens = prompt
	}
	if completion > 0 {
		t.CompletionTokens = completion
	}
	if cacheRead > 0 {
		t.CacheRead = cacheRead
	}
	if cacheCreate > 0 {
		t.CacheCreate = cacheCreate
	}
	if cacheMiss > 0 {
		t.CacheMiss = cacheMiss
	}
	t.mu.Unlock()
}

// Snapshot returns a copy of the telemetry fields for span attributes.
func (t *StreamTelemetry) Snapshot() StreamTelemetry {
	if t == nil {
		return StreamTelemetry{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return StreamTelemetry{
		Attempts:         t.Attempts,
		Retries:          t.Retries,
		Retry429:         t.Retry429,
		Retry5xx:         t.Retry5xx,
		BackoffMs:        t.BackoffMs,
		RequestID:        t.RequestID,
		ResponseModel:    t.ResponseModel,
		FinishReason:     t.FinishReason,
		LastStatus:       t.LastStatus,
		PromptTokens:     t.PromptTokens,
		CompletionTokens: t.CompletionTokens,
		CacheRead:        t.CacheRead,
		CacheCreate:      t.CacheCreate,
		CacheMiss:        t.CacheMiss,
	}
}
