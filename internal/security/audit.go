package security

import (
	"encoding/json"
	"fmt"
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

// AuditSummary aggregates audit.jsonl history for inspection and permission
// mining (forge permissions suggest).
type AuditSummary struct {
	Total        int            `json:"total"`
	ByTool       map[string]int `json:"byTool"`
	ByDecision   map[string]int `json:"byDecision"`
	ByUserChoice map[string]int `json:"byUserChoice"`
	Denied       int            `json:"denied"`
	Errors       int            `json:"errors"`
	RedactedHits int            `json:"redactedHits"`
}

// ReadAuditEntries parses an audit.jsonl file. Malformed lines are skipped and
// counted so one corrupt line never breaks permission suggestions.
func ReadAuditEntries(path string) ([]AuditEntry, int, error) {
	if path == "" {
		return nil, 0, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, nil
		}
		return nil, 0, err
	}
	var entries []AuditEntry
	malformed := 0
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var e AuditEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil || e.Tool == "" {
			malformed++
			continue
		}
		entries = append(entries, e)
	}
	return entries, malformed, nil
}

// SummarizeAudit aggregates counts by tool, decision and manual user choice.
func SummarizeAudit(entries []AuditEntry) AuditSummary {
	sum := AuditSummary{
		Total:        len(entries),
		ByTool:       map[string]int{},
		ByDecision:   map[string]int{},
		ByUserChoice: map[string]int{},
	}
	for _, e := range entries {
		sum.ByTool[e.Tool]++
		sum.ByDecision[e.Decision]++
		if e.UserChoice != "" {
			sum.ByUserChoice[e.UserChoice]++
		}
		if e.Decision == "deny" {
			sum.Denied++
		}
		if e.IsError {
			sum.Errors++
		}
		sum.RedactedHits += e.RedactedHits
	}
	return sum
}

// AllowRuleSuggestion is a minimal Allow rule mined from repeated manual
// approvals in audit.jsonl.
type AllowRuleSuggestion struct {
	Rule      ApprovalRule `json:"rule"`
	Approvals int          `json:"approvals"`
	Share     float64      `json:"share"`
}

func auditSensitivePath(p string) bool {
	low := strings.ToLower(strings.ReplaceAll(p, "\\", "/"))
	if outsideWorkspace(strings.TrimPrefix(low, "./")) {
		return true
	}
	for _, seg := range []string{".env", ".pem", ".key", "secret", "credential", "password", "token", "/auth", "/security", ".github/", "/.ssh/", "id_rsa"} {
		if strings.Contains(low, seg) {
			return true
		}
	}
	return false
}

var safeTestPrefixes = []string{
	"go test", "go vet", "go build", "go list", "go version", "go env",
	"cargo test", "cargo check", "cargo build", "cargo clippy",
	"npm test", "npm run", "pnpm test", "yarn test", "pytest", "python -m pytest",
	"make test", "make build", "make check", "git status", "git diff", "git log", "git show", "git branch",
}

func isLowRiskAuditBash(cmd string) bool {
	norm := normalizeSpaces(cmd)
	if norm == "" {
		return false
	}
	if irreversible, _ := IrreversibleAction("bash", map[string]any{"command": norm}); irreversible {
		return false
	}
	if AnalyzeCommand(norm, "linux").HasOperators || AnalyzeCommand(norm, "windows").HasOperators {
		return false
	}
	low := strings.ToLower(norm)
	for _, bad := range []string{"sudo ", "rm ", "mv ", "chmod ", "chown ", "dd ", "kubectl ", "terraform ", "docker ", "git push", "git reset", "git clean", "npm publish", "curl ", "wget ", "ssh ", "scp "} {
		if strings.Contains(low, bad) {
			return false
		}
	}
	if BashReadOnlyInCwd(norm, ".") {
		return true
	}
	for _, pref := range safeTestPrefixes {
		if low == pref || strings.HasPrefix(low, pref+" ") {
			return true
		}
	}
	return false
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

// SuggestAllowRules mines repeated manual approvals (yes/always/persist) from
// audit entries into minimal Allow rules. High-risk/irreversible commands,
// tainted approvals, sensitive paths and denied tools are never suggested.
func SuggestAllowRules(entries []AuditEntry, minCount int) []AllowRuleSuggestion {
	if minCount <= 0 {
		minCount = 3
	}
	deniedTools := map[string]bool{}
	for _, e := range entries {
		if e.Decision == "deny" {
			deniedTools[e.Tool] = true
		}
	}
	type agg struct {
		rule  ApprovalRule
		count int
		asks  int
	}
	groups := map[string]*agg{}
	askTotals := map[string]int{}
	record := func(key string, rule ApprovalRule) {
		g, ok := groups[key]
		if !ok {
			g = &agg{rule: rule}
			groups[key] = g
		}
		g.count++
	}
	for _, e := range entries {
		if e.Decision != "ask" {
			continue
		}
		keyBase := e.Tool + "|" + e.Rule + "|" + e.Target
		if e.Tool == "bash" {
			keyBase = "bash|" + normalizeSpaces(e.Target)
		}
		askTotals[keyBase]++
		if e.Tainted || e.IsError {
			continue
		}
		switch strings.ToLower(e.UserChoice) {
		case "yes", "always", "persist", "allow", "allow_once", "allow_always", "y":
		default:
			continue
		}
		if deniedTools[e.Tool] {
			continue
		}
		if e.ReadOnly && e.Tool != "bash" && !writeTools[e.Tool] {
			if pat, ok := auditAllowPattern(e.Tool, e.Target); ok {
				rule := ApprovalRule{Tool: strings.ToLower(e.Tool), Pattern: pat, Label: strings.ToLower(e.Tool) + ":" + pat, Scope: ScopeProject, Effect: EffectAllow}
				record(rule.Tool+"|"+rule.Pattern, rule)
			}
			continue
		}
		switch {
		case e.Tool == "bash":
			cmd := normalizeSpaces(e.Target)
			if !isLowRiskAuditBash(cmd) {
				continue
			}
			pat := bashPattern(cmd)
			if pat == "" {
				continue
			}
			rule := ApprovalRule{Tool: "bash", Pattern: pat, Label: "bash:" + pat, Scope: ScopeProject, Effect: EffectAllow}
			record("bash|"+pat, rule)
		case writeTools[e.Tool]:
			target := strings.TrimPrefix(strings.ReplaceAll(e.Target, "\\", "/"), "./")
			if target == "" || auditSensitivePath(target) {
				continue
			}
			rule := RuleFor(e.Tool, map[string]any{"path": target})
			if rule == nil {
				continue
			}
			rule.Scope = ScopeProject
			rule.Effect = EffectAllow
			record(rule.Tool+"|"+rule.Pattern, *rule)
		}
	}
	out := make([]AllowRuleSuggestion, 0, len(groups))
	for key, g := range groups {
		if g.count < minCount {
			continue
		}
		share := 1.0
		if total := askTotals[key]; total > 0 {
			share = float64(g.count) / float64(total)
		}
		out = append(out, AllowRuleSuggestion{Rule: g.rule, Approvals: g.count, Share: share})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Approvals != out[j].Approvals {
			return out[i].Approvals > out[j].Approvals
		}
		return out[i].Rule.Label < out[j].Rule.Label
	})
	return out
}

// SuggestAllowRulesFromFile reads audit.jsonl and aggregates suggestions.
func SuggestAllowRulesFromFile(path string, minCount int) ([]AllowRuleSuggestion, AuditSummary, int, error) {
	entries, malformed, err := ReadAuditEntries(path)
	if err != nil {
		return nil, AuditSummary{}, malformed, err
	}
	return SuggestAllowRules(entries, minCount), SummarizeAudit(entries), malformed, nil
}

// RenderAllowSuggestions renders suggestions as copy-pasteable permission rules.
func RenderAllowSuggestions(suggestions []AllowRuleSuggestion) string {
	if len(suggestions) == 0 {
		return "没有足够的低风险重复放行记录可提炼 Allow 规则。"
	}
	var sb strings.Builder
	for _, s := range suggestions {
		fmt.Fprintf(&sb, "allow:%s:%s  # %d 次人工放行\n", s.Rule.Tool, s.Rule.Pattern, s.Approvals)
	}
	return strings.TrimRight(sb.String(), "\n")
}
