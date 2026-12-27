package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func saveTestSession(t *testing.T, dataDir, cwd, title, content string) *Tree {
	t.Helper()
	tr := NewTree(cwd)
	tr.Title = title
	tr.Append("user", content, "", 0)
	tr.Append("assistant", "已处理："+content, "", 0)
	if err := tr.Save(dataDir); err != nil {
		t.Fatalf("Save: %v", err)
	}
	return tr
}

func TestListSessionsWritesAndReusesSummaryCache(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	for i := 0; i < 5; i++ {
		saveTestSession(t, dataDir, cwd, fmt.Sprintf("会话 %d", i), fmt.Sprintf("needle-%d 内容", i))
	}
	list, err := ListSessions(dataDir, cwd, 0)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(list) != 5 {
		t.Fatalf("sessions = %d, want 5", len(list))
	}
	entries, err := os.ReadDir(filepath.Join(dataDir, "sessions", ".summaries"))
	if err != nil {
		t.Fatalf("read summaries dir: %v", err)
	}
	if len(entries) != 5 {
		t.Fatalf("summary cache entries = %d, want 5", len(entries))
	}
	// Second pass must return identical metadata from the sidecars.
	again, err := ListSessions(dataDir, cwd, 0)
	if err != nil {
		t.Fatalf("ListSessions second pass: %v", err)
	}
	if len(again) != len(list) {
		t.Fatalf("second pass sessions = %d, want %d", len(again), len(list))
	}
	// A cwd filter with no matches excludes everything.
	if other, _ := ListSessions(dataDir, t.TempDir(), 0); len(other) != 0 {
		t.Fatalf("cwd filter leaked %d sessions", len(other))
	}
}

func TestSearchSessionsMatchesContentAndTitle(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	alpha := saveTestSession(t, dataDir, cwd, "数据库迁移", "我们在项目中使用 pnpm 管理依赖")
	beta := saveTestSession(t, dataDir, cwd, "前端构建", "npm run build 的耗时分析")
	saveTestSession(t, dataDir, cwd, "其他", "与关键词无关的对话")

	hits, err := SearchSessions(dataDir, cwd, "pnpm", 10)
	if err != nil {
		t.Fatalf("SearchSessions: %v", err)
	}
	if len(hits) != 1 || hits[0].ID != alpha.ID {
		t.Fatalf("content search = %+v, want only %s", hits, alpha.ID)
	}
	if !strings.Contains(hits[0].Snippet, "pnpm") {
		t.Errorf("snippet = %q, want match context", hits[0].Snippet)
	}

	hits, err = SearchSessions(dataDir, cwd, "前端", 10)
	if err != nil {
		t.Fatalf("SearchSessions title: %v", err)
	}
	if len(hits) != 1 || hits[0].ID != beta.ID {
		t.Fatalf("title search = %+v, want %s", hits, beta.ID)
	}

	// Other workspace is excluded when a cwd filter is supplied.
	if hits, _ := SearchSessions(dataDir, t.TempDir(), "pnpm", 10); len(hits) != 0 {
		t.Fatalf("cwd filter leaked %d hits", len(hits))
	}
	// Empty query behaves like ListSessions.
	if hits, _ := SearchSessions(dataDir, cwd, "", 10); len(hits) != 3 {
		t.Fatalf("empty query hits = %d, want 3", len(hits))
	}
}

func TestSearchSessionsInvalidatesChangedSession(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	tr := saveTestSession(t, dataDir, cwd, "配置", "初始内容")
	if _, err := SearchSessions(dataDir, cwd, "初始内容", 10); err != nil {
		t.Fatalf("initial search: %v", err)
	}
	// Give the session a distinct size and content, then ensure the stale
	// sidecar is discarded.
	tr.Append("user", "新增了 unique-marker-xyz 段落", "", 0)
	if err := tr.Save(dataDir); err != nil {
		t.Fatalf("re-save: %v", err)
	}
	hits, err := SearchSessions(dataDir, cwd, "unique-marker-xyz", 10)
	if err != nil {
		t.Fatalf("search after change: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("hits = %d, want 1 after cache invalidation", len(hits))
	}
}

func TestSearchSessionsHundredSessions(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	for i := 0; i < 100; i++ {
		saveTestSession(t, dataDir, cwd, fmt.Sprintf("批量会话 %03d", i), fmt.Sprintf("批量内容 marker-%03d", i))
	}
	if _, err := ListSessions(dataDir, cwd, 0); err != nil {
		t.Fatalf("warm cache: %v", err)
	}
	hits, err := SearchSessions(dataDir, cwd, "marker-077", 10)
	if err != nil {
		t.Fatalf("SearchSessions: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("hits = %d, want 1 across 100 sessions", len(hits))
	}
	if hits[0].NodeCount != 2 {
		t.Errorf("nodeCount = %d, want 2", hits[0].NodeCount)
	}
}

func TestSearchSessionsBilingualTokenMatching(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	target := saveTestSession(t, dataDir, cwd, "数据库排查", "修复 PostgreSQL 连接池超时问题并补充重试")
	saveTestSession(t, dataDir, cwd, "样式调整", "优化按钮间距和字体大小")

	hits, err := SearchSessions(dataDir, cwd, "PostgreSQL 连接池怎么修", 10)
	if err != nil {
		t.Fatalf("SearchSessions bilingual: %v", err)
	}
	if len(hits) == 0 || hits[0].ID != target.ID {
		t.Fatalf("expected %s first for bilingual query, got %+v", target.ID, hits)
	}
}
