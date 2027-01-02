package session

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

// MemoryRecord represents a searchable long-term memory entry stored in SQLite FTS5.
type MemoryRecord struct {
	ID         int64   `json:"id"`
	Scope      string  `json:"scope"` // "project" | "global"
	ProjectKey string  `json:"projectKey,omitempty"`
	Content    string  `json:"content"`
	Tags       string  `json:"tags,omitempty"`
	CreatedAt  int64   `json:"createdAt"`
	Importance float64 `json:"importance,omitempty"`
	LastUsedAt int64   `json:"lastUsedAt,omitempty"`
	UseCount   int     `json:"useCount,omitempty"`
	ExpiresAt  int64   `json:"expiresAt,omitempty"`
	rank       float64
}

// MemoryIndex provides zero-CGO SQLite FTS5 full-text search over long-term
// memories (backed by <dataDir>/memory/index.db).
type MemoryIndex struct {
	db      *sql.DB
	dataDir string
}

// memorySchemaMu serializes in-process schema creation; see OpenMemoryIndex.
var memorySchemaMu sync.Mutex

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
	// Serialize in-process schema initialization: a background extraction writer
	// and a recall reader can open the same new index concurrently.
	memorySchemaMu.Lock()
	err = initMemorySchema(db)
	memorySchemaMu.Unlock()
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &MemoryIndex{db: db, dataDir: dataDir}, nil
}

// memorySchemaVersion is stamped into PRAGMA user_version once the v3 schema is
// in place (Go-side hybrid tokenizer indexed through fts_content / fts_tags).
// Openers that see the current version skip DDL entirely, so a background
// writer and a recall reader can open the index concurrently.
const memorySchemaVersion = 3

func initMemorySchema(db *sql.DB) error {
	// busy_timeout is connection-scoped, not schema state, so it must apply on
	// every open even when the schema shortcut below skips the DDL.
	_, _ = db.Exec(`PRAGMA busy_timeout=5000`)
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err == nil && version >= memorySchemaVersion {
		// The core v3 schema is present; ensure the idempotent v4 embedding
		// tables/triggers exist (kept out of user_version to preserve the v3
		// migration contract expected by existing v3 fixtures).
		return ensureMemoryEmbeddingSchema(db)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=WAL;`); err != nil {
		// A concurrent opener already holds the database; WAL is a persistent
		// file property, so keep the existing mode.
	}
	for _, s := range []string{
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
	} {
		if err := execMemoryDDL(db, s); err != nil {
			return err
		}
	}
	// v2 added lifecycle columns and v3 adds the tokenized FTS columns. ALTER
	// TABLE is not idempotent, so check first; this also upgrades v1 indexes.
	for _, col := range []struct {
		name string
		ddl  string
	}{
		{"importance", `ALTER TABLE memories ADD COLUMN importance REAL NOT NULL DEFAULT 1.0`},
		{"last_used_at", `ALTER TABLE memories ADD COLUMN last_used_at INTEGER NOT NULL DEFAULT 0`},
		{"use_count", `ALTER TABLE memories ADD COLUMN use_count INTEGER NOT NULL DEFAULT 0`},
		{"expires_at", `ALTER TABLE memories ADD COLUMN expires_at INTEGER NOT NULL DEFAULT 0`},
		{"fts_content", `ALTER TABLE memories ADD COLUMN fts_content TEXT NOT NULL DEFAULT ''`},
		{"fts_tags", `ALTER TABLE memories ADD COLUMN fts_tags TEXT NOT NULL DEFAULT ''`},
	} {
		ok, err := memoryColumnExists(db, col.name)
		if err != nil {
			return err
		}
		if !ok {
			if err := execMemoryDDL(db, col.ddl); err != nil {
				return err
			}
		}
	}
	// Drop pre-v3 FTS triggers/table before rewriting the tokenized columns so
	// the backfill UPDATE below does not fire stale triggers.
	for _, s := range []string{
		`DROP TRIGGER IF EXISTS memories_ai;`,
		`DROP TRIGGER IF EXISTS memories_ad;`,
		`DROP TRIGGER IF EXISTS memories_au;`,
		`DROP TABLE IF EXISTS memories_fts;`,
	} {
		if err := execMemoryDDL(db, s); err != nil {
			return err
		}
	}
	if err := backfillMemoryFTS(db); err != nil {
		return err
	}
	for _, s := range []string{
		`CREATE VIRTUAL TABLE memories_fts USING fts5(
			fts_content,
			fts_tags,
			content='memories',
			content_rowid='id',
			tokenize='unicode61'
		);`,
		`CREATE TRIGGER memories_ai AFTER INSERT ON memories BEGIN
			INSERT INTO memories_fts(rowid, fts_content, fts_tags) VALUES (new.id, new.fts_content, new.fts_tags);
		END;`,
		`CREATE TRIGGER memories_ad AFTER DELETE ON memories BEGIN
			INSERT INTO memories_fts(memories_fts, rowid, fts_content, fts_tags) VALUES('delete', old.id, old.fts_content, old.fts_tags);
		END;`,
		`CREATE TRIGGER memories_au AFTER UPDATE ON memories BEGIN
			INSERT INTO memories_fts(memories_fts, rowid, fts_content, fts_tags) VALUES('delete', old.id, old.fts_content, old.fts_tags);
			INSERT INTO memories_fts(rowid, fts_content, fts_tags) VALUES (new.id, new.fts_content, new.fts_tags);
		END;`,
		`INSERT INTO memories_fts(memories_fts) VALUES('rebuild');`,
	} {
		if err := execMemoryDDL(db, s); err != nil {
			return err
		}
	}
	if err := ensureMemoryEmbeddingSchema(db); err != nil {
		return err
	}
	return execMemoryDDL(db, fmt.Sprintf(`PRAGMA user_version = %d`, memorySchemaVersion))
}

// ensureMemoryEmbeddingSchema installs the idempotent dense-vector persistence
// tables (per-memory embeddings + query-vector cache) and invalidation triggers.
// It runs on every open so v3 indexes created before vector persistence gain
// the tables without changing user_version.
func ensureMemoryEmbeddingSchema(db *sql.DB) error {
	for _, s := range []string{
		`CREATE TABLE IF NOT EXISTS memory_embeddings (
			memory_id INTEGER PRIMARY KEY,
			model TEXT NOT NULL,
			dim INTEGER NOT NULL,
			vector BLOB NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS memory_query_embeddings (
			model TEXT NOT NULL,
			query_hash TEXT NOT NULL,
			dim INTEGER NOT NULL,
			vector BLOB NOT NULL,
			updated_at INTEGER NOT NULL,
			PRIMARY KEY (model, query_hash)
		);`,
		`CREATE TRIGGER IF NOT EXISTS memories_embedding_ad AFTER DELETE ON memories BEGIN
			DELETE FROM memory_embeddings WHERE memory_id = old.id;
		END;`,
		`CREATE TRIGGER IF NOT EXISTS memories_embedding_au AFTER UPDATE OF content, norm_content, tags ON memories BEGIN
			DELETE FROM memory_embeddings WHERE memory_id = old.id;
		END;`,
	} {
		if err := execMemoryDDL(db, s); err != nil {
			return err
		}
	}
	return nil
}

// backfillMemoryFTS tokenizes every existing row with tokenizeForFTS so v1/v2
// indexes upgrade in place without losing records. Triggers are absent while
// this runs, so the updates cannot touch the (newly dropped) FTS index.
func backfillMemoryFTS(db *sql.DB) error {
	rows, err := db.Query(`SELECT id, content, tags FROM memories`)
	if err != nil {
		return err
	}
	type rowFTS struct {
		id      int64
		content string
		tags    string
	}
	var pending []rowFTS
	for rows.Next() {
		var r rowFTS
		if err := rows.Scan(&r.id, &r.content, &r.tags); err != nil {
			_ = rows.Close()
			return err
		}
		pending = append(pending, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(pending) == 0 {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`UPDATE memories SET fts_content=?, fts_tags=? WHERE id=?`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	for _, r := range pending {
		if _, err := stmt.Exec(tokenizeForFTS(r.content), tokenizeForFTS(r.tags), r.id); err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			return err
		}
	}
	if err := stmt.Close(); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// execMemoryDDL retries schema statements that lose a lock race with another
// opener. WAL readers never block writers, but DDL still takes a write lock.
func execMemoryDDL(db *sql.DB, stmt string) error {
	var err error
	for attempt := 0; attempt < 4; attempt++ {
		if _, err = db.Exec(stmt); err == nil {
			return nil
		}
		low := strings.ToLower(err.Error())
		if !strings.Contains(low, "locked") && !strings.Contains(low, "busy") {
			return err
		}
		time.Sleep(time.Duration(50*(attempt+1)) * time.Millisecond)
	}
	return err
}

func memoryColumnExists(db *sql.DB, name string) (bool, error) {
	rows, err := db.Query(`PRAGMA table_info(memories)`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var colName, colType string
		var notNull, pk int
		var dflt any
		if err := rows.Scan(&cid, &colName, &colType, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if strings.EqualFold(colName, name) {
			return true, nil
		}
	}
	return false, rows.Err()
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
	_, _, err := m.AddWithOptions(cwd, MemoryCandidate{Scope: scope, Content: content, Tags: tags})
	return err
}

func normalizeMemoryScope(scope, cwd string) (string, string) {
	sc := strings.ToLower(strings.TrimSpace(scope))
	pKey := ""
	if sc != "global" && strings.TrimSpace(cwd) != "" {
		return "project", projectMemoryKey(cwd)
	}
	return "global", pKey
}

func mergeMemoryTags(a, b string) string {
	seen := map[string]bool{}
	var out []string
	for _, part := range strings.Split(a+","+b, ",") {
		t := strings.TrimSpace(part)
		if t == "" || seen[strings.ToLower(t)] {
			continue
		}
		seen[strings.ToLower(t)] = true
		out = append(out, t)
	}
	return strings.Join(out, ",")
}

// AddWithOptions merges a candidate into the index. Near-duplicate statements in
// the same scope are consolidated (longer content wins, tags union, importance
// raised) instead of creating parallel rows; a brand-new statement is inserted
// with its lifecycle metadata.
func (m *MemoryIndex) AddWithOptions(cwd string, c MemoryCandidate) (MemoryRecord, bool, error) {
	var rec MemoryRecord
	if m == nil || m.db == nil {
		return rec, false, nil
	}
	content := strings.TrimSpace(c.Content)
	if content == "" {
		return rec, false, fmt.Errorf("记忆内容不能为空")
	}
	sc, pKey := normalizeMemoryScope(c.Scope, cwd)
	importance := c.Importance
	if importance <= 0 {
		importance = 1
	}
	if importance > 2.5 {
		importance = 2.5
	}
	now := time.Now().UnixMilli()

	rows, err := m.db.Query(
		`SELECT id, scope, project_key, content, tags, created_at, importance, last_used_at, use_count, expires_at
		 FROM memories WHERE scope=? AND project_key=? ORDER BY created_at DESC LIMIT 300`,
		sc, pKey,
	)
	if err != nil {
		return rec, false, err
	}
	var existing []MemoryRecord
	for rows.Next() {
		var r MemoryRecord
		if err := rows.Scan(&r.ID, &r.Scope, &r.ProjectKey, &r.Content, &r.Tags, &r.CreatedAt,
			&r.Importance, &r.LastUsedAt, &r.UseCount, &r.ExpiresAt); err != nil {
			_ = rows.Close()
			return rec, false, err
		}
		existing = append(existing, r)
	}
	if err := rows.Close(); err != nil {
		return rec, false, err
	}
	if err := rows.Err(); err != nil {
		return rec, false, err
	}

	bestIdx, bestSim := -1, 0.0
	for i := range existing {
		if shouldMergeMemory(existing[i].Content, content) {
			// Prefer the most recently created overlapping row.
			if bestIdx < 0 {
				bestIdx = i
				bestSim = 1
			}
			continue
		}
		if !memoryPolarityCompatible(existing[i].Content, content) {
			continue
		}
		if sim := MemorySimilarity(existing[i].Content, content); sim > bestSim {
			bestSim, bestIdx = sim, i
		}
	}
	if bestIdx >= 0 && bestSim >= 0.65 {
		old := existing[bestIdx]
		merged := old.Content
		replaced := c.Domain == "decision" && normalizeMemoryContent(content) != normalizeMemoryContent(old.Content)
		if replaced || len(content) > len(strings.TrimSpace(old.Content)) {
			merged = content
		}
		createdAt := old.CreatedAt
		if replaced {
			// A newer decision replaces the old one and refreshes its recency so
			// decay does not rank the retired wording above the current decision.
			createdAt = now
		}
		imp := old.Importance
		if importance > imp {
			imp = importance
		}
		expires := old.ExpiresAt
		if c.ExpiresAt > expires {
			expires = c.ExpiresAt
		}
		tags := mergeMemoryTags(old.Tags, c.Tags)
		mergedNorm := normalizeMemoryContent(merged)
		// The merged content can normalize to another existing row's key
		// (e.g. a shorter near-duplicate already present). Merge into that row
		// instead of tripping the UNIQUE(scope, project_key, norm_content) index.
		var conflictID int64
		if err := m.db.QueryRow(
			`SELECT id FROM memories WHERE scope=? AND project_key=? AND norm_content=? AND id<>? LIMIT 1`,
			sc, pKey, mergedNorm, old.ID,
		).Scan(&conflictID); err == nil && conflictID > 0 {
			if _, err := m.db.Exec(`DELETE FROM memories WHERE id=?`, old.ID); err != nil {
				return rec, false, err
			}
			if _, err := m.db.Exec(
				`UPDATE memories SET content=?, tags=?, fts_content=?, fts_tags=?, importance=MAX(importance, ?), expires_at=MAX(expires_at, ?), created_at=? WHERE id=?`,
				merged, tags, tokenizeForFTS(merged), tokenizeForFTS(tags), imp, expires, createdAt, conflictID,
			); err != nil {
				return rec, false, err
			}
			prevContent := old.Content
			old.ID = conflictID
			old.Content = merged
			old.Tags = tags
			old.Importance = imp
			old.ExpiresAt = expires
			old.CreatedAt = createdAt
			m.replaceMarkdownMemory(cwd, sc, prevContent, merged)
			return old, true, nil
		}
		if _, err := m.db.Exec(
			`UPDATE memories SET content=?, norm_content=?, tags=?, fts_content=?, fts_tags=?, importance=?, expires_at=?, created_at=? WHERE id=?`,
			merged, mergedNorm, tags, tokenizeForFTS(merged), tokenizeForFTS(tags), imp, expires, createdAt, old.ID,
		); err != nil {
			return rec, false, err
		}
		if normalizeMemoryContent(old.Content) != mergedNorm {
			m.replaceMarkdownMemory(cwd, sc, old.Content, merged)
		}
		old.Content = merged
		old.Tags = tags
		old.Importance = imp
		old.ExpiresAt = expires
		old.CreatedAt = createdAt
		return old, true, nil
	}

	norm := normalizeMemoryContent(content)
	trimmedTags := strings.TrimSpace(c.Tags)
	res, err := m.db.Exec(
		`INSERT INTO memories(scope, project_key, content, norm_content, tags, created_at, importance, expires_at, fts_content, fts_tags)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(scope, project_key, norm_content)
		 DO UPDATE SET content=excluded.content, tags=excluded.tags,
		               fts_content=excluded.fts_content, fts_tags=excluded.fts_tags,
		               importance=MAX(memories.importance, excluded.importance),
		               expires_at=MAX(memories.expires_at, excluded.expires_at)`,
		sc, pKey, content, norm, trimmedTags, now, importance, c.ExpiresAt, tokenizeForFTS(content), tokenizeForFTS(trimmedTags),
	)
	if err != nil {
		return rec, false, err
	}
	id, _ := res.LastInsertId()
	return MemoryRecord{
		ID:         id,
		Scope:      sc,
		ProjectKey: pKey,
		Content:    content,
		Tags:       strings.TrimSpace(c.Tags),
		CreatedAt:  now,
		Importance: importance,
		ExpiresAt:  c.ExpiresAt,
	}, false, nil
}

// memoryMarkdownFile resolves the Markdown mirror file for a scope.
func (m *MemoryIndex) memoryMarkdownFile(cwd, scope string) string {
	if m == nil || strings.TrimSpace(m.dataDir) == "" {
		return ""
	}
	gPath, pPath := MemoryPaths(m.dataDir, cwd)
	if scope == "global" {
		return gPath
	}
	return pPath
}

// memoryMarkdownEntry extracts the bullet text from "- [timestamp] entry".
func memoryMarkdownEntry(line string) (string, bool) {
	trim := strings.TrimSpace(line)
	if !strings.HasPrefix(trim, "- [") {
		return "", false
	}
	idx := strings.Index(trim, "] ")
	if idx < 0 {
		return "", false
	}
	return strings.TrimSpace(trim[idx+2:]), true
}

// removeMarkdownMemories deletes matching bullet lines from the Markdown mirror
// so ApplySupersedes and Consolidate keep SQLite and *.md in sync.
func (m *MemoryIndex) removeMarkdownMemories(cwd, scope string, targets []string) {
	path := m.memoryMarkdownFile(cwd, scope)
	if path == "" || len(targets) == 0 {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	norms := make([]string, 0, len(targets))
	for _, t := range targets {
		if n := normalizeMemoryContent(t); n != "" {
			norms = append(norms, n)
		}
	}
	lines := strings.Split(string(raw), "\n")
	kept := make([]string, 0, len(lines))
	changed := false
	for _, line := range lines {
		entry, ok := memoryMarkdownEntry(line)
		if !ok {
			kept = append(kept, line)
			continue
		}
		en := normalizeMemoryContent(entry)
		drop := false
		for _, n := range norms {
			if en == n || (utf8.RuneCountInString(n) >= 10 && strings.Contains(en, n)) {
				drop = true
				break
			}
		}
		if drop {
			changed = true
			continue
		}
		kept = append(kept, line)
	}
	if !changed {
		return
	}
	out := strings.Join(kept, "\n")
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	_ = writeFileAtomic(path, []byte(out), 0o600)
}

// replaceMarkdownMemory updates the mirror line for a merged memory, dropping
// the old line when the new wording is already present (dedup).
func (m *MemoryIndex) replaceMarkdownMemory(cwd, scope, oldContent, newContent string) {
	path := m.memoryMarkdownFile(cwd, scope)
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	oldNorm := normalizeMemoryContent(oldContent)
	newNorm := normalizeMemoryContent(newContent)
	if oldNorm == newNorm {
		return
	}
	lines := strings.Split(string(raw), "\n")
	hasNew := false
	for _, line := range lines {
		if entry, ok := memoryMarkdownEntry(line); ok && normalizeMemoryContent(entry) == newNorm {
			hasNew = true
			break
		}
	}
	changed := false
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		entry, ok := memoryMarkdownEntry(line)
		if !ok || normalizeMemoryContent(entry) != oldNorm {
			out = append(out, line)
			continue
		}
		changed = true
		if hasNew {
			continue
		}
		prefix := line[:strings.Index(line, "] ")+2]
		out = append(out, prefix+newContent)
	}
	if !changed {
		return
	}
	text := strings.Join(out, "\n")
	_ = writeFileAtomic(path, []byte(text), 0o600)
}

// memoryMaxSupersedesPerCandidate caps how many rows one extracted item may
// retire, so a broad model-supplied target cannot sweep a whole scope.
const memoryMaxSupersedesPerCandidate = 3

// ApplySupersedes retires rows that a new candidate replaces. Only an exact
// normalized match (or a long verbatim quotation contained in a longer row)
// qualifies, matching stays inside the candidate's own scope, and a preference
// row is only retired by a preference with strictly higher importance.
func (m *MemoryIndex) ApplySupersedes(cwd string, c MemoryCandidate, targets []string) (int, error) {
	if m == nil || m.db == nil || len(targets) == 0 {
		return 0, nil
	}
	sc, pKey := normalizeMemoryScope(c.Scope, cwd)
	own := normalizeMemoryContent(c.Content)
	candidatePref := memoryIsPreference(c.Domain, c.Tags)
	weight := c.Importance
	if weight <= 0 {
		weight = 1
	}
	deleted := 0
	for _, target := range targets {
		if deleted >= memoryMaxSupersedesPerCandidate {
			break
		}
		norm := normalizeMemoryContent(target)
		if norm == "" || norm == own {
			continue
		}
		longEnough := utf8.RuneCountInString(norm) >= 10
		rows, err := m.db.Query(
			`SELECT id, scope, content, tags, importance FROM memories
			 WHERE scope=? AND project_key=?`,
			sc, pKey,
		)
		if err != nil {
			return deleted, err
		}
		type supersededRow struct {
			id      int64
			scope   string
			content string
		}
		var matched []supersededRow
		for rows.Next() {
			var id int64
			var scope, content, tags string
			var importance float64
			if err := rows.Scan(&id, &scope, &content, &tags, &importance); err != nil {
				_ = rows.Close()
				return deleted, err
			}
			existing := normalizeMemoryContent(content)
			match := existing == norm || (longEnough && strings.Contains(existing, norm))
			if !match {
				continue
			}
			if memoryIsPreference("", tags) {
				if !candidatePref || weight <= importance {
					continue
				}
			}
			matched = append(matched, supersededRow{id: id, scope: scope, content: content})
		}
		if err := rows.Close(); err != nil {
			return deleted, err
		}
		removedByScope := map[string][]string{}
		for _, row := range matched {
			if deleted >= memoryMaxSupersedesPerCandidate {
				break
			}
			if _, err := m.db.Exec(`DELETE FROM memories WHERE id=?`, row.id); err != nil {
				return deleted, err
			}
			removedByScope[row.scope] = append(removedByScope[row.scope], row.content)
			deleted++
		}
		for scope, removed := range removedByScope {
			m.removeMarkdownMemories(cwd, scope, removed)
		}
	}
	return deleted, nil
}

// memoryIsPreference reports whether a domain or tag list marks a preference.
func memoryIsPreference(domain, tags string) bool {
	if domain == "preference" {
		return true
	}
	return strings.Contains(strings.ToLower(tags), "preference")
}

// ConsolidateReport summarizes one index tidy pass.
type ConsolidateReport struct {
	Duplicates int
	Expired    int
	Decayed    int
}

// Consolidate performs the incremental maintenance step: expired rows are
// removed, a project row that merely duplicates a global row is dropped, and
// very old unused low-importance rows decay away. Bounded to the rows visible
// to this project plus global memory.
func (m *MemoryIndex) Consolidate(cwd string) (ConsolidateReport, error) {
	var rep ConsolidateReport
	if m == nil || m.db == nil {
		return rep, nil
	}
	pKey := ""
	if strings.TrimSpace(cwd) != "" {
		pKey = projectMemoryKey(cwd)
	}
	now := time.Now().UnixMilli()

	rows, err := m.db.Query(
		`SELECT id, scope, project_key, content, tags, created_at, importance, last_used_at, use_count, expires_at, 0.0 AS rank
		 FROM memories WHERE scope='global' OR (scope='project' AND project_key=?)`,
		pKey,
	)
	if err != nil {
		return rep, err
	}
	recs, err := scanMemoryRows(rows)
	_ = rows.Close()
	if err != nil {
		return rep, err
	}

	globalRows := map[string]MemoryRecord{}
	for _, r := range recs {
		if r.Scope == "global" {
			globalRows[normalizeMemoryContent(r.Content)] = r
		}
	}
	staleCutoff := now - int64((180*24*time.Hour)/time.Millisecond)
	removedGlobal := []string{}
	removedProject := []string{}
	for _, r := range recs {
		norm := normalizeMemoryContent(r.Content)
		global, hasGlobal := globalRows[norm]
		del := func() {
			if _, derr := m.db.Exec(`DELETE FROM memories WHERE id=?`, r.ID); derr == nil {
				if r.ExpiresAt > 0 && r.ExpiresAt < now {
					rep.Expired++
				} else if r.Scope == "project" && hasGlobal {
					rep.Duplicates++
				} else {
					rep.Decayed++
				}
				if r.Scope == "global" {
					removedGlobal = append(removedGlobal, r.Content)
				} else {
					removedProject = append(removedProject, r.Content)
				}
			}
		}
		switch {
		case r.ExpiresAt > 0 && r.ExpiresAt < now:
			del()
		case r.Scope == "project" && hasGlobal && global.Importance >= r.Importance &&
			(!memoryIsPreference("", r.Tags) || memoryIsPreference("", global.Tags)):
			// Exact duplicate covered by a global row; keep richer project data.
			del()
		case r.CreatedAt > 0 && r.CreatedAt < staleCutoff && r.UseCount == 0 &&
			r.Importance <= 1.0 && !memoryIsPreference("", r.Tags):
			del()
		}
	}
	if len(removedGlobal) > 0 {
		m.removeMarkdownMemories(cwd, "global", removedGlobal)
	}
	if len(removedProject) > 0 {
		m.removeMarkdownMemories(cwd, "project", removedProject)
	}
	return rep, nil
}

// memoryFTSStopWords are high-frequency function words that would otherwise
// pull BM25 ranking toward boilerplate matches. Entries are lowercase tokens:
// Latin words plus the CJK bigrams produced by tokenizeForFTSTokens.
var memoryFTSStopWords = map[string]struct{}{
	// English
	"a": {}, "an": {}, "and": {}, "are": {}, "as": {}, "at": {}, "be": {}, "but": {},
	"by": {}, "can": {}, "could": {}, "did": {}, "do": {}, "does": {}, "for": {},
	"from": {}, "how": {}, "i": {}, "in": {}, "into": {}, "is": {}, "it": {},
	"me": {}, "my": {}, "of": {}, "on": {}, "or": {}, "please": {}, "should": {},
	"that": {}, "the": {}, "this": {}, "to": {}, "we": {}, "what": {}, "when": {},
	"where": {}, "which": {}, "why": {}, "with": {}, "would": {}, "you": {},
	// Chinese (bigrams and standalone function characters)
	"帮我": {}, "帮忙": {}, "请帮": {}, "一下": {}, "怎么": {}, "怎样": {}, "如何": {},
	"请问": {}, "什么": {}, "为什么": {}, "可以": {}, "能不能": {}, "是否": {},
	"这个": {}, "那个": {}, "这些": {}, "那些": {}, "我们": {}, "你们": {}, "他们": {},
	"我的": {}, "需要": {}, "想要": {}, "一个": {}, "现在": {}, "已经": {}, "就是": {},
	"还是": {}, "因为": {}, "所以": {}, "但是": {}, "如果": {}, "然后": {}, "以及": {},
	"或者": {}, "没有": {}, "不是": {}, "可能": {}, "应该": {}, "麻烦": {}, "谢谢": {},
	"哪个": {}, "哪些": {}, "多少": {}, "我该": {}, "该怎": {},
	"的": {}, "了": {}, "吗": {}, "呢": {}, "啊": {}, "吧": {}, "是": {}, "在": {},
	"和": {}, "与": {}, "把": {},
}

func isCJKRune(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r)
}

func isFTSWordRune(r rune) bool {
	return !isCJKRune(r) && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

func isCJKToken(tok string) bool {
	if tok == "" {
		return false
	}
	for _, r := range tok {
		if !isCJKRune(r) {
			return false
		}
	}
	return true
}

// tokenizeForFTSTokens is the shared hybrid tokenizer for indexing and query:
// ASCII/alphanumeric words are lowercased as whole tokens and snake_case /
// kebab-case words also emit their subwords, while each consecutive CJK run
// expands into overlapping 2-grams (single-character runs stay as-is).
// Duplicates are dropped while preserving first-seen order.
func tokenizeForFTSTokens(text string) []string {
	tokens := make([]string, 0, 16)
	seen := make(map[string]struct{})
	add := func(tok string) {
		if tok == "" {
			return
		}
		if _, ok := seen[tok]; ok {
			return
		}
		seen[tok] = struct{}{}
		tokens = append(tokens, tok)
	}
	runes := []rune(text)
	for i := 0; i < len(runes); {
		r := runes[i]
		switch {
		case isCJKRune(r):
			j := i
			for j < len(runes) && isCJKRune(runes[j]) {
				j++
			}
			if j-i == 1 {
				add(string(runes[i:j]))
			} else {
				for k := i; k+1 < j; k++ {
					add(string(runes[k : k+2]))
				}
			}
			i = j
		case isFTSWordRune(r):
			j := i
			for j < len(runes) {
				rr := runes[j]
				if isFTSWordRune(rr) {
					j++
					continue
				}
				if (rr == '_' || rr == '-') && j+1 < len(runes) && isFTSWordRune(runes[j+1]) {
					j++
					continue
				}
				break
			}
			word := string(runes[i:j])
			add(strings.ToLower(word))
			for _, part := range strings.FieldsFunc(word, func(r rune) bool { return r == '_' || r == '-' }) {
				add(strings.ToLower(part))
			}
			i = j
		default:
			i++
		}
	}
	return tokens
}

// tokenizeForFTS renders the normalized token stream stored in fts_content /
// fts_tags and consumed by the memories_fts (unicode61) index.
func tokenizeForFTS(text string) string {
	return strings.Join(tokenizeForFTSTokens(text), " ")
}

// memoryFTSQuery carries the parsed query tokens for MATCH construction and
// Go-side coverage rescoring.
type memoryFTSQuery struct {
	tokens []string
	latin  []string
	cjk    []string
}

func parseMemoryFTSQuery(raw string) memoryFTSQuery {
	var q memoryFTSQuery
	seen := make(map[string]struct{})
	for _, tok := range tokenizeForFTSTokens(raw) {
		if _, stop := memoryFTSStopWords[tok]; stop {
			continue
		}
		if _, dup := seen[tok]; dup {
			continue
		}
		seen[tok] = struct{}{}
		q.tokens = append(q.tokens, tok)
		if isCJKToken(tok) {
			q.cjk = append(q.cjk, tok)
		} else {
			q.latin = append(q.latin, tok)
		}
	}
	return q
}

func (q memoryFTSQuery) expr() string {
	quoteGroup := func(toks []string) string {
		parts := make([]string, 0, len(toks))
		for _, tok := range toks {
			parts = append(parts, `"`+strings.ReplaceAll(tok, `"`, `""`)+`"`)
		}
		return strings.Join(parts, " OR ")
	}
	var groups []string
	if len(q.latin) > 0 {
		groups = append(groups, "("+quoteGroup(q.latin)+")")
	}
	if len(q.cjk) > 0 {
		groups = append(groups, "("+quoteGroup(q.cjk)+")")
	}
	return strings.Join(groups, " OR ")
}

// buildFTSQuery builds a grouped FTS5 MATCH expression from raw text using the
// same hybrid tokenizer as the index: Latin tokens and CJK bigrams are grouped
// separately, stopwords are dropped, and tokens are quoted so FTS operators in
// user input cannot break the query.
func buildFTSQuery(raw string) string {
	return parseMemoryFTSQuery(raw).expr()
}

func ftsTokenWeight(tok string) float64 {
	if isCJKToken(tok) {
		if utf8.RuneCountInString(tok) == 1 {
			return 0.8
		}
		return 1.2
	}
	return 1.0
}

// rescore replaces BM25-only ranks with a combined coverage + BM25 score so a
// record matching more query tokens (especially both English and CJK halves of
// a mixed query) outranks one that only hits a single term.
func (q memoryFTSQuery) rescore(recs []MemoryRecord) {
	if len(q.tokens) == 0 {
		return
	}
	total := 0.0
	for _, tok := range q.tokens {
		total += ftsTokenWeight(tok)
	}
	if total <= 0 {
		return
	}
	for i := range recs {
		tokens := make(map[string]struct{})
		for _, tok := range tokenizeForFTSTokens(recs[i].Content) {
			tokens[tok] = struct{}{}
		}
		for _, tok := range tokenizeForFTSTokens(recs[i].Tags) {
			tokens[tok] = struct{}{}
		}
		matched := 0.0
		for _, tok := range q.tokens {
			if _, ok := tokens[tok]; ok {
				matched += ftsTokenWeight(tok)
			}
		}
		bm25 := -recs[i].rank
		if bm25 < 0 {
			bm25 = 0
		}
		bm25Part := bm25 / (bm25 + 1)
		recs[i].rank = -((matched/total)*8.0 + bm25Part)
	}
}

// Search retrieves relevant project + global memories using SQLite FTS5 BM25
// ranking over hybrid-tokenized content; LIKE substring matching is kept only
// as a fallback for very short symbol/punctuation queries.
func (m *MemoryIndex) Search(cwd, query string, limit int) ([]MemoryRecord, error) {
	return m.search(context.Background(), cwd, query, limit, true)
}

func (m *MemoryIndex) SearchContext(ctx context.Context, cwd, query string, limit int) ([]MemoryRecord, error) {
	return m.search(ctx, cwd, query, limit, true)
}

func (m *MemoryIndex) search(ctx context.Context, cwd, query string, limit int, touch bool) ([]MemoryRecord, error) {
	if ctx == nil {
		ctx = context.Background()
	}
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
			`SELECT id, scope, project_key, content, tags, created_at, importance, last_used_at, use_count, expires_at, 0.0 AS rank
			 FROM memories
			 WHERE scope='global' OR (scope='project' AND project_key=?)
			 ORDER BY created_at DESC LIMIT ?`,
			pKey, limit*4,
		)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		recs, err := scanMemoryRows(rows)
		if err != nil {
			return nil, err
		}
		return m.finishMemoryRecords(recs, limit, touch), nil
	}

	parsed := parseMemoryFTSQuery(q)
	rawTokens := tokenizeForFTSTokens(q)
	shortQuery := utf8.RuneCountInString(q) <= 2
	fallbackLike := shortQuery || len(rawTokens) == 0
	if expr := parsed.expr(); expr != "" {
		candidateLimit := limit * 8
		if candidateLimit < 40 {
			candidateLimit = 40
		}
		rows, err := m.db.Query(
			`SELECT m.id, m.scope, m.project_key, m.content, m.tags, m.created_at,
			        m.importance, m.last_used_at, m.use_count, m.expires_at,
			        bm25(memories_fts, 1.0, 0.4) AS rank
			 FROM memories_fts f
			 JOIN memories m ON m.id = f.rowid
			 WHERE memories_fts MATCH ?
			   AND (m.scope='global' OR (m.scope='project' AND m.project_key=?))
			 ORDER BY bm25(memories_fts, 1.0, 0.4), m.created_at DESC
			 LIMIT ?`,
			expr, pKey, candidateLimit,
		)
		if err != nil {
			fallbackLike = true
		} else {
			recs, serr := scanMemoryRows(rows)
			_ = rows.Close()
			if serr != nil {
				return nil, serr
			}
			if len(recs) > 0 {
				parsed.rescore(recs)
				if emb := activeMemoryEmbedder(); emb != nil && len(recs) > 1 {
					topN := limit * 2
					if topN < 16 {
						topN = 16
					}
					candidates := m.finishMemoryRecords(recs, topN, false)
					reranked := m.hybridRerankPersisted(ctx, emb, q, candidates, limit)
					if touch {
						m.touch(reranked)
					}
					return reranked, nil
				}
				return m.finishMemoryRecords(recs, limit, touch), nil
			}
		}
	}
	if !fallbackLike {
		return nil, nil
	}
	return m.searchRawLike(pKey, q, limit, touch)
}

func escapeMemoryLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// searchRawLike is the last-resort substring lookup for queries without FTS
// tokens (symbols, punctuation, single-character CJK) and FTS errors.
func (m *MemoryIndex) searchRawLike(pKey, q string, limit int, touch bool) ([]MemoryRecord, error) {
	like := "%" + escapeMemoryLike(q) + "%"
	rows, err := m.db.Query(
		`SELECT id, scope, project_key, content, tags, created_at, importance, last_used_at, use_count, expires_at, 0.0 AS rank
		 FROM memories
		 WHERE (scope='global' OR (scope='project' AND project_key=?))
		   AND (content LIKE ? ESCAPE '\' OR tags LIKE ? ESCAPE '\')
		 ORDER BY created_at DESC LIMIT ?`,
		pKey, like, like, limit*4,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	recs, err := scanMemoryRows(rows)
	if err != nil {
		return nil, err
	}
	return m.finishMemoryRecords(recs, limit, touch), nil
}

// MemoryDecayFactor returns a bounded recency weight in [0.25, 1.0].
// Freshly created or recently recalled memories score near 1; untouched old
// entries decay toward 0.25 instead of disappearing.
func MemoryDecayFactor(createdAt, lastUsedAt, now int64) float64 {
	ref := createdAt
	if lastUsedAt > ref {
		ref = lastUsedAt
	}
	if ref <= 0 {
		// Unknown timestamp: treat as old rather than fresh.
		return 0.25
	}
	if now <= ref {
		return 1
	}
	days := float64(now-ref) / float64(24*time.Hour/time.Millisecond)
	factor := 1 / (1 + days/30)
	if factor < 0.25 {
		factor = 0.25
	}
	return factor
}

func (m *MemoryIndex) finishMemoryRecords(recs []MemoryRecord, limit int, touch bool) []MemoryRecord {
	now := time.Now().UnixMilli()
	out := recs[:0]
	for _, r := range recs {
		if r.ExpiresAt > 0 && r.ExpiresAt < now {
			continue
		}
		if r.Importance <= 0 {
			r.Importance = 1
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		si := memoryRankScore(out[i], now)
		sj := memoryRankScore(out[j], now)
		if si != sj {
			return si > sj
		}
		return out[i].CreatedAt > out[j].CreatedAt
	})
	if len(out) > limit {
		out = out[:limit]
	}
	if touch {
		m.touch(out)
	}
	return out
}

func (m *MemoryIndex) touch(recs []MemoryRecord) {
	if m == nil || m.db == nil || len(recs) == 0 {
		return
	}
	now := time.Now().UnixMilli()
	for i := range recs {
		if _, err := m.db.Exec(`UPDATE memories SET last_used_at=?, use_count=use_count+1 WHERE id=?`, now, recs[i].ID); err == nil {
			recs[i].LastUsedAt = now
			recs[i].UseCount++
		}
	}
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
		if err := rows.Scan(&r.ID, &r.Scope, &r.ProjectKey, &r.Content, &r.Tags, &r.CreatedAt,
			&r.Importance, &r.LastUsedAt, &r.UseCount, &r.ExpiresAt, &r.rank); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// memoryRankScore combines the lexical match score with a bounded importance
// boost and the recency decay factor. Importance stays meaningful without
// letting a weak distractor override a much stronger token match.
func memoryRankScore(r MemoryRecord, now int64) float64 {
	base := -r.rank
	if base <= 0 {
		return 0
	}
	imp := r.Importance
	if imp <= 0 {
		imp = 1
	}
	return base * (1 + 0.5*(imp-1)) * MemoryDecayFactor(r.CreatedAt, r.LastUsedAt, now)
}

// SearchLike matches any of the given substrings. Search now indexes CJK
// bigrams directly, so this remains as a compatibility helper for callers that
// already hold substring needles.
func (m *MemoryIndex) SearchLike(cwd string, needles []string, limit int) ([]MemoryRecord, error) {
	return m.searchLike(cwd, needles, limit, true)
}

func (m *MemoryIndex) searchLike(cwd string, needles []string, limit int, touch bool) ([]MemoryRecord, error) {
	if m == nil || m.db == nil || len(needles) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}
	pKey := ""
	if strings.TrimSpace(cwd) != "" {
		pKey = projectMemoryKey(cwd)
	}
	conds := make([]string, 0, len(needles))
	args := []any{pKey}
	for _, n := range needles {
		conds = append(conds, "content LIKE ? ESCAPE '\\'")
		args = append(args, "%"+escapeMemoryLike(n)+"%")
	}
	query := `SELECT id, scope, project_key, content, tags, created_at, importance, last_used_at, use_count, expires_at, 0.0 AS rank
		FROM memories
		WHERE (scope='global' OR (scope='project' AND project_key=?))
		  AND (` + strings.Join(conds, " OR ") + `)
		ORDER BY created_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := m.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	recs, err := scanMemoryRows(rows)
	if err != nil {
		return nil, err
	}
	return m.finishMemoryRecords(recs, limit, touch), nil
}

// SearchPersistentMemoryRelated is the recall used by the engine and the
// memory_search tool: both English tokens and CJK bigrams go through the same
// hybrid FTS5 index and are ranked by combined coverage, BM25, importance and
// recency so a Chinese or mixed request can recall its memory.
func SearchPersistentMemoryRelated(dataDir, cwd, query string, limit int) ([]MemoryRecord, error) {
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		return nil, err
	}
	defer idx.Close()
	return idx.search(context.Background(), cwd, query, limit, true)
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

// DownweightMemories multiplies the importance of memories whose content
// matches needle (substring, case-insensitive) by factor, clamped to [0.1, 1.0].
// Used by the failed-trajectory distillation loop to demote memories that keep
// appearing in failed recalls. Returns the number of updated rows.
func DownweightMemories(dataDir, cwd, needle string, factor float64) (int, error) {
	needle = strings.TrimSpace(needle)
	if needle == "" {
		return 0, fmt.Errorf("needle 不能为空")
	}
	if factor <= 0 || factor >= 1 {
		return 0, fmt.Errorf("downweight factor 必须在 (0,1) 内")
	}
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		return 0, err
	}
	defer idx.Close()
	_, pkey := normalizeMemoryScope("project", cwd)
	if pkey == "" {
		pkey = cwd
	}
	like := "%" + escapeMemoryLike(strings.ToLower(needle)) + "%"
	res, err := idx.db.Exec(`UPDATE memories SET importance = MAX(0.1, importance * ?)
		WHERE LOWER(content) LIKE ? ESCAPE '\' AND (project_key = ? OR scope = 'global')`,
		factor, like, pkey)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}
