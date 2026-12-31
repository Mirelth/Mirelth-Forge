package security

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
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

// ReadAuditEntries parses append-only audit.jsonl records from path. Missing
// files return an empty slice and nil error so fresh installs report no data.
func ReadAuditEntries(path string) ([]AuditEntry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []AuditEntry
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var e AuditEntry
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

// Entries reads all audit records written by this logger.
func (a *AuditLogger) Entries() ([]AuditEntry, error) {
	if a == nil || a.path == "" {
		return nil, nil
	}
	return ReadAuditEntries(a.path)
}

func (a *AuditLogger) Summary() (map[string]int, error) {
	entries, err := a.Entries()
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for _, e := range entries {
		out["total"]++
		out["decision:"+e.Decision]++
		if e.UserChoice != "" {
			out["choice:"+strings.ToLower(e.UserChoice)]++
		}
		if e.Tool != "" {
			out["tool:"+e.Tool]++
		}
	}
	return out, nil
}

// AllowSuggestion is a candidate least-privilege persistent Allow rule mined
// from repeated manual approvals.
type AllowSuggestion struct {
	Tool    string `json:"tool"`
	Pattern string `json:"pattern"`
	Label   string `json:"label"`
	Count   int    `json:"count"`
	Reason  string `json:"reason,omitempty"`
}

var auditHighRiskTools = map[string]bool{
	"bash": true, "run_code": true, "mcp_add_server": true, "cron_create": true,
	"cron_delete": true, "spawn_agent": true, "write_file": true, "edit_file": true,
	"multi_edit": true, "apply_patch": true, "lsp_rename": true, "lsp_code_action": true,
}

func auditAllowPattern(tool, target string) (string, bool) {
	target = strings.TrimSpace(target)
	if target == "" || target == "{}" {
		return "", false
	}
	lowTool := strings.ToLower(strings.TrimSpace(tool))
	if strings.Contains(lowTool, "web_") {
		if strings.Contains(target, "://") {
			parts := strings.SplitN(target, "://", 2)
			rest := parts[1]
			host := rest
			if idx := strings.IndexAny(rest, "/?#"); idx >= 0 {
				host = rest[:idx]
			}
			if host == "" {
				return "", false
			}
			return parts[0] + "://" + host + "/**", true
		}
		return target, true
	}
	if strings.ContainsAny(target, "*?[]{}$`\n\r") {
		return "", false
	}
	clean := filepath.ToSlash(filepath.Clean(target))
	if clean == "." || clean == "/" || strings.HasPrefix(clean, "..") || strings.Contains(clean, "/../") {
		return "", false
	}
	if strings.Contains(clean, "/") {
		dir := path.Dir(clean)
		if dir == "." || dir == "/" {
			return clean, true
		}
		return dir + "/**", true
	}
	return clean, true
}

func auditApprovalChoice(e AuditEntry) bool {
	c := strings.ToLower(strings.TrimSpace(e.UserChoice))
	switch c {
	case "yes", "y", "allow", "always", "allow_once", "allow_always", "persist", "save":
		return true
	}
	return false
}

// SuggestAllowRules mines repeated manual approvals from audit entries into
// minimal allow templates. High-risk tools, tainted entries and dangerous
// targets are never suggested.
func SuggestAllowRules(entries []AuditEntry, minCount int) []AllowSuggestion {
	if minCount <= 0 {
		minCount = 2
	}
	type bucket struct {
		s     AllowSuggestion
		order int
	}
	byKey := map[string]*bucket{}
	seq := 0
	for _, e := range entries {
		if e.Tainted || !e.ReadOnly {
			continue
		}
		tool := strings.ToLower(strings.TrimSpace(e.Tool))
		if tool == "" || auditHighRiskTools[tool] {
			continue
		}
		manual := e.Decision == "ask" && auditApprovalChoice(e)
		if !manual {
			continue
		}
		pattern, ok := auditAllowPattern(tool, e.Target)
		if !ok {
			continue
		}
		key := tool + "\x00" + pattern
		b, exists := byKey[key]
		if !exists {
			seq++
			b = &bucket{s: AllowSuggestion{Tool: tool, Pattern: pattern, Count: 0, Reason: "repeated manual approval"}, order: seq}
			byKey[key] = b
		}
		b.s.Count++
	}
	var out []AllowSuggestion
	for _, b := range byKey {
		if b.s.Count < minCount {
			continue
		}
		b.s.Label = b.s.Tool + ":" + b.s.Pattern
		out = append(out, b.s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		if out[i].Tool != out[j].Tool {
			return out[i].Tool < out[j].Tool
		}
		return out[i].Pattern < out[j].Pattern
	})
	return out
}
