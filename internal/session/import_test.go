package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFixture(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func claudeLine(t *testing.T, role, text, sessionID, cwd string, ts time.Time) string {
	t.Helper()
	var content any = []map[string]any{{"type": "text", "text": text}}
	rec := map[string]any{
		"type":      role,
		"sessionId": sessionID,
		"timestamp": ts.Format(time.RFC3339Nano),
		"cwd":       cwd,
		"message":   map[string]any{"role": role, "content": content},
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func claudeToolResultLine(t *testing.T, sessionID string, ts time.Time) string {
	t.Helper()
	rec := map[string]any{
		"type":      "user",
		"sessionId": sessionID,
		"timestamp": ts.Format(time.RFC3339Nano),
		"message": map[string]any{
			"role":    "user",
			"content": []map[string]any{{"type": "tool_result", "tool_use_id": "t1", "content": "ok"}},
		},
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func codexLine(t *testing.T, typ string, payload map[string]any, ts time.Time) string {
	t.Helper()
	rec := map[string]any{"type": typ, "timestamp": ts.Format(time.RFC3339Nano), "payload": payload}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func loadImported(t *testing.T, dataDir, forgeID string) *Tree {
	t.Helper()
	tree, err := Load(dataDir, forgeID)
	if err != nil {
		t.Fatalf("Load imported %s: %v", forgeID, err)
	}
	return tree
}

func TestImportClaudeSessionsWindowAndProvenance(t *testing.T) {
	root := t.TempDir()
	dataDir := t.TempDir()
	now := time.Now().UTC()
	recent := now.Add(-2 * time.Hour)
	old := now.Add(-90 * 24 * time.Hour)
	cwd := "/repo/alpha"

	writeFixture(t, filepath.Join(root, "-repo-alpha", "claude-recent.jsonl"),
		claudeLine(t, "user", "修复 pnpm 构建失败", "claude-recent", cwd, recent),
		claudeLine(t, "assistant", "先看构建脚本", "claude-recent", cwd, recent.Add(5*time.Second)),
		claudeToolResultLine(t, "claude-recent", recent.Add(6*time.Second)),
	)
	writeFixture(t, filepath.Join(root, "-repo-alpha", "claude-old.jsonl"),
		claudeLine(t, "user", "很久以前的问题", "claude-old", cwd, old),
		claudeLine(t, "assistant", "很久以前的回答", "claude-old", cwd, old.Add(time.Second)),
	)

	report, err := ImportSessions(ImportOptions{
		Source:  SourceClaudeCode,
		Roots:   []string{root},
		Since:   now.Add(-30 * 24 * time.Hour),
		Limit:   10,
		DataDir: dataDir,
		Cwd:     cwd,
	})
	if err != nil {
		t.Fatalf("ImportSessions: %v", err)
	}
	if report.Scanned != 2 || report.Matched != 1 || len(report.Imported) != 1 {
		t.Fatalf("unexpected report: scanned=%d matched=%d imported=%d skipped=%+v",
			report.Scanned, report.Matched, len(report.Imported), report.Skipped)
	}
	sawWindowSkip := false
	for _, skip := range report.Skipped {
		if skip.Reason == "outside-window" && strings.Contains(skip.Path, "claude-old") {
			sawWindowSkip = true
		}
	}
	if !sawWindowSkip {
		t.Fatalf("old session was not skipped by the time window: %+v", report.Skipped)
	}

	item := report.Imported[0]
	if item.Source != SourceClaudeCode || item.OriginalID != "claude-recent" || item.Messages != 2 {
		t.Fatalf("unexpected imported entry: %+v", item)
	}
	if item.ForgeID == "" {
		t.Fatal("imported session has no Forge id")
	}
	tree := loadImported(t, dataDir, item.ForgeID)
	if tree.Source == nil || tree.Source.Kind != "claude-code" || tree.Source.OriginalID != "claude-recent" {
		t.Fatalf("source marker missing: %+v", tree.Source)
	}
	if tree.Cwd != filepath.Clean(cwd) && tree.Cwd != cwd {
		t.Fatalf("cwd = %q, want %q", tree.Cwd, cwd)
	}
	if len(tree.Order) != 3 {
		t.Fatalf("imported nodes = %d, want summary + 2 messages", len(tree.Order))
	}
	summary := tree.Nodes[tree.Order[0]]
	if summary == nil || summary.Role != "summary" {
		t.Fatalf("first node must be a structured summary, got %+v", summary)
	}
	for _, want := range []string{"[导入摘要]", "Claude Code", "claude-recent", "消息数：用户 1 / 助手 1", "修复 pnpm 构建失败"} {
		if !strings.Contains(summary.Content, want) {
			t.Fatalf("summary missing %q:\n%s", want, summary.Content)
		}
	}
	if !strings.HasPrefix(tree.Title, "Claude Code · ") {
		t.Fatalf("title = %q", tree.Title)
	}
	if item.Archive == "" {
		t.Fatal("archive path not recorded")
	}
	if _, err := os.Stat(item.Archive); err != nil {
		t.Fatalf("archive missing: %v", err)
	}

	list, err := ListSessions(dataDir, cwd, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].ID != item.ForgeID {
		t.Fatalf("imported session not listed: %+v", list)
	}
	if list[0].Source != "claude-code" {
		t.Fatalf("session summary source = %q, want claude-code", list[0].Source)
	}
	hits, err := SearchSessions(dataDir, cwd, "pnpm", 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("imported session not searchable: hits=%+v err=%v", hits, err)
	}

	// Source provenance must survive a save/load cycle through the event log.
	tree.Append("user", "继续会话", "", 0)
	if err := tree.Save(dataDir); err != nil {
		t.Fatal(err)
	}
	again := loadImported(t, dataDir, item.ForgeID)
	if again.Source == nil || again.Source.OriginalID != "claude-recent" {
		t.Fatalf("source marker lost after save: %+v", again.Source)
	}
}

func TestImportCodexSessions(t *testing.T) {
	root := t.TempDir()
	dataDir := t.TempDir()
	now := time.Now().UTC()
	ts := now.Add(-time.Hour)
	path := filepath.Join(root, "2026", "12", "13", "rollout-codex-abc.jsonl")
	writeFixture(t, path,
		codexLine(t, "session_meta", map[string]any{
			"id": "codex-abc", "timestamp": ts.Format(time.RFC3339Nano), "cwd": "/repo/beta", "originator": "codex_cli_rs",
		}, ts),
		codexLine(t, "response_item", map[string]any{
			"type": "message", "role": "user",
			"content": []map[string]any{{"type": "input_text", "text": "跑一下测试"}},
		}, ts.Add(time.Second)),
		codexLine(t, "response_item", map[string]any{
			"type": "message", "role": "assistant",
			"content": []map[string]any{{"type": "output_text", "text": "已运行 go test"}},
		}, ts.Add(2*time.Second)),
		// agent_message mirrors the assistant message and must not duplicate it.
		codexLine(t, "event_msg", map[string]any{"type": "agent_message", "message": "已运行 go test"}, ts.Add(2*time.Second)),
		codexLine(t, "response_item", map[string]any{"type": "function_call", "name": "shell", "arguments": "{}"}, ts.Add(3*time.Second)),
	)

	report, err := ImportSessions(ImportOptions{
		Source:  SourceCodex,
		Roots:   []string{root},
		DataDir: dataDir,
		Cwd:     "/fallback",
	})
	if err != nil {
		t.Fatalf("ImportSessions: %v", err)
	}
	if len(report.Imported) != 1 {
		t.Fatalf("imported = %d, want 1 (%+v)", len(report.Imported), report.Skipped)
	}
	item := report.Imported[0]
	if item.OriginalID != "codex-abc" || item.Messages != 2 {
		t.Fatalf("unexpected codex import: %+v", item)
	}
	tree := loadImported(t, dataDir, item.ForgeID)
	if tree.Source == nil || tree.Source.Kind != "codex" {
		t.Fatalf("source marker = %+v", tree.Source)
	}
	if tree.Cwd != "/repo/beta" {
		t.Fatalf("cwd = %q, want transcript cwd", tree.Cwd)
	}
	if got := tree.Nodes[tree.Order[0]].Content; !strings.Contains(got, "来源：Codex") {
		t.Fatalf("summary source label wrong:\n%s", got)
	}
	if len(tree.Order) != 3 {
		t.Fatalf("nodes = %d, want summary + 2 messages", len(tree.Order))
	}
}

func TestImportLimitAndIdempotency(t *testing.T) {
	root := t.TempDir()
	dataDir := t.TempDir()
	now := time.Now().UTC()
	for i := 0; i < 3; i++ {
		id := fmt.Sprintf("claude-%d", i)
		ts := now.Add(-time.Duration(i+1) * time.Hour)
		writeFixture(t, filepath.Join(root, "-repo", id+".jsonl"),
			claudeLine(t, "user", fmt.Sprintf("任务 %d", i), id, "/repo", ts),
			claudeLine(t, "assistant", fmt.Sprintf("完成 %d", i), id, "/repo", ts.Add(time.Second)),
		)
	}
	opts := ImportOptions{Source: SourceClaudeCode, Roots: []string{root}, DataDir: dataDir, Limit: 2, Cwd: "/repo"}
	first, err := ImportSessions(opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Imported) != 2 {
		t.Fatalf("first run imported %d, want the limit of 2", len(first.Imported))
	}
	sawLimit := false
	for _, skip := range first.Skipped {
		if skip.Reason == "limit" {
			sawLimit = true
		}
	}
	if !sawLimit {
		t.Fatalf("limit skip not reported: %+v", first.Skipped)
	}

	opts.Limit = 10
	second, err := ImportSessions(opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Imported) != 1 {
		t.Fatalf("second run imported %d, want only the remaining session", len(second.Imported))
	}
	already := 0
	for _, skip := range second.Skipped {
		if skip.Reason == "already-imported" {
			already++
		}
	}
	if already != 2 {
		t.Fatalf("second run reported %d already-imported, want 2 (%+v)", already, second.Skipped)
	}
	list, err := ListSessions(dataDir, "/repo", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("sessions after two runs = %d, want 3 distinct imports", len(list))
	}
}

func TestImportRedactsSecretsAndDryRun(t *testing.T) {
	root := t.TempDir()
	dataDir := t.TempDir()
	now := time.Now().UTC()
	secret := "sk-abcdefghijklmnopqrstuvwxyz012345"
	writeFixture(t, filepath.Join(root, "-repo", "claude-secret.jsonl"),
		claudeLine(t, "user", "我的 key 是 "+secret, "claude-secret", "/repo", now.Add(-time.Hour)),
		claudeLine(t, "assistant", "收到，不会记录", "claude-secret", "/repo", now.Add(-time.Hour+time.Second)),
	)

	dry, err := ImportSessions(ImportOptions{
		Source: SourceClaudeCode, Roots: []string{root}, DataDir: dataDir, Cwd: "/repo", DryRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(dry.Imported) != 1 || dry.Imported[0].ForgeID != "" {
		t.Fatalf("dry run result = %+v", dry.Imported)
	}
	if list, _ := ListSessions(dataDir, "/repo", 0); len(list) != 0 {
		t.Fatalf("dry run wrote %d sessions", len(list))
	}
	if _, err := os.Stat(filepath.Join(dataDir, "imports")); !os.IsNotExist(err) {
		t.Fatalf("dry run wrote imports dir: %v", err)
	}

	report, err := ImportSessions(ImportOptions{
		Source: SourceClaudeCode, Roots: []string{root}, DataDir: dataDir, Cwd: "/repo",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Imported) != 1 {
		t.Fatalf("imported = %+v", report.Imported)
	}
	if report.Imported[0].Redacted == 0 {
		t.Fatal("expected the pasted API key to be redacted")
	}
	tree := loadImported(t, dataDir, report.Imported[0].ForgeID)
	for _, n := range tree.Nodes {
		if strings.Contains(n.Content, secret) {
			t.Fatalf("secret leaked into session node: %s", n.Content)
		}
	}
	archive, err := os.ReadFile(report.Imported[0].Archive)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(archive), secret) {
		t.Fatal("secret leaked into the archive")
	}
	if !strings.Contains(string(archive), "[REDACTED:API_KEY]") {
		t.Fatal("archive should record the redaction placeholder")
	}
}

func TestImportSkipsUnreadableTranscripts(t *testing.T) {
	root := t.TempDir()
	dataDir := t.TempDir()
	writeFixture(t, filepath.Join(root, "broken.jsonl"), "not json at all", `{"type":"user"`)
	writeFixture(t, filepath.Join(root, "empty.jsonl"), "")
	// Credential files never match the transcript extension filter.
	writeFixture(t, filepath.Join(root, "auth.json"), `{"token":"should-not-be-read"}`)

	report, err := ImportSessions(ImportOptions{Source: SourceClaudeCode, Roots: []string{root}, DataDir: dataDir})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Imported) != 0 {
		t.Fatalf("imported unreadable transcripts: %+v", report.Imported)
	}
	if report.Scanned != 2 {
		t.Fatalf("scanned = %d, want only the two .jsonl files", report.Scanned)
	}
	reasons := map[string]int{}
	for _, skip := range report.Skipped {
		reasons[skip.Reason]++
	}
	if reasons["empty"] != 2 {
		t.Fatalf("unexpected skip reasons: %+v", report.Skipped)
	}
}

func TestParseImportSourceAndRoots(t *testing.T) {
	cases := map[string]ImportSource{
		"claude":      SourceClaudeCode,
		"claude-code": SourceClaudeCode,
		"codex":       SourceCodex,
		"CODEX":       SourceCodex,
	}
	for raw, want := range cases {
		got, ok := ParseImportSource(raw)
		if !ok || got != want {
			t.Fatalf("ParseImportSource(%q) = %q/%v, want %q", raw, got, ok, want)
		}
	}
	if _, ok := ParseImportSource("unknown-agent"); ok {
		t.Fatal("unknown source should be rejected")
	}
	if roots := DefaultImportRoots(SourceClaudeCode); len(roots) == 0 {
		if _, err := os.UserHomeDir(); err == nil {
			t.Fatal("expected default Claude Code roots")
		}
	}
	if roots := DefaultImportRoots(SourceCodex); len(roots) == 0 {
		if _, err := os.UserHomeDir(); err == nil {
			t.Fatal("expected default Codex roots")
		}
	}
	if roots := DefaultImportRoots(ImportSource("other")); roots != nil {
		t.Fatalf("unknown source roots = %v", roots)
	}
}
