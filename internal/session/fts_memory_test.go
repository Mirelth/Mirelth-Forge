package session

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMemoryIndexFTS5AndDedup(t *testing.T) {
	dataDir := t.TempDir()
	cwd := filepath.Join(dataDir, "proj-a")
	otherCwd := filepath.Join(dataDir, "proj-b")

	if _, err := AppendPersistentMemory(dataDir, cwd, "project", "Always run go test -race before merge"); err != nil {
		t.Fatalf("AppendPersistentMemory project: %v", err)
	}
	// Duplicate entry with different whitespace/casing should deduplicate in SQLite index.
	if _, err := AppendPersistentMemory(dataDir, cwd, "project", "always run   go test -race before merge"); err != nil {
		t.Fatalf("AppendPersistentMemory dup: %v", err)
	}
	if _, err := AppendPersistentMemory(dataDir, cwd, "global", "全局偏好：中文简洁回答"); err != nil {
		t.Fatalf("AppendPersistentMemory global: %v", err)
	}
	if _, err := AppendPersistentMemory(dataDir, otherCwd, "project", "Secret convention for proj-b only"); err != nil {
		t.Fatalf("AppendPersistentMemory other: %v", err)
	}

	// English FTS5 BM25 query
	hits, err := SearchPersistentMemory(dataDir, cwd, "race merge", 10)
	if err != nil {
		t.Fatalf("SearchPersistentMemory: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("expected 1 deduplicated hit for proj-a, got %d: %+v", len(hits), hits)
	}

	// CJK fallback query
	cjkHits, err := SearchPersistentMemory(dataDir, cwd, "中文简洁", 10)
	if err != nil {
		t.Fatalf("SearchPersistentMemory CJK: %v", err)
	}
	if len(cjkHits) != 1 || cjkHits[0].Scope != "global" {
		t.Fatalf("expected 1 global CJK hit, got %+v", cjkHits)
	}

	// Project isolation: proj-b memory must not appear when querying from proj-a
	isoHits, err := SearchPersistentMemory(dataDir, cwd, "proj-b", 10)
	if err != nil {
		t.Fatalf("SearchPersistentMemory isolation: %v", err)
	}
	if len(isoHits) != 0 {
		t.Fatalf("expected project isolation, got %+v", isoHits)
	}
}

func TestSessionTreeStatePersistence(t *testing.T) {
	dataDir := t.TempDir()
	tr := NewTree(filepath.Join(dataDir, "work"))
	tr.Append("user", "hello", "", 0)
	tr.SetState(SessionState{
		Mode:        "build",
		Todos:       []SavedTodo{{ID: "t1", Content: "write tests", Status: "in_progress"}},
		OutputFiles: map[string]string{"out-1": "/tmp/out-1.log"},
		Tainted:     true,
		TaintSource: "web_fetch",
	})
	if err := tr.Save(dataDir); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := Load(dataDir, tr.ID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	st, ok := loaded.GetState()
	if !ok {
		t.Fatal("expected persisted SessionState after Load")
	}
	if st.Mode != "build" || !st.Tainted || st.TaintSource != "web_fetch" || len(st.Todos) != 1 || st.OutputFiles["out-1"] != "/tmp/out-1.log" {
		t.Fatalf("unexpected restored state: %+v", st)
	}
}

func TestMemoryLifecycleExpiryDecayAndTouch(t *testing.T) {
	dataDir := t.TempDir()
	cwd := filepath.Join(dataDir, "proj")

	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	if err := idx.Add("project", cwd, "prefer table-driven tests", "tests"); err != nil {
		t.Fatal(err)
	}
	if err := idx.Add("project", cwd, "prefer   table-driven tests", "tests"); err != nil {
		t.Fatal(err)
	}
	recs, err := idx.Search(cwd, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 {
		t.Fatalf("dedup failed, got %d records", len(recs))
	}
	if recs[0].UseCount == 0 || recs[0].LastUsedAt == 0 {
		t.Fatalf("search should touch the record: %+v", recs[0])
	}

	// Expired entries disappear from results.
	if _, err := idx.db.Exec(`UPDATE memories SET expires_at=? WHERE id=?`, 1, recs[0].ID); err != nil {
		t.Fatal(err)
	}
	recs, err = idx.Search(cwd, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 0 {
		t.Fatalf("expired memory should be filtered, got %+v", recs)
	}

	now := int64(100 * 24 * 60 * 60 * 1000)
	fresh := MemoryDecayFactor(now, 0, now)
	old := MemoryDecayFactor(0, 0, now)
	if fresh != 1 || old < 0.25 || old > 0.3 {
		t.Fatalf("unexpected decay factors: fresh=%v old=%v", fresh, old)
	}
	if MemoryDecayFactor(now-60_000, now, now) != 1 {
		t.Fatal("recently used memory must not decay")
	}
}

func TestMemorySchemaMigratesOldIndex(t *testing.T) {
	dataDir := t.TempDir()
	dir := filepath.Join(dataDir, "memory")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	old := `CREATE TABLE memories (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		scope TEXT NOT NULL,
		project_key TEXT NOT NULL DEFAULT '',
		content TEXT NOT NULL,
		norm_content TEXT NOT NULL,
		tags TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL
	);`
	if _, err := db.Exec(old); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO memories(scope, project_key, content, norm_content, tags, created_at)
		VALUES('global','','legacy fact','legacy fact','',123)`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	for _, col := range []string{"importance", "last_used_at", "use_count", "expires_at"} {
		ok, err := memoryColumnExists(idx.db, col)
		if err != nil || !ok {
			t.Fatalf("column %s missing after migration (err=%v)", col, err)
		}
	}
	recs, err := idx.Search(filepath.Join(dataDir, "proj"), "legacy", 5)
	if err != nil || len(recs) != 1 || recs[0].Importance != 1 {
		t.Fatalf("legacy record not readable after migration: recs=%+v err=%v", recs, err)
	}
}

func TestSearchPersistentMemoryRelatedDecayAndSingleTouch(t *testing.T) {
	dataDir := t.TempDir()
	proj := filepath.Join(dataDir, "proj")
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.Add("project", proj, "部署策略 使用蓝绿发布", ""); err != nil {
		t.Fatal(err)
	}
	if err := idx.Add("project", proj, "部署策略 优先灰度验证", ""); err != nil {
		t.Fatal(err)
	}
	oldMs := time.Now().Add(-90 * 24 * time.Hour).UnixMilli()
	if _, err := idx.db.Exec(`UPDATE memories SET created_at=?, last_used_at=? WHERE content LIKE '%蓝绿%'`, oldMs, oldMs); err != nil {
		t.Fatal(err)
	}
	idx.Close()

	recs, err := SearchPersistentMemoryRelated(dataDir, proj, "部署策略 deployment", 5)
	if err != nil {
		t.Fatalf("SearchPersistentMemoryRelated: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("expected 2 records, got %d", len(recs))
	}
	if !strings.Contains(recs[0].Content, "灰度") {
		t.Fatalf("expected fresh record to rank first after millisecond decay, got %q", recs[0].Content)
	}
	for _, r := range recs {
		if r.UseCount != 1 {
			t.Fatalf("expected single touch (use_count=1), got %d for %q", r.UseCount, r.Content)
		}
	}
}
