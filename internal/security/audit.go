package security

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// AuditEntry records a single tool execution decision and outcome in audit.jsonl.
type AuditEntry struct {
	Timestamp    string `json:"ts"`
	SessionID    string `json:"sessionId,omitempty"`
	Branch       string `json:"branch,omitempty"`
	Tool         string `json:"tool"`
	Target       string `json:"target,omitempty"` // file path, command, or URL (redacted, truncated)
	ReadOnly     bool   `json:"readOnly"`
	Tainted      bool   `json:"tainted,omitempty"`
	Decision     string `json:"decision"` // allow | ask | deny | plan_blocked | hook_blocked
	Rule         string `json:"rule,omitempty"`
	UserChoice   string `json:"userChoice,omitempty"`
	IsError      bool   `json:"isError,omitempty"`
	RedactedHits int    `json:"redactedHits,omitempty"`
	DurationMs   int64  `json:"durationMs"`
}

// AuditLogger writes append-only structured JSONL audit records to <dataDir>/audit.jsonl.
type AuditLogger struct {
	mu   sync.Mutex
	path string
}

// NewAuditLogger creates an AuditLogger backed by <dataDir>/audit.jsonl.
// Returns nil if dataDir is empty.
func NewAuditLogger(dataDir string) *AuditLogger {
	if dataDir == "" {
		return nil
	}
	return &AuditLogger{
		path: filepath.Join(dataDir, "audit.jsonl"),
	}
}

// Path returns the underlying JSONL log file path.
func (a *AuditLogger) Path() string {
	if a == nil {
		return ""
	}
	return a.path
}

// Record appends a single AuditEntry as a JSON line (0600 permissions).
func (a *AuditLogger) Record(e AuditEntry) error {
	if a == nil || a.path == "" {
		return nil
	}
	if e.Timestamp == "" {
		e.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	line = append(line, '\n')

	a.mu.Lock()
	defer a.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(a.path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(a.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(line)
	return err
}
