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

func TestTokenizeForFTSHybrid(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"latin_lowercase", "PostgreSQL", "postgresql"},
		{"mixed_terms", "Cache 缓存策略", "cache 缓存 存策 策略"},
		{"snake_case_subwords", "snake_case 命名", "snake_case snake case 命名"},
		{"kebab_case_subwords", "go test -race kebab-case", "go test race kebab-case kebab case"},
		{"single_cjk", "库", "库"},
		{"cjk_punctuation_split", "缓存，配置；沙箱", "缓存 配置 沙箱"},
		{"dedup_order", "缓存 Redis 缓存 redis", "缓存 redis"},
		{"cjk_bigram_window", "数据库连接池", "数据 据库 库连 连接 接池"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tokenizeForFTS(tc.in); got != tc.want {
				t.Fatalf("tokenizeForFTS(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestBuildFTSQueryHybrid(t *testing.T) {
	mixed := buildFTSQuery("帮我修 PostgreSQL 连接池")
	for _, want := range []string{`"postgresql"`, `"连接"`, `"接池"`, `"我修"`} {
		if !strings.Contains(mixed, want) {
			t.Fatalf("buildFTSQuery missing %s: %q", want, mixed)
		}
	}
	if strings.Contains(mixed, `"帮我"`) {
		t.Fatalf("stopword leaked into query: %q", mixed)
	}
	if !strings.Contains(mixed, ") OR (") {
		t.Fatalf("expected grouped Latin/CJK MATCH expression, got %q", mixed)
	}

	if got := buildFTSQuery("please check the cache"); got != `("check" OR "cache")` {
		t.Fatalf("English stopword filtering = %q", got)
	}
	if got := buildFTSQuery("请问 怎么"); got != "" {
		t.Fatalf("stopword-only query should be empty, got %q", got)
	}
	if got := buildFTSQuery("the is for"); got != "" {
		t.Fatalf("English stopword-only query should be empty, got %q", got)
	}
	if got := buildFTSQuery("!!! ---"); got != "" {
		t.Fatalf("symbol-only query should be empty, got %q", got)
	}
	// User-supplied FTS operators are tokenized away, never interpreted.
	tricky := buildFTSQuery(`foo" OR (bar:baz) ^ - NOT`)
	for _, bad := range []string{":", "^", "NOT", `" OR "`} {
		if bad == `" OR "` {
			continue
		}
		if strings.Contains(tricky, bad) {
			t.Fatalf("FTS operator %q leaked into query %q", bad, tricky)
		}
	}
	if tricky == "" || !strings.Contains(tricky, `"foo"`) || !strings.Contains(tricky, `"bar"`) {
		t.Fatalf("unexpected sanitized query: %q", tricky)
	}
}

func TestMemoryHybridRecallTop5(t *testing.T) {
	dataDir := t.TempDir()
	cwd := filepath.Join(dataDir, "proj")
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatalf("OpenMemoryIndex: %v", err)
	}

	corpus := []struct{ scope, content, tags string }{
		{"project", "项目使用 PostgreSQL 连接池管理数据库连接，连接池默认最大连接数 30", "database,postgresql"},
		{"project", "数据库迁移脚本统一放在 migrations 目录，使用 goose 管理版本", "database,migrations"},
		{"project", "Redis 缓存采用 LRU 淘汰策略，缓存预热在服务启动时完成", "cache,redis"},
		{"project", "命令执行前先确认沙箱权限，沙箱只允许访问工作目录", "security,sandbox"},
		{"project", "服务配置统一通过 config.yaml 加载，生产环境配置禁止提交到仓库", "config"},
		{"project", "代码评审要求所有测试必须离线可运行", "process,review"},
		{"project", "部署策略使用蓝绿发布并配合灰度验证", "deploy,strategy"},
		{"project", "日志聚合通过 Loki 收集，保留周期 14 天", "observability,logs"},
		{"project", "前端构建产物通过 CDN 分发并启用 gzip 压缩", "frontend,build"},
		{"project", "snake_case 命名用于数据库字段与 JSON 键名", "convention,naming"},
		{"project", "Go 错误处理统一使用 errors.Is 和 errors.As 包装链路", "golang,errors"},
		{"project", "API 限流采用令牌桶算法，突发流量上限 200 QPS", "api,ratelimit"},
		{"project", "CI 流水线在合并前执行 go test -race 与静态检查", "ci,testing"},
		{"project", "文件上传超过 10MB 时自动分片并校验 SHA-256", "upload,storage"},
		{"project", "消息队列使用 Kafka，消费失败重试三次后进入死信队列", "queue,kafka"},
		{"project", "定时任务使用 cron 表达式调度，时区统一为 Asia/Shanghai", "scheduler,cron"},
		{"project", "feature_flag 开关控制新功能灰度，feature_flag 默认关闭", "feature,flag"},
		{"project", "内存缓存与 Redis 缓存双写一致性通过版本号校验保证", "cache,consistency"},
		{"project", "Grafana 监控面板跟踪请求延迟 P99 与错误率", "observability,metrics"},
		{"project", "用户口令哈希使用 bcrypt 存储，禁止明文保存", "security,auth"},
		{"project", "本地开发数据库连接健康检查每 30 秒执行一次", "database,health"},
		{"project", "发布流程需要提前通知值班同学并登记变更单", "process,release"},
		{"global", "全局偏好：回答保持中文简洁", "preference"},
	}
	if len(corpus) < 20 {
		t.Fatalf("corpus has %d entries, want >= 20", len(corpus))
	}
	for _, e := range corpus {
		if err := idx.Add(e.scope, cwd, e.content, e.tags); err != nil {
			t.Fatalf("seed %q: %v", e.content, err)
		}
	}
	var stored int
	if err := idx.db.QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&stored); err != nil {
		t.Fatalf("count: %v", err)
	}
	if stored != len(corpus) {
		t.Fatalf("stored %d memories, want %d (corpus entries must not merge)", stored, len(corpus))
	}

	cases := []struct {
		name  string
		query string
		want  string
		beat  string
	}{
		{"mixed_postgres_pool", "帮我修 PostgreSQL 连接池", "PostgreSQL 连接池管理数据库连接", "健康检查"},
		{"mixed_postgres_timeout", "PostgreSQL 连接池超时怎么配置", "PostgreSQL 连接池", "健康检查"},
		{"two_char_cache_warmup", "缓存预热", "缓存预热在服务启动时", "双写一致性"},
		{"two_char_sandbox", "沙箱 权限", "沙箱权限", "口令哈希"},
		{"two_char_config_load", "config.yaml 配置加载", "config.yaml 加载", "定时任务"},
		{"four_char_bluegreen", "蓝绿发布", "蓝绿发布", "发布流程需要提前通知"},
		{"four_char_ratelimit", "令牌桶算法", "令牌桶算法", "发布流程"},
		{"four_char_code_review", "代码评审 离线", "代码评审要求所有测试必须离线可运行", "CI 流水线"},
		{"long_natural_migration", "请问怎么把数据库迁移脚本版本管理起来", "数据库迁移脚本统一放在 migrations 目录", "健康检查"},
		{"long_natural_error", "项目里 Go 的错误处理链路是怎么统一包装的", "errors.Is 和 errors.As 包装链路", "CI 流水线"},
		{"long_natural_sandbox", "执行命令的时候沙箱权限具体限制在什么范围", "沙箱权限", "口令哈希"},
		{"snake_case_columns", "snake_case 字段命名", "snake_case 命名用于数据库字段", "feature_flag"},
		{"snake_case_feature_flag", "feature_flag 灰度", "feature_flag 开关控制新功能灰度", "蓝绿发布"},
		{"kebab_go_test", "go test -race 静态检查", "go test -race 与静态检查", "蓝绿发布"},
		{"english_errors", "errors.Is errors.As", "errors.Is 和 errors.As", "PostgreSQL"},
		{"released_process", "发布流程", "发布流程需要提前通知", "蓝绿发布"},
		{"tag_and_content", "preference 中文简洁", "全局偏好：回答保持中文简洁", "Redis 缓存"},
		{"loki_retention", "Loki 日志保留多久", "日志聚合通过 Loki 收集", "Grafana"},
		{"kafka_retry", "Kafka 消费失败重试", "消息队列使用 Kafka", "文件上传"},
		{"cron_timezone", "定时任务时区", "时区统一为 Asia/Shanghai", "蓝绿发布"},
		{"bcrypt_auth", "口令哈希 bcrypt", "用户口令哈希使用 bcrypt", "沙箱"},
		{"cdn_gzip", "CDN gzip 压缩", "CDN 分发并启用 gzip 压缩", "灰度"},
		{"json_naming", "JSON 键名命名规范", "JSON 键名", "feature_flag"},
	}

	hits := 0
	for _, tc := range cases {
		recs, err := idx.Search(cwd, tc.query, 5)
		if err != nil {
			t.Fatalf("%s: Search(%q): %v", tc.name, tc.query, err)
		}
		pos, beatPos := -1, -1
		for i, r := range recs {
			if pos < 0 && strings.Contains(r.Content, tc.want) {
				pos = i
			}
			if beatPos < 0 && strings.Contains(r.Content, tc.beat) {
				beatPos = i
			}
		}
		if pos >= 0 {
			hits++
		} else {
			t.Errorf("%s: target %q not in top-5 for %q (got %d hits)", tc.name, tc.want, tc.query, len(recs))
		}
		if pos >= 0 && beatPos >= 0 && beatPos < pos {
			t.Errorf("%s: distractor %q ranked above target %q for %q", tc.name, tc.beat, tc.want, tc.query)
		}
	}
	recall := float64(hits) / float64(len(cases))
	if recall < 0.95 {
		t.Fatalf("Top-5 recall = %.4f (%d/%d), want >= 0.95", recall, hits, len(cases))
	}
	if err := idx.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// The engine recall path shares the same hybrid ranking.
	related, err := SearchPersistentMemoryRelated(dataDir, cwd, "帮我修 PostgreSQL 连接池", 5)
	if err != nil {
		t.Fatalf("SearchPersistentMemoryRelated: %v", err)
	}
	if len(related) == 0 || !strings.Contains(related[0].Content, "PostgreSQL 连接池") {
		t.Fatalf("mixed query recall missed PostgreSQL pool memory: %+v", related)
	}
}

func TestMemorySchemaMigratesV2ToV3(t *testing.T) {
	dataDir := t.TempDir()
	dir := filepath.Join(dataDir, "memory")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(dataDir, "proj")
	pKey := projectMemoryKey(cwd)
	db, err := sql.Open("sqlite", filepath.Join(dir, "index.db"))
	if err != nil {
		t.Fatal(err)
	}
	v2DDL := []string{
		`CREATE TABLE memories (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			scope TEXT NOT NULL,
			project_key TEXT NOT NULL DEFAULT '',
			content TEXT NOT NULL,
			norm_content TEXT NOT NULL,
			tags TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			importance REAL NOT NULL DEFAULT 1.0,
			last_used_at INTEGER NOT NULL DEFAULT 0,
			use_count INTEGER NOT NULL DEFAULT 0,
			expires_at INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE UNIQUE INDEX idx_memories_dedup ON memories(scope, project_key, norm_content);`,
		`CREATE VIRTUAL TABLE memories_fts USING fts5(
			content,
			tags,
			content='memories',
			content_rowid='id',
			tokenize='unicode61'
		);`,
		`CREATE TRIGGER memories_ai AFTER INSERT ON memories BEGIN
			INSERT INTO memories_fts(rowid, content, tags) VALUES (new.id, new.content, new.tags);
		END;`,
		`CREATE TRIGGER memories_ad AFTER DELETE ON memories BEGIN
			INSERT INTO memories_fts(memories_fts, rowid, content, tags) VALUES('delete', old.id, old.content, old.tags);
		END;`,
		`CREATE TRIGGER memories_au AFTER UPDATE ON memories BEGIN
			INSERT INTO memories_fts(memories_fts, rowid, content, tags) VALUES('delete', old.id, old.content, old.tags);
			INSERT INTO memories_fts(rowid, content, tags) VALUES (new.id, new.content, new.tags);
		END;`,
	}
	for _, stmt := range v2DDL {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("v2 ddl: %v", err)
		}
	}
	seed := []struct {
		scope, projectKey, content, tags string
		createdAt                        int64
		importance                       float64
	}{
		{"project", pKey, "Redis 缓存采用 LRU 淘汰策略", "cache,redis", 1700000000001, 1.5},
		{"global", "", "PostgreSQL 连接池默认 20 个连接", "database", 1700000000002, 1.2},
		{"project", pKey, "Always run go test before merge", "ci", 1700000000003, 1.0},
	}
	for _, s := range seed {
		if _, err := db.Exec(
			`INSERT INTO memories(scope, project_key, content, norm_content, tags, created_at, importance, last_used_at, use_count, expires_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, 0, 0, 0)`,
			s.scope, s.projectKey, s.content, normalizeMemoryContent(s.content), s.tags, s.createdAt, s.importance,
		); err != nil {
			t.Fatalf("seed v2: %v", err)
		}
	}
	if _, err := db.Exec(`PRAGMA user_version = 2`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatalf("OpenMemoryIndex on v2 db: %v", err)
	}
	var version int
	if err := idx.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != memorySchemaVersion {
		t.Fatalf("user_version = %d (err=%v), want %d", version, err, memorySchemaVersion)
	}
	for _, col := range []string{"fts_content", "fts_tags"} {
		ok, err := memoryColumnExists(idx.db, col)
		if err != nil || !ok {
			t.Fatalf("column %s missing after v3 migration (err=%v)", col, err)
		}
	}
	ftsCols := map[string]bool{}
	rows, err := idx.db.Query(`PRAGMA table_info(memories_fts)`)
	if err != nil {
		t.Fatalf("table_info(memories_fts): %v", err)
	}
	for rows.Next() {
		var cid, notNull, pk int
		var name, ctype string
		var dflt any
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			_ = rows.Close()
			t.Fatal(err)
		}
		ftsCols[name] = true
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if !ftsCols["fts_content"] || !ftsCols["fts_tags"] {
		t.Fatalf("memories_fts columns = %v, want fts_content/fts_tags", ftsCols)
	}

	var count int
	if err := idx.db.QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != len(seed) {
		t.Fatalf("rows after migration = %d, want %d", count, len(seed))
	}
	var content, tags, ftsContent string
	var importance float64
	var createdAt int64
	if err := idx.db.QueryRow(
		`SELECT content, tags, fts_content, importance, created_at FROM memories WHERE content LIKE '%Redis%'`,
	).Scan(&content, &tags, &ftsContent, &importance, &createdAt); err != nil {
		t.Fatalf("read migrated row: %v", err)
	}
	if content != seed[0].content || tags != seed[0].tags || importance != seed[0].importance || createdAt != seed[0].createdAt {
		t.Fatalf("migrated row changed: content=%q tags=%q importance=%v createdAt=%d", content, tags, importance, createdAt)
	}
	if !strings.Contains(ftsContent, "缓存") {
		t.Fatalf("fts_content was not backfilled with CJK bigrams: %q", ftsContent)
	}

	// Existing rows are immediately searchable by CJK bigrams and mixed queries.
	recs, err := idx.Search(cwd, "缓存", 5)
	if err != nil || len(recs) != 1 || !strings.Contains(recs[0].Content, "Redis 缓存") {
		t.Fatalf("CJK bigram search after migration: recs=%+v err=%v", recs, err)
	}
	recs, err = idx.Search(cwd, "PostgreSQL 连接池", 5)
	if err != nil || len(recs) != 1 || !strings.Contains(recs[0].Content, "PostgreSQL") {
		t.Fatalf("mixed search after migration: recs=%+v err=%v", recs, err)
	}

	// Update trigger: merging a longer variant re-indexes the changed row.
	if err := idx.Add("project", cwd, "Redis 缓存采用 LRU 淘汰策略，缓存预热在服务启动时完成", "cache,redis,warmup"); err != nil {
		t.Fatalf("add after migration: %v", err)
	}
	recs, err = idx.Search(cwd, "缓存预热", 5)
	if err != nil || len(recs) != 1 || !strings.Contains(recs[0].Content, "缓存预热") {
		t.Fatalf("updated row not re-indexed: recs=%+v err=%v", recs, err)
	}
	if err := idx.db.QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&count); err != nil || count != len(seed) {
		t.Fatalf("rows after merge = %d (err=%v), want %d", count, err, len(seed))
	}

	// Insert trigger: newly added rows are tokenized and searchable too.
	if err := idx.Add("project", cwd, "新增 沙箱 隔离白名单配置", "sandbox"); err != nil {
		t.Fatalf("insert after migration: %v", err)
	}
	recs, err = idx.Search(cwd, "沙箱隔离", 5)
	if err != nil || len(recs) != 1 || !strings.Contains(recs[0].Content, "沙箱") {
		t.Fatalf("inserted row not indexed: recs=%+v err=%v", recs, err)
	}
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}

	// Re-opening a v3 database is a no-op and keeps every record.
	reopened, err := OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatalf("reopen v3: %v", err)
	}
	defer reopened.Close()
	if err := reopened.db.QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != len(seed)+1 {
		t.Fatalf("rows after reopen = %d, want %d", count, len(seed)+1)
	}
	// Delete trigger: clearing project rows removes them from FTS while global survives.
	if err := reopened.Clear(cwd, "project"); err != nil {
		t.Fatalf("clear project: %v", err)
	}
	recs, err = reopened.Search(cwd, "缓存预热", 5)
	if err != nil || len(recs) != 0 {
		t.Fatalf("deleted project rows still in FTS: recs=%+v err=%v", recs, err)
	}
	recs, err = reopened.Search(cwd, "PostgreSQL 连接池", 5)
	if err != nil || len(recs) != 1 {
		t.Fatalf("global row lost after project clear: recs=%+v err=%v", recs, err)
	}
}

func TestMemoryShortSymbolLikeFallback(t *testing.T) {
	dataDir := t.TempDir()
	cwd := filepath.Join(dataDir, "proj")
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	if err := idx.Add("project", cwd, "配置文件位于 ~/.forge/config.json 下", "config"); err != nil {
		t.Fatal(err)
	}
	if err := idx.Add("project", cwd, "分隔标记 ### 结束", "marker"); err != nil {
		t.Fatal(err)
	}
	if err := idx.Add("project", cwd, "foobarbaz token", "naming"); err != nil {
		t.Fatal(err)
	}

	if recs, err := idx.Search(cwd, "~/", 5); err != nil || len(recs) != 1 {
		t.Fatalf("short symbol query ~/ = %+v (err=%v), want 1 hit via LIKE fallback", recs, err)
	}
	if recs, err := idx.Search(cwd, "###", 5); err != nil || len(recs) != 1 {
		t.Fatalf("symbol-only query ### = %+v (err=%v), want 1 hit via LIKE fallback", recs, err)
	}
	// A normal-length token query must rely on FTS tokens, not substring LIKE.
	if recs, err := idx.Search(cwd, "foobar", 5); err != nil || len(recs) != 0 {
		t.Fatalf("long token query should not substring-match foobarbaz: %+v (err=%v)", recs, err)
	}
}

func TestH13AddWithOptionsUniqueConflictAndMarkdownSync(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()

	// Seed older exact row A, then newer near-duplicate row B directly so the
	// merge chooses A's normalized content while updating B.
	a := "部署脚本统一使用 pnpm 管理依赖"
	if _, _, err := idx.AddWithOptions(cwd, MemoryCandidate{Scope: "project", Content: a}); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.db.Exec(
		`INSERT INTO memories(scope, project_key, content, norm_content, tags, created_at, importance, fts_content, fts_tags) VALUES ('project', ?, ?, ?, '', ?, 1, ?, '')`,
		projectMemoryKey(cwd), "部署脚本统一使用 pnpm", normalizeMemoryContent("部署脚本统一使用 pnpm"), time.Now().UnixMilli()+1000, tokenizeForFTS("部署脚本统一使用 pnpm"),
	); err != nil {
		t.Fatal(err)
	}
	if _, merged, err := idx.AddWithOptions(cwd, MemoryCandidate{Scope: "project", Content: a}); err != nil || !merged {
		t.Fatalf("conflict merge failed: merged=%v err=%v", merged, err)
	}
	var count int
	if err := idx.db.QueryRow(`SELECT COUNT(*) FROM memories WHERE scope='project' AND project_key=?`, projectMemoryKey(cwd)).Scan(&count); err != nil || count != 1 {
		t.Fatalf("expected one deduped row, count=%d err=%v", count, err)
	}

	// ApplySupersedes removes the Markdown mirror line as well.
	if _, err := AppendPersistentMemory(dataDir, cwd, "project", "使用空格缩进代码"); err != nil {
		t.Fatal(err)
	}
	gPath, pPath := MemoryPaths(dataDir, cwd)
	if raw, _ := os.ReadFile(pPath); !strings.Contains(string(raw), "使用空格缩进代码") {
		t.Fatalf("fixture missing markdown line: %s", raw)
	}
	n, err := idx.ApplySupersedes(cwd, MemoryCandidate{Scope: "project", Content: "本项目统一使用 tabs 缩进"}, []string{"使用空格缩进代码"})
	if err != nil || n != 1 {
		t.Fatalf("ApplySupersedes n=%d err=%v", n, err)
	}
	if raw, _ := os.ReadFile(pPath); strings.Contains(string(raw), "使用空格缩进代码") {
		t.Fatalf("superseded memory still present in project markdown: %s", raw)
	}

	// Consolidate drops a project duplicate of a global row from its markdown.
	if _, err := AppendPersistentMemory(dataDir, cwd, "global", "统一使用 tabs 缩进"); err != nil {
		t.Fatal(err)
	}
	if _, err := AppendPersistentMemory(dataDir, cwd, "project", "统一使用 tabs 缩进"); err != nil {
		t.Fatal(err)
	}
	rep, err := idx.Consolidate(cwd)
	if err != nil || rep.Duplicates < 1 {
		t.Fatalf("Consolidate rep=%+v err=%v", rep, err)
	}
	if raw, _ := os.ReadFile(pPath); strings.Contains(string(raw), "统一使用 tabs 缩进") {
		t.Fatalf("duplicate project memory still in project markdown: %s", raw)
	}
	if raw, _ := os.ReadFile(gPath); !strings.Contains(string(raw), "统一使用 tabs 缩进") {
		t.Fatalf("global memory unexpectedly removed from markdown: %s", raw)
	}
}
