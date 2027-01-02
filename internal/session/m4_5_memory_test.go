package session

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestM45TransientAndExpiryCheckOriginalUserInputAndEvidence(t *testing.T) {
	// Content is rewritten into a durable-sounding statement, but the original
	// user message is a one-off instruction: must still be rejected.
	payload := memoryJSON(`{"category":"fact_decision","content":"项目统一使用 pnpm 安装依赖","scope":"project","evidence":"以后都用 pnpm"}`)
	cands, err := ExtractMemoriesLLM(context.Background(), stubCompleter(payload), MemoryExtractionRequest{
		UserInput: "临时先用 pnpm 一下，for now",
	})
	if err != nil {
		t.Fatalf("ExtractMemoriesLLM: %v", err)
	}
	if len(cands) != 0 {
		t.Fatalf("transient original user input must reject rewritten content, got %+v", cands)
	}

	// Transient marker in quoted evidence but not in rewritten content.
	payload2 := memoryJSON(`{"category":"fact_decision","content":"项目统一使用 pnpm 安装依赖","scope":"project","evidence":"只这一次用 pnpm"}`)
	cands2, err := ExtractMemoriesLLM(context.Background(), stubCompleter(payload2), MemoryExtractionRequest{
		UserInput: "只这一次用 pnpm 安装依赖",
	})
	if err != nil {
		t.Fatalf("ExtractMemoriesLLM: %v", err)
	}
	if len(cands2) != 0 {
		t.Fatalf("transient evidence must reject rewritten content, got %+v", cands2)
	}

	// Expiry in original input but not rewritten content must still set ExpiresAt.
	payload3 := memoryJSON(`{"category":"fact_decision","content":"项目统一使用 pnpm 安装依赖","scope":"project"}`)
	before := time.Now().UnixMilli()
	cands3, err := ExtractMemoriesLLM(context.Background(), stubCompleter(payload3), MemoryExtractionRequest{
		UserInput: "今天先记录：项目统一使用 pnpm 安装依赖",
	})
	if err != nil {
		t.Fatalf("ExtractMemoriesLLM: %v", err)
	}
	if len(cands3) != 1 || cands3[0].ExpiresAt <= before {
		t.Fatalf("expected future expiry from original input, got %+v", cands3)
	}
}

func TestM45ApplySupersedesAcrossProjectAndGlobalScopes(t *testing.T) {
	dataDir, cwd := t.TempDir(), t.TempDir()
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()

	globalRow := "全局规则：统一使用 tabs 缩进"
	projectRow := "项目规则：使用空格缩进"
	if _, _, err := idx.AddWithOptions("", MemoryCandidate{Content: globalRow, Scope: "global", Domain: "fact"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := idx.AddWithOptions(cwd, MemoryCandidate{Content: projectRow, Scope: "project", Domain: "fact"}); err != nil {
		t.Fatal(err)
	}
	// Project candidate must NOT supersede the global row (strict same-scope SQL).
	n, err := idx.ApplySupersedes(cwd, MemoryCandidate{Scope: "project", Content: "当前项目改用空格缩进", Domain: "fact"}, []string{globalRow})
	if err != nil || n != 0 {
		t.Fatalf("project->global supersede must stay same-scope: n=%d err=%v, want 0", n, err)
	}
	// Global candidate must NOT supersede the project row.
	n, err = idx.ApplySupersedes(cwd, MemoryCandidate{Scope: "global", Content: "所有项目统一使用 tabs 缩进", Domain: "fact"}, []string{projectRow})
	if err != nil || n != 0 {
		t.Fatalf("global->project supersede must stay same-scope: n=%d err=%v, want 0", n, err)
	}
	// Same-scope supersede succeeds.
	n, err = idx.ApplySupersedes(cwd, MemoryCandidate{Scope: "project", Content: "项目改用 2 空格缩进", Domain: "fact"}, []string{projectRow})
	if err != nil || n != 1 {
		t.Fatalf("same-scope project supersede n=%d err=%v, want 1", n, err)
	}
	n, err = idx.ApplySupersedes(cwd, MemoryCandidate{Scope: "global", Content: "全局改用 4 空格缩进", Domain: "fact"}, []string{globalRow})
	if err != nil || n != 1 {
		t.Fatalf("same-scope global supersede n=%d err=%v, want 1", n, err)
	}

	// Preference protection still holds within scope.
	pref := "用户偏好使用 tabs 缩进"
	if _, _, err := idx.AddWithOptions("", MemoryCandidate{Content: pref, Scope: "global", Domain: "preference", Tags: "preference", Importance: 1.8}); err != nil {
		t.Fatal(err)
	}
	n, err = idx.ApplySupersedes(cwd, MemoryCandidate{Scope: "global", Content: "全局改用空格缩进", Domain: "fact", Importance: 2.0}, []string{pref})
	if err != nil || n != 0 {
		t.Fatalf("same-scope preference protection failed: n=%d err=%v", n, err)
	}
	rows, err := idx.Search(cwd, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Content != pref {
		t.Fatalf("remaining rows = %+v, want protected global preference", rows)
	}
}

type countingEmbedder struct {
	mu      sync.Mutex
	calls   int
	inputs  int
	vectors map[string][]float32
}

func (e *countingEmbedder) Embed(_ context.Context, inputs []string) ([][]float32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	e.inputs += len(inputs)
	out := make([][]float32, len(inputs))
	for i, in := range inputs {
		switch {
		case in == "auth":
			out[i] = []float32{0, 1}
		case strings.Contains(strings.ToLower(in), "oauth"):
			out[i] = []float32{0, 1}
		default:
			out[i] = []float32{1, 0}
		}
	}
	return out, nil
}

func (e *countingEmbedder) snapshot() (int, int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls, e.inputs
}

func TestM45EmbeddingPersistenceAndCacheReuseAcrossReopen(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.Add("project", cwd, "auth token cache settings", "auth,cache"); err != nil {
		t.Fatal(err)
	}
	if err := idx.Add("project", cwd, "oauth expired refresh guide", "auth,oauth"); err != nil {
		t.Fatal(err)
	}
	prev := memoryEmbedderOverride
	t.Cleanup(func() { memoryEmbedderOverride = prev })
	emb := &countingEmbedder{}
	memoryEmbedderOverride = emb

	hits, err := idx.Search(cwd, "auth", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || !strings.Contains(hits[0].Content, "oauth") {
		t.Fatalf("first hybrid search = %+v", hits)
	}
	calls, inputs := emb.snapshot()
	if calls != 1 || inputs != 3 {
		t.Fatalf("first search embed calls=%d inputs=%d, want 1 call / 3 inputs (query + 2 memories)", calls, inputs)
	}
	var memVecs, queryVecs int
	if err := idx.db.QueryRow(`SELECT COUNT(*) FROM memory_embeddings`).Scan(&memVecs); err != nil {
		t.Fatal(err)
	}
	if err := idx.db.QueryRow(`SELECT COUNT(*) FROM memory_query_embeddings`).Scan(&queryVecs); err != nil {
		t.Fatal(err)
	}
	if memVecs != 2 || queryVecs != 1 {
		t.Fatalf("persisted vectors = memories:%d query:%d, want 2/1", memVecs, queryVecs)
	}

	// Same query again must not call the embedder at all (query vector cached too).
	hits2, err := idx.Search(cwd, "auth", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits2) != 2 || !strings.Contains(hits2[0].Content, "oauth") {
		t.Fatalf("cached hybrid search = %+v", hits2)
	}
	calls, inputs = emb.snapshot()
	if calls != 1 || inputs != 3 {
		t.Fatalf("repeat search re-embedded: calls=%d inputs=%d", calls, inputs)
	}

	// Reopen from SQLite: vectors and query cache survive restart with zero HTTP.
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}
	idx, err = OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	hits3, err := idx.Search(cwd, "auth", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits3) != 2 || !strings.Contains(hits3[0].Content, "oauth") {
		t.Fatalf("reopened cached search = %+v", hits3)
	}
	calls, inputs = emb.snapshot()
	if calls != 1 || inputs != 3 {
		t.Fatalf("reopen re-embedded memories/query: calls=%d inputs=%d", calls, inputs)
	}

	// A new query embeds only the query; memory vectors remain cached.
	if _, err := idx.Search(cwd, "auth token", 5); err != nil {
		t.Fatal(err)
	}
	calls, inputs = emb.snapshot()
	if calls != 2 || inputs != 4 {
		t.Fatalf("new query embed calls=%d inputs=%d, want 2 calls / 4 inputs", calls, inputs)
	}

	// Updating a memory row invalidates just that row's vector via trigger.
	var oauthID int64
	if err := idx.db.QueryRow(`SELECT id FROM memories WHERE content LIKE '%oauth%' LIMIT 1`).Scan(&oauthID); err != nil {
		t.Fatal(err)
	}
	newContent := "oauth expired refresh guide updated"
	if _, err := idx.db.Exec(
		`UPDATE memories SET content=?, norm_content=?, fts_content=?, fts_tags=? WHERE id=?`,
		newContent, normalizeMemoryContent(newContent), tokenizeForFTS(newContent), tokenizeForFTS("auth,oauth"), oauthID,
	); err != nil {
		t.Fatal(err)
	}
	var remainingForOAuth int
	if err := idx.db.QueryRow(`SELECT COUNT(*) FROM memory_embeddings WHERE memory_id=?`, oauthID).Scan(&remainingForOAuth); err != nil {
		t.Fatal(err)
	}
	if remainingForOAuth != 0 {
		t.Fatalf("content update did not invalidate embedding: count=%d", remainingForOAuth)
	}
	if _, err := idx.Search(cwd, "auth", 5); err != nil {
		t.Fatal(err)
	}
	calls, inputs = emb.snapshot()
	// Only the changed memory needs a fresh vector; query + other memory are cached.
	if calls != 3 || inputs != 5 {
		t.Fatalf("updated memory re-embed calls=%d inputs=%d, want 3 calls / 5 inputs", calls, inputs)
	}
}

func TestOpenAIEmbedderModelKey(t *testing.T) {
	emb := &OpenAIMemoryEmbedder{Model: "text-embedding-3-small"}
	if got := memoryEmbeddingModel(emb); got != "text-embedding-3-small" {
		t.Fatalf("embedding model key = %q", got)
	}
}
