package security

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSuggestAllowRulesFromAudit(t *testing.T) {
	entries := []AuditEntry{
		{Tool: "read_file", Target: "internal/runtime/a.go", ReadOnly: true, Decision: "ask", UserChoice: "yes"},
		{Tool: "read_file", Target: "internal/runtime/b.go", ReadOnly: true, Decision: "ask", UserChoice: "always"},
		{Tool: "read_file", Target: "internal/runtime/c.go", ReadOnly: true, Decision: "ask", UserChoice: "yes"},
		{Tool: "web_fetch", Target: "https://docs.example.com/page", ReadOnly: true, Decision: "ask", UserChoice: "allow_once"},
		{Tool: "web_fetch", Target: "https://docs.example.com/other", ReadOnly: true, Decision: "ask", UserChoice: "yes"},
		// High-risk / tainted / once-only entries must not produce suggestions.
		{Tool: "bash", Target: "rm -rf /", ReadOnly: false, Decision: "ask", UserChoice: "yes"},
		{Tool: "bash", Target: "rm -rf /", ReadOnly: false, Decision: "ask", UserChoice: "yes"},
		{Tool: "read_file", Target: "/etc/shadow", ReadOnly: true, Decision: "ask", UserChoice: "yes", Tainted: true},
		{Tool: "read_file", Target: "/etc/shadow", ReadOnly: true, Decision: "ask", UserChoice: "yes", Tainted: true},
		{Tool: "grep", Target: "src/**", ReadOnly: true, Decision: "ask", UserChoice: "yes"},
	}
	rules := SuggestAllowRules(entries, 2)
	if len(rules) != 2 {
		t.Fatalf("suggestions = %+v, want 2", rules)
	}
	byTool := map[string]AllowRuleSuggestion{}
	for _, r := range rules {
		byTool[r.Rule.Tool] = r
	}
	if r := byTool["read_file"]; r.Rule.Pattern != "internal/runtime/**" || r.Approvals != 3 || r.Rule.Label != "read_file:internal/runtime/**" {
		t.Fatalf("read_file suggestion = %+v", r)
	}
	if r := byTool["web_fetch"]; r.Rule.Pattern != "https://docs.example.com/**" || r.Approvals != 2 {
		t.Fatalf("web_fetch suggestion = %+v", r)
	}
	if _, ok := byTool["bash"]; ok {
		t.Fatal("high-risk rm bash must never be suggested")
	}
}

func TestAuditReadEntriesAndSummary(t *testing.T) {
	dir := t.TempDir()
	a := NewAuditLogger(dir)
	if err := a.Record(AuditEntry{Tool: "read_file", Target: "a.go", ReadOnly: true, Decision: "ask", UserChoice: "yes"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "audit.jsonl")); err != nil {
		t.Fatal(err)
	}
	entries, malformed, err := ReadAuditEntries(a.Path())
	if err != nil || malformed != 0 || len(entries) != 1 || entries[0].Tool != "read_file" {
		t.Fatalf("entries = %+v malformed=%d err=%v", entries, malformed, err)
	}
	sum := SummarizeAudit(entries)
	if sum.Total != 1 || sum.ByUserChoice["yes"] != 1 || sum.ByTool["read_file"] != 1 {
		t.Fatalf("summary = %+v", sum)
	}
}
