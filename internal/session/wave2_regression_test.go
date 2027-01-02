package session

import (
	"context"
	"strings"
	"testing"
)

func TestWave2TreeCompactAndClonePreserveStructuredFields(t *testing.T) {
	tr := NewTree(t.TempDir())
	u := tr.Append("user", "hello", "", 0)
	a := tr.Append("assistant", "calling tool", "thinking", 5)
	a.ToolCalls = []ToolCall{{ID: "c1", Name: "read_file", Arguments: `{"path":"a.go"}`, StartedAt: 123}}
	a.ToolResults = []ToolResult{{CallID: "c1", Name: "read_file", Content: "ok", DurationMs: 9}}
	a.Usage = &NodeUsage{InputTokens: 100, OutputTokens: 20, CostUSD: 0.01}
	a.Model = "claude-test"
	a.ModelParams = map[string]any{"temperature": 0.2}

	cloned := tr.CloneActiveToNewSession(tr.Cwd)
	ca := cloned.Nodes["n2"]
	if ca == nil || len(ca.ToolCalls) != 1 || ca.ToolCalls[0].ID != "c1" ||
		len(ca.ToolResults) != 1 || ca.ToolResults[0].CallID != "c1" ||
		ca.Usage == nil || ca.Usage.InputTokens != 100 || ca.Model != "claude-test" ||
		ca.ModelParams["temperature"] != 0.2 {
		t.Fatalf("CloneActiveToNewSession lost structured fields: %+v", ca)
	}

	// Compact keeping the last node must preserve its structured fields.
	if _, _ = tr.Compact("summary text", 1); len(tr.ActiveContextPath()) != 2 {
		t.Fatalf("unexpected path after Compact")
	}
	tail := tr.Nodes[tr.HeadID]
	if len(tail.ToolCalls) != 1 || len(tail.ToolResults) != 1 || tail.Usage == nil || tail.Model != "claude-test" {
		t.Fatalf("Compact lost structured fields on retained tail: %+v", tail)
	}

	// Checking out an ancestor node archives the previous branch tip instead of orphaning it.
	if err := tr.Checkout(u.ID); err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	foundArchive := false
	for name, head := range tr.Branches {
		if strings.HasPrefix(name, "archive-main-") && head == tail.ID {
			foundArchive = true
			break
		}
	}
	if !foundArchive {
		t.Fatalf("expected archived branch pointing to %s, branches=%+v", tail.ID, tr.Branches)
	}
}

func TestWave2AppendPersistentMemoryRedactsSecrets(t *testing.T) {
	dir := t.TempDir()
	cwd := t.TempDir()
	if _, err := AppendPersistentMemory(dir, cwd, "project", "-----BEGIN RSA PRIVATE KEY-----\nMIIE\n-----END RSA PRIVATE KEY-----"); err == nil {
		t.Fatal("private key must be rejected")
	}
	if _, err := AppendPersistentMemory(dir, cwd, "project", "sk-abcdefghijklmnop1234"); err == nil {
		t.Fatal("pure secret must be rejected")
	}
	if _, err := AppendPersistentMemory(dir, cwd, "project", "Deploy uses OPENAI_API_KEY=sk-abcdefghijklmnop1234 on prod"); err != nil {
		t.Fatalf("mixed content should be redacted and saved: %v", err)
	}
	got := LoadPersistentMemory(dir, cwd, 4096)
	if strings.Contains(got, "sk-abcdefghijklmnop1234") || !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("secret leaked in persisted memory: %s", got)
	}
}

func TestWave2LLMTransientClauseScoped(t *testing.T) {
	payload := memoryJSON(`{"category":"user_preference","content":"用户偏好使用 pnpm 作为包管理器","scope":"global","evidence":"以后都用 pnpm"}`)
	cands, err := ExtractMemoriesLLM(context.Background(), stubCompleter(payload), MemoryExtractionRequest{
		UserInput: "临时修复这个 bug；另外以后都用 pnpm",
	})
	if err != nil {
		t.Fatalf("ExtractMemoriesLLM: %v", err)
	}
	if len(cands) != 1 || cands[0].ExpiresAt != 0 {
		t.Fatalf("unrelated transient clause must not suppress/expire durable preference, got %+v", cands)
	}
}
