package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"math/big"
	mrand "math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
)

// TraceSpan is an OpenTelemetry-inspired lightweight span record written as JSONL
// to <dataDir>/traces.jsonl for local latency, token, and tool observability.
type TraceSpan struct {
	TraceID      string         `json:"traceId"`
	SpanID       string         `json:"spanId"`
	ParentSpanID string         `json:"parentSpanId,omitempty"`
	Name         string         `json:"name"`
	SessionID    string         `json:"sessionId,omitempty"`
	Branch       string         `json:"branch,omitempty"`
	StartTime    string         `json:"startTime"`
	DurationMs   int64          `json:"durationMs"`
	Status       string         `json:"status"` // ok | error | unknown
	Error        string         `json:"error,omitempty"`
	Attributes   map[string]any `json:"attributes,omitempty"`
}

// TraceRecorder writes append-only JSONL spans to <dataDir>/traces.jsonl.
type TraceRecorder struct {
	mu         sync.Mutex
	path       string
	seq        int64
	sampleRate float64
	maxBytes   int64
}

const defaultTraceMaxBytes = 32 << 20

// NewTraceRecorder returns a TraceRecorder rooted in dataDir, or nil if empty.
func NewTraceRecorder(dataDir string) *TraceRecorder {
	if dataDir == "" {
		return nil
	}
	rate := 1.0
	if raw := strings.TrimSpace(os.Getenv("FORGE_TRACE_SAMPLE_RATE")); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && v >= 0 && v <= 1 {
			rate = v
		}
	}
	maxBytes := int64(defaultTraceMaxBytes)
	if raw := strings.TrimSpace(os.Getenv("FORGE_TRACE_MAX_BYTES")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			maxBytes = n
		}
	}
	return &TraceRecorder{
		path:       filepath.Join(dataDir, "traces.jsonl"),
		sampleRate: rate,
		maxBytes:   maxBytes,
	}
}

// SetSampleRate configures trace sampling (0..1). Sampling only drops trace
// spans; billing/cost recording is a separate stream and is never sampled.
func (tr *TraceRecorder) SetSampleRate(rate float64) {
	if tr == nil {
		return
	}
	if rate < 0 {
		rate = 0
	}
	if rate > 1 {
		rate = 1
	}
	tr.mu.Lock()
	tr.sampleRate = rate
	tr.mu.Unlock()
}

func (tr *TraceRecorder) shouldSample() bool {
	tr.mu.Lock()
	rate := tr.sampleRate
	tr.mu.Unlock()
	if rate >= 1 {
		return true
	}
	if rate <= 0 {
		return false
	}
	return mrand.IntN(10000) < int(rate*10000)
}

// Path returns the JSONL trace file path.
func (tr *TraceRecorder) Path() string {
	if tr == nil {
		return ""
	}
	return tr.path
}

var traceIDFallback atomic.Uint64

// NewTraceID returns a collision-resistant per-turn trace id.
func NewTraceID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		return "trace-" + hex.EncodeToString(b[:])
	}
	n := traceIDFallback.Add(1)
	return "trace-fallback-" + strconv.FormatInt(time.Now().UnixNano(), 36) + "-" + strconv.FormatUint(n, 10)
}

// newSpanID returns a collision-resistant span id. The previous implementation
// formatted time to seconds plus a 26-letter cycle, colliding after 26 spans/s.
func newSpanID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	n := traceIDFallback.Add(1)
	return strconv.FormatInt(time.Now().UnixNano(), 36) + "-" + strconv.FormatUint(n, 10)
}

func redactTraceValue(v any) any {
	switch val := v.(type) {
	case string:
		if red, _ := security.RedactSecrets(val); red != "" {
			return red
		}
		return val
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if isSensitiveTraceKey(k) {
				out[k] = "[REDACTED]"
				continue
			}
			out[k] = redactTraceValue(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = redactTraceValue(item)
		}
		return out
	case []string:
		out := make([]string, len(val))
		for i, item := range val {
			if red, _ := security.RedactSecrets(item); red != "" {
				out[i] = red
			} else {
				out[i] = item
			}
		}
		return out
	default:
		return v
	}
}

func isSensitiveTraceKey(k string) bool {
	low := strings.ToLower(k)
	for _, marker := range []string{"apikey", "api_key", "authorization", "password", "secret", "cookie"} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

// Record appends a single TraceSpan to traces.jsonl (0600 permissions). Error
// and attribute strings are secret-redacted; the file rotates to .1 once it
// exceeds the configured size.
func (tr *TraceRecorder) Record(sp TraceSpan) error {
	if tr == nil || tr.path == "" {
		return nil
	}
	if !tr.shouldSample() {
		return nil
	}
	if sp.Error != "" {
		sp.Error = textutil.SanitizeFmtArtifacts(sp.Error)
		if red, _ := security.RedactSecrets(sp.Error); red != "" {
			sp.Error = red
		}
	}
	if len(sp.Attributes) > 0 {
		sp.Attributes = redactTraceValue(sp.Attributes).(map[string]any)
	}
	tr.mu.Lock()
	tr.seq++
	if sp.SpanID == "" {
		sp.SpanID = newSpanID()
	}
	if sp.TraceID == "" {
		sp.TraceID = NewTraceID()
	}
	if sp.StartTime == "" {
		sp.StartTime = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if sp.Status == "" {
		if sp.Error != "" {
			sp.Status = "error"
		} else {
			sp.Status = "ok"
		}
	}
	line, err := json.Marshal(sp)
	if err != nil {
		tr.mu.Unlock()
		return err
	}
	line = append(line, '\n')
	if err := os.MkdirAll(filepath.Dir(tr.path), 0o700); err != nil {
		tr.mu.Unlock()
		return err
	}
	tr.rotateIfNeededLocked()
	f, err := os.OpenFile(tr.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		tr.mu.Unlock()
		return err
	}
	_, werr := f.Write(line)
	_ = f.Close()
	tr.mu.Unlock()
	return werr
}

func (tr *TraceRecorder) rotateIfNeededLocked() {
	if tr.maxBytes <= 0 {
		return
	}
	info, err := os.Stat(tr.path)
	if err != nil || info.Size() < tr.maxBytes {
		return
	}
	rotated := tr.path + ".1"
	_ = os.Remove(rotated)
	_ = os.Rename(tr.path, rotated)
}

type traceSpanKey struct{}

// traceSpanHandle is an in-flight span propagated through context.Context.
type traceSpanHandle struct {
	recorder *TraceRecorder
	span     TraceSpan
	start    time.Time
	mu       sync.Mutex
	attrs    map[string]any
	finished bool
}

func traceSpanFromContext(ctx context.Context) *traceSpanHandle {
	if ctx == nil {
		return nil
	}
	h, _ := ctx.Value(traceSpanKey{}).(*traceSpanHandle)
	return h
}

// startTraceSpan creates a child span of the span in ctx (if any). Top-level
// calls (no parent span in ctx) start a fresh TraceID per turn.
func (e *Engine) startTraceSpan(ctx context.Context, name string, attrs map[string]any) (context.Context, *traceSpanHandle) {
	if ctx == nil {
		ctx = context.Background()
	}
	if e == nil {
		return ctx, &traceSpanHandle{start: time.Now(), attrs: map[string]any{}}
	}
	parent := traceSpanFromContext(ctx)
	traceID := NewTraceID()
	parentID := ""
	if parent != nil {
		traceID = parent.span.TraceID
		parentID = parent.span.SpanID
	}
	now := time.Now()
	merged := make(map[string]any, len(attrs)+2)
	for k, v := range attrs {
		merged[k] = v
	}
	var sessionID, branch string
	if e.Tree != nil {
		if sid, br, _ := e.Tree.SnapshotMeta(); sid != "" {
			sessionID = sid
			branch = br
			merged["sessionId"] = sid
			merged["branch"] = br
		}
	}
	span := TraceSpan{
		TraceID:      traceID,
		SpanID:       newSpanID(),
		ParentSpanID: parentID,
		SessionID:    sessionID,
		Branch:       branch,
		Name:         name,
		StartTime:    now.UTC().Format(time.RFC3339Nano),
		Attributes:   merged,
	}
	h := &traceSpanHandle{
		recorder: e.Trace,
		span:     span,
		start:    now,
		attrs:    merged,
	}
	return context.WithValue(ctx, traceSpanKey{}, h), h
}

func (h *traceSpanHandle) SetAttr(key string, value any) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.attrs == nil {
		h.attrs = map[string]any{}
	}
	h.attrs[key] = value
	h.mu.Unlock()
}

// Finish records the span exactly once. status overrides the default (ok /
// error); pass "unknown" for timed-out mutating operations whose side effect
// outcome cannot be determined.
func (h *traceSpanHandle) Finish(status string, err error, attrs map[string]any) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.finished {
		h.mu.Unlock()
		return
	}
	h.finished = true
	span := h.span
	span.DurationMs = time.Since(h.start).Milliseconds()
	merged := make(map[string]any, len(h.attrs)+len(attrs))
	for k, v := range h.attrs {
		merged[k] = v
	}
	for k, v := range attrs {
		merged[k] = v
	}
	span.Attributes = merged
	if len(span.Attributes) == 0 {
		span.Attributes = nil
	}
	if err != nil {
		span.Error = textutil.SanitizeFmtArtifacts(err.Error())
	}
	switch status {
	case "", "ok":
		if span.Error != "" {
			span.Status = "error"
		} else {
			span.Status = "ok"
		}
	case "error":
		span.Status = "error"
		if span.Error == "" {
			span.Error = "error"
		}
	default:
		// Explicit statuses such as "unknown".
		span.Status = status
	}
	rec := h.recorder
	h.mu.Unlock()
	if rec != nil {
		_ = rec.Record(span)
	}
}

var _ = big.NewInt
