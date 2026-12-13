package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
)

func writeClaudeImportFixture(t *testing.T, root, id, cwd, text string, ts time.Time) {
	t.Helper()
	var lines []string
	for i, role := range []string{"user", "assistant"} {
		rec := map[string]any{
			"type":      role,
			"sessionId": id,
			"timestamp": ts.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano),
			"cwd":       cwd,
			"message": map[string]any{
				"role":    role,
				"content": []map[string]any{{"type": "text", "text": text}},
			},
		}
		raw, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, string(raw))
	}
	path := filepath.Join(root, "-repo", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestParseImportFlags(t *testing.T) {
	opts, code, done := parseFlags([]string{
		"import-sessions",
		"--source", "codex",
		"--since", "30d",
		"--root", "/tmp/one",
		"--root", "/tmp/two",
		"--limit", "7",
		"--dry-run",
		"--json",
	})
	if done || code != 0 {
		t.Fatalf("parseFlags failed: done=%v code=%d", done, code)
	}
	if len(opts.positional) != 1 || opts.positional[0] != "import-sessions" {
		t.Fatalf("positional = %v", opts.positional)
	}
	if opts.importSource != "codex" || opts.importSince != "30d" {
		t.Fatalf("unexpected import options: %+v", opts)
	}
	if len(opts.importRoots) != 2 || opts.importRoots[0] != "/tmp/one" || opts.importRoots[1] != "/tmp/two" {
		t.Fatalf("roots = %v", opts.importRoots)
	}
	if opts.modelsLimit != 7 || !opts.importDryRun || !opts.importJSON {
		t.Fatalf("limit/dry-run/json not parsed: %+v", opts)
	}

	if _, code, done := parseFlags([]string{"import-sessions", "--source", "unknown"}); !done || code != 1 {
		t.Fatal("invalid --source should be a usage error")
	}
	if _, code, done := parseFlags([]string{"import-sessions", "--since", "forever"}); !done || code != 1 {
		t.Fatal("invalid --since should be a usage error")
	}
	if !strings.Contains(helpText, "import-sessions") {
		t.Fatal("help text should document import-sessions")
	}
}

func TestParseSince(t *testing.T) {
	now := time.Now()
	since, err := parseSince("30d")
	if err != nil {
		t.Fatalf("parseSince(30d): %v", err)
	}
	if delta := now.Sub(since); delta < 29*24*time.Hour || delta > 31*24*time.Hour {
		t.Fatalf("30d window = %v", delta)
	}
	if _, err := parseSince("720h"); err != nil {
		t.Fatalf("parseSince(720h): %v", err)
	}
	if ts, err := parseSince("2026-01-01"); err != nil || ts.Year() != 2026 {
		t.Fatalf("parseSince(date) = %v, %v", ts, err)
	}
	if _, err := parseSince("soon"); err == nil {
		t.Fatal("invalid window should be rejected")
	}
}

func TestRunImportSessionsEndToEnd(t *testing.T) {
	root := t.TempDir()
	dataDir := t.TempDir()
	writeClaudeImportFixture(t, root, "claude-cli-1", "/repo/cli", "修复登录接口的参数校验", time.Now().UTC().Add(-time.Hour))

	opts := cliOptions{
		ov:           config.Overrides{},
		modelsLimit:  10,
		importSource: "claude",
		importRoots:  []string{root},
		importSince:  "30d",
	}
	if code := runImportSessions(nil, dataDir, opts); code != 0 {
		t.Fatalf("runImportSessions = %d", code)
	}

	list, err := session.ListSessions(dataDir, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("sessions = %d, want 1", len(list))
	}
	tree, err := session.Load(dataDir, list[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if tree.Source == nil || tree.Source.Kind != "claude-code" || tree.Source.OriginalID != "claude-cli-1" {
		t.Fatalf("source marker = %+v", tree.Source)
	}
	if len(tree.Order) != 3 {
		t.Fatalf("nodes = %d, want summary + 2 messages", len(tree.Order))
	}
	first := tree.Nodes[tree.Order[0]]
	if first == nil || first.Role != "summary" || !strings.Contains(first.Content, "[导入摘要]") {
		t.Fatalf("first node = %+v", first)
	}
	if !strings.Contains(first.Content, "修复登录接口的参数校验") {
		t.Fatalf("summary missing first user message:\n%s", first.Content)
	}

	// Re-running must not create duplicates.
	if code := runImportSessions(nil, dataDir, opts); code != 0 {
		t.Fatalf("second run = %d", code)
	}
	if again, _ := session.ListSessions(dataDir, "", 0); len(again) != 1 {
		t.Fatalf("second run duplicated sessions: %d", len(again))
	}
}

func TestRunImportSessionsDryRunAndErrors(t *testing.T) {
	root := t.TempDir()
	dataDir := t.TempDir()
	writeClaudeImportFixture(t, root, "claude-dry", "/repo/dry", "预览一下", time.Now().UTC().Add(-time.Hour))

	opts := cliOptions{
		modelsLimit:  5,
		importRoots:  []string{root},
		importSource: "claude",
		importDryRun: true,
	}
	if code := runImportSessions(nil, dataDir, opts); code != 0 {
		t.Fatalf("dry run = %d", code)
	}
	if list, _ := session.ListSessions(dataDir, "", 0); len(list) != 0 {
		t.Fatalf("dry run wrote %d sessions", len(list))
	}
	if _, err := os.Stat(filepath.Join(dataDir, "imports")); !os.IsNotExist(err) {
		t.Fatalf("dry run wrote imports dir: %v", err)
	}

	if code := runImportSessions([]string{"--help"}, dataDir, opts); code != 0 {
		t.Fatalf("help = %d", code)
	}
	if code := runImportSessions([]string{"bogus"}, dataDir, opts); code != 1 {
		t.Fatalf("unknown arg = %d, want 1", code)
	}
	opts.importSource = "nope"
	if code := runImportSessions(nil, dataDir, opts); code != 1 {
		t.Fatalf("bad source = %d, want 1", code)
	}
	opts.importSource = ""
	opts.importSince = "forever"
	if code := runImportSessions(nil, dataDir, opts); code != 1 {
		t.Fatalf("bad since = %d, want 1", code)
	}
}
