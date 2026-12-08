package session

import (
	"path/filepath"
	"testing"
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
