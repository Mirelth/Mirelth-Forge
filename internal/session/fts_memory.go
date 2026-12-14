package session

import (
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
	db *sql.DB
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
	return &MemoryIndex{db: db}, nil
}

// memorySchemaVersion is stamped into PRAGMA user_version once the v2 schema is
// in place. Openers that see the current version skip DDL entirely, so a
// background writer and a recall reader can open the index concurrently.
const memorySchemaVersion = 2

func initMemorySchema(db *sql.DB) error {
	// busy_timeout is connection-scoped, not schema state, so it must apply on
	// every open even when the schema shortcut below skips the DDL.
	_, _ = db.Exec(`PRAGMA busy_timeout=5000`)
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err == nil && version >= memorySchemaVersion {
		return nil
	}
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
		if err := execMemoryDDL(db, s); err != nil {
			if strings.Contains(s, "journal_mode") {
				// A concurrent opener already holds the database; WAL is a
				// persistent file property, so keep the existing mode.
				continue
			}
			return err
		}
	}
	// v2 lifecycle columns. ALTER TABLE is not idempotent, so check first.
	for _, col := range []struct {
		name string
		ddl  string
	}{
		{"importance", `ALTER TABLE memories ADD COLUMN importance REAL NOT NULL DEFAULT 1.0`},
		{"last_used_at", `ALTER TABLE memories ADD COLUMN last_used_at INTEGER NOT NULL DEFAULT 0`},
		{"use_count", `ALTER TABLE memories ADD COLUMN use_count INTEGER NOT NULL DEFAULT 0`},
		{"expires_at", `ALTER TABLE memories ADD COLUMN expires_at INTEGER NOT NULL DEFAULT 0`},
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
	if err := execMemoryDDL(db, fmt.Sprintf(`PRAGMA user_version = %d`, memorySchemaVersion)); err != nil {
		return err
	}
	return nil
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
		if _, err := m.db.Exec(
			`UPDATE memories SET content=?, norm_content=?, tags=?, importance=?, expires_at=?, created_at=? WHERE id=?`,
			merged, normalizeMemoryContent(merged), tags, imp, expires, createdAt, old.ID,
		); err != nil {
			return rec, false, err
		}
		old.Content = merged
		old.Tags = tags
		old.Importance = imp
		old.ExpiresAt = expires
		old.CreatedAt = createdAt
		return old, true, nil
	}

	norm := normalizeMemoryContent(content)
	res, err := m.db.Exec(
		`INSERT INTO memories(scope, project_key, content, norm_content, tags, created_at, importance, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(scope, project_key, norm_content)
		 DO UPDATE SET content=excluded.content, tags=excluded.tags,
		               importance=MAX(memories.importance, excluded.importance),
		               expires_at=MAX(memories.expires_at, excluded.expires_at)`,
		sc, pKey, content, norm, strings.TrimSpace(c.Tags), now, importance, c.ExpiresAt,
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
			`SELECT id, content, tags, importance FROM memories WHERE scope=? AND project_key=?`,
			sc, pKey,
		)
		if err != nil {
			return deleted, err
		}
		var ids []int64
		for rows.Next() {
			var id int64
			var content, tags string
			var importance float64
			if err := rows.Scan(&id, &content, &tags, &importance); err != nil {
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
			ids = append(ids, id)
		}
		if err := rows.Close(); err != nil {
			return deleted, err
		}
		for _, id := range ids {
			if deleted >= memoryMaxSupersedesPerCandidate {
				break
			}
			if _, err := m.db.Exec(`DELETE FROM memories WHERE id=?`, id); err != nil {
				return deleted, err
			}
			deleted++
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
	return rep, nil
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
	return m.search(cwd, query, limit, true)
}

func (m *MemoryIndex) search(cwd, query string, limit int, touch bool) ([]MemoryRecord, error) {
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

	if ftsQ := buildFTSQuery(q); ftsQ != "" {
		rows, err := m.db.Query(
			`SELECT m.id, m.scope, m.project_key, m.content, m.tags, m.created_at,
			        m.importance, m.last_used_at, m.use_count, m.expires_at,
			        bm25(memories_fts) AS rank
			 FROM memories_fts f
			 JOIN memories m ON m.id = f.rowid
			 WHERE memories_fts MATCH ?
			   AND (m.scope='global' OR (m.scope='project' AND m.project_key=?))
			 ORDER BY bm25(memories_fts), m.created_at DESC
			 LIMIT ?`,
			ftsQ, pKey, limit*4,
		)
		if err == nil {
			recs, serr := scanMemoryRows(rows)
			_ = rows.Close()
			if serr == nil && len(recs) > 0 {
				return m.finishMemoryRecords(recs, limit, touch), nil
			}
		}
	}

	// Fallback: case-insensitive substring match (handles CJK bigrams and symbols).
	like := "%" + q + "%"
	rows, err := m.db.Query(
		`SELECT id, scope, project_key, content, tags, created_at, importance, last_used_at, use_count, expires_at, 0.0 AS rank
		 FROM memories
		 WHERE (scope='global' OR (scope='project' AND project_key=?))
		   AND (content LIKE ? OR tags LIKE ?)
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
		si := -out[i].rank * out[i].Importance * MemoryDecayFactor(out[i].CreatedAt, out[i].LastUsedAt, now)
		sj := -out[j].rank * out[j].Importance * MemoryDecayFactor(out[j].CreatedAt, out[j].LastUsedAt, now)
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

// SearchPersistentMemory is a convenience wrapper opening the FTS5 index for a
// one-shot query and closing it cleanly.
// memoryQueryTerms splits a natural-language request into searchable pieces:
// latin words work with FTS5, while CJK runs are expanded to bigrams because
// unicode61 treats a whole Han phrase as one token.
func memoryQueryTerms(q string) (latin []string, cjk []string) {
	var word []rune
	flushWord := func() {
		if len(word) >= 2 {
			latin = append(latin, strings.ToLower(string(word)))
		}
		word = word[:0]
	}
	var han []rune
	flushHan := func() {
		if len(han) == 1 {
			cjk = append(cjk, string(han))
		} else {
			for i := 0; i+1 < len(han); i++ {
				cjk = append(cjk, string(han[i:i+2]))
			}
		}
		han = han[:0]
	}
	for _, r := range q {
		switch {
		case unicode.Is(unicode.Han, r):
			flushWord()
			han = append(han, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.':
			flushHan()
			word = append(word, r)
		default:
			flushWord()
			flushHan()
		}
	}
	flushWord()
	flushHan()
	seen := map[string]bool{}
	dedup := func(in []string) []string {
		out := in[:0]
		for _, t := range in {
			if t == "" || seen[t] {
				continue
			}
			seen[t] = true
			out = append(out, t)
		}
		return out
	}
	latin = dedup(latin)
	cjk = dedup(cjk)
	if len(cjk) > 12 {
		cjk = cjk[:12]
	}
	return latin, cjk
}

// SearchLike matches any of the given substrings (used for CJK bigrams).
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
		esc := strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(n)
		args = append(args, "%"+esc+"%")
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
// memory_search tool: latin terms go through FTS, CJK runs through bigram
// substring matching, and results are merged by match count, importance and
// recency so a Chinese request can find a Chinese memory.
func SearchPersistentMemoryRelated(dataDir, cwd, query string, limit int) ([]MemoryRecord, error) {
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		return nil, err
	}
	defer idx.Close()
	latin, cjk := memoryQueryTerms(query)
	byID := map[int64]int{}
	var recs []MemoryRecord
	add := func(list []MemoryRecord) {
		for _, r := range list {
			if _, ok := byID[r.ID]; ok {
				byID[r.ID]++
				continue
			}
			byID[r.ID] = 1
			recs = append(recs, r)
		}
	}
	if len(latin) > 0 {
		if got, err := idx.search(cwd, strings.Join(latin, " "), limit*3, false); err == nil {
			add(got)
		}
	}
	if len(cjk) > 0 {
		if got, err := idx.searchLike(cwd, cjk, limit*3, false); err == nil {
			add(got)
		}
	}
	if len(recs) == 0 {
		if got, err := idx.search(cwd, query, limit, false); err == nil {
			add(got)
		}
	}
	now := time.Now().UnixMilli()
	sort.SliceStable(recs, func(i, j int) bool {
		si := float64(byID[recs[i].ID])*2 + recs[i].Importance + MemoryDecayFactor(recs[i].CreatedAt, recs[i].LastUsedAt, now)
		sj := float64(byID[recs[j].ID])*2 + recs[j].Importance + MemoryDecayFactor(recs[j].CreatedAt, recs[j].LastUsedAt, now)
		return si > sj
	})
	if len(recs) > limit {
		recs = recs[:limit]
	}
	idx.touch(recs)
	return recs, nil
}

func SearchPersistentMemory(dataDir, cwd, query string, limit int) ([]MemoryRecord, error) {
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		return nil, err
	}
	defer idx.Close()
	return idx.Search(cwd, query, limit)
}
