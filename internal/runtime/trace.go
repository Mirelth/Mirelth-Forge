package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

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
	Status       string         `json:"status"` // ok | error
	Error        string         `json:"error,omitempty"`
	Attributes   map[string]any `json:"attributes,omitempty"`
}

// TraceRecorder writes append-only JSONL spans to <dataDir>/traces.jsonl.
type TraceRecorder struct {
	mu   sync.Mutex
	path string
	seq  int64
}

// NewTraceRecorder returns a TraceRecorder rooted in dataDir, or nil if empty.
func NewTraceRecorder(dataDir string) *TraceRecorder {
	if dataDir == "" {
		return nil
	}
	return &TraceRecorder{
		path: filepath.Join(dataDir, "traces.jsonl"),
	}
}

// Path returns the JSONL trace file path.
func (tr *TraceRecorder) Path() string {
	if tr == nil {
		return ""
	}
	return tr.path
}

// Record appends a single TraceSpan to traces.jsonl (0600 permissions).
func (tr *TraceRecorder) Record(sp TraceSpan) error {
	if tr == nil || tr.path == "" {
		return nil
	}
	if sp.Error != "" {
		sp.Error = textutil.SanitizeFmtArtifacts(sp.Error)
	}
	tr.mu.Lock()
	tr.seq++
	if sp.SpanID == "" {
		sp.SpanID = time.Now().UTC().Format("20060102150405") + "-" + string(rune('a'+(tr.seq%26)))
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
