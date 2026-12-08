package session

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// MemoryRecord represents a searchable long-term memory entry stored in SQLite FTS5.
type MemoryRecord struct {
	ID         int64  `json:"id"`
	Scope      string `json:"scope"` // "project" | "global"
	ProjectKey string `json:"projectKey,omitempty"`
	Content    string `json:"content"`
	Tags       string `json:"tags,omitempty"`
	CreatedAt  int64  `json:"createdAt"`
}

// MemoryIndex provides zero-CGO SQLite FTS5 full-text search over long-term
// memories (backed by <dataDir>/memory/index.db).
type MemoryIndex struct {
	db *sql.DB
}

// OpenMemoryIndex opens or initializes the SQLite FTS5 memory index under dataDir.
func OpenMemoryIndex(dataDir string) (*MemoryIndex, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, fmt.Errorf("未设置 DataDir")
	}
	dir := filepath.Join(dataDir, "memory")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dir, "index.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := initMemorySchema(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &MemoryIndex{db: db}, nil
}

func initMemorySchema(db *sql.DB) error {
	stmts := []string{
		`PRAGMA journal_mode=WAL;`,
		`CREATE TABLE IF NOT EXISTS memories (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			scope TEXT NOT NULL,
			project_key TEXT NOT NULL DEFAULT '',
			content TEXT NOT NULL,
			norm_content TEXT NOT NULL,
			tags TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		);`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_memories_dedup ON memories(scope, project_key, norm_content);`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS memories_fts USING fts5(
			content,
			tags,
			content='memories',
			content_rowid='id',
			tokenize='unicode61'
		);`,
		`CREATE TRIGGER IF NOT EXISTS memories_ai AFTER INSERT ON memories BEGIN
			INSERT INTO memories_fts(rowid, content, tags) VALUES (new.id, new.content, new.tags);
		END;`,
		`CREATE TRIGGER IF NOT EXISTS memories_ad AFTER DELETE ON memories BEGIN
			INSERT INTO memories_fts(memories_fts, rowid, content, tags) VALUES('delete', old.id, old.content, old.tags);
		END;`,
		`CREATE TRIGGER IF NOT EXISTS memories_au AFTER UPDATE ON memories BEGIN
			INSERT INTO memories_fts(memories_fts, rowid, content, tags) VALUES('delete', old.id, old.content, old.tags);
			INSERT INTO memories_fts(rowid, content, tags) VALUES (new.id, new.content, new.tags);
		END;`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	return nil
}

// Close closes the underlying SQLite connection.
func (m *MemoryIndex) Close() error {
	if m == nil || m.db == nil {
		return nil
	}
	return m.db.Close()
}

func normalizeMemoryContent(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(s)), " "))
}

// Add inserts or updates a deduplicated memory entry.
func (m *MemoryIndex) Add(scope, cwd, content, tags string) error {
	if m == nil || m.db == nil {
		return nil
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return fmt.Errorf("记忆内容不能为空")
	}
	norm := normalizeMemoryContent(content)
	sc := strings.ToLower(strings.TrimSpace(scope))
	pKey := ""
	if sc != "global" && strings.TrimSpace(cwd) != "" {
		sc = "project"
		pKey = projectMemoryKey(cwd)
	} else {
		sc = "global"
	}
	now := time.Now().UnixMilli()
	_, err := m.db.Exec(
		`INSERT INTO memories(scope, project_key, content, norm_content, tags, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(scope, project_key, norm_content)
		 DO UPDATE SET content=excluded.content, tags=excluded.tags, created_at=excluded.created_at`,
		sc, pKey, content, norm, strings.TrimSpace(tags), now,
	)
	return err
}

func buildFTSQuery(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	var terms []string
	for _, f := range fields {
		clean := strings.Map(func(r rune) rune {
			if r == '"' || r == '*' || r == '(' || r == ')' || r == ':' || r == '^' || r == '-' {
				return ' '
			}
			return r
		}, f)
		clean = strings.TrimSpace(clean)
		if clean == "" {
			continue
		}
		terms = append(terms, `"`+clean+`"`)
	}
	return strings.Join(terms, " OR ")
}

// Search retrieves relevant project + global memories using SQLite FTS5 BM25
// ranking, falling back to substring LIKE matching for CJK or punctuation queries.
func (m *MemoryIndex) Search(cwd, query string, limit int) ([]MemoryRecord, error) {
	if m == nil || m.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}
	if limit > 50 {
		limit = 50
	}
	pKey := ""
	if strings.TrimSpace(cwd) != "" {
		pKey = projectMemoryKey(cwd)
	}
	q := strings.TrimSpace(query)
	if q == "" {
		rows, err := m.db.Query(
			`SELECT id, scope, project_key, content, tags, created_at
			 FROM memories
			 WHERE scope='global' OR (scope='project' AND project_key=?)
			 ORDER BY created_at DESC LIMIT ?`,
			pKey, limit,
		)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		return scanMemoryRows(rows)
	}

	if ftsQ := buildFTSQuery(q); ftsQ != "" {
		rows, err := m.db.Query(
			`SELECT m.id, m.scope, m.project_key, m.content, m.tags, m.created_at
			 FROM memories_fts f
			 JOIN memories m ON m.id = f.rowid
			 WHERE memories_fts MATCH ?
			   AND (m.scope='global' OR (m.scope='project' AND m.project_key=?))
			 ORDER BY bm25(memories_fts), m.created_at DESC
			 LIMIT ?`,
			ftsQ, pKey, limit,
		)
		if err == nil {
			recs, serr := scanMemoryRows(rows)
			_ = rows.Close()
			if serr == nil && len(recs) > 0 {
				return recs, nil
			}
		}
	}

	// Fallback: case-insensitive substring match (handles CJK bigrams and symbols).
	like := "%" + q + "%"
	rows, err := m.db.Query(
		`SELECT id, scope, project_key, content, tags, created_at
		 FROM memories
		 WHERE (scope='global' OR (scope='project' AND project_key=?))
		   AND (content LIKE ? OR tags LIKE ?)
		 ORDER BY created_at DESC LIMIT ?`,
		pKey, like, like, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanMemoryRows(rows)
}

// Clear removes indexed memories for "project", "global", or "all".
func (m *MemoryIndex) Clear(cwd, scope string) error {
	if m == nil || m.db == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "global":
		_, err := m.db.Exec(`DELETE FROM memories WHERE scope='global'`)
		return err
	case "all":
		pKey := ""
		if strings.TrimSpace(cwd) != "" {
			pKey = projectMemoryKey(cwd)
		}
		_, err := m.db.Exec(`DELETE FROM memories WHERE scope='global' OR (scope='project' AND project_key=?)`, pKey)
		return err
	default:
		if strings.TrimSpace(cwd) == "" {
			return nil
		}
		_, err := m.db.Exec(`DELETE FROM memories WHERE scope='project' AND project_key=?`, projectMemoryKey(cwd))
		return err
	}
}

func scanMemoryRows(rows *sql.Rows) ([]MemoryRecord, error) {
	var out []MemoryRecord
	for rows.Next() {
		var r MemoryRecord
		if err := rows.Scan(&r.ID, &r.Scope, &r.ProjectKey, &r.Content, &r.Tags, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SearchPersistentMemory is a convenience wrapper opening the FTS5 index for a
// one-shot query and closing it cleanly.
func SearchPersistentMemory(dataDir, cwd, query string, limit int) ([]MemoryRecord, error) {
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		return nil, err
	}
	defer idx.Close()
	return idx.Search(cwd, query, limit)
}
