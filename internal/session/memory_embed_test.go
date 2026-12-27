package session

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type stubEmbedder struct {
	vecs [][]float32
	err  error
}

func (s stubEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.vecs, nil
}

func TestCosineSimilarityAndHybridRerank(t *testing.T) {
	if sim := CosineSimilarity([]float32{1, 0}, []float32{1, 0}); math.Abs(sim-1) > 1e-6 {
		t.Fatalf("identical cosine = %v, want 1", sim)
	}
	if sim := CosineSimilarity([]float32{1, 0}, []float32{0, 1}); math.Abs(sim) > 1e-6 {
		t.Fatalf("orthogonal cosine = %v, want 0", sim)
	}
	if sim := CosineSimilarity([]float32{1, 0}, []float32{1}); sim != 0 {
		t.Fatalf("mismatched cosine = %v, want 0", sim)
	}

	recs := []MemoryRecord{
		{ID: 1, Content: "lexical first but semantically unrelated"},
		{ID: 2, Content: "OAuth token expired"},
	}
	// Query is orthogonal to rec 1 and identical to rec 2.
	// rec 1: 0.55*1.0 + 0.45*0.0 = 0.55; rec 2: 0.55*0.5 + 0.45*1.0 = 0.725.
	reranked := HybridRerankMemories(context.Background(), stubEmbedder{
		vecs: [][]float32{{0, 1}, {1, 0}, {0, 1}},
	}, "认证报错", recs)
	if len(reranked) != 2 || reranked[0].ID != 2 {
		t.Fatalf("expected semantic match ID=2 promoted first, got %+v", reranked)
	}

	// Graceful fallback on embedder error or nil embedder.
	fallback := HybridRerankMemories(context.Background(), stubEmbedder{err: errors.New("timeout")}, "q", recs)
	if fallback[0].ID != 1 {
		t.Fatalf("expected original order on error, got %+v", fallback)
	}
	nilFallback := HybridRerankMemories(context.Background(), nil, "q", recs)
	if nilFallback[0].ID != 1 {
		t.Fatalf("expected original order with nil embedder, got %+v", nilFallback)
	}
}

func TestOpenAIMemoryEmbedderHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/embeddings" {
			http.Error(w, "bad path", http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk-emb" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"index": 1, "embedding": []float32{0, 1}},
				{"index": 0, "embedding": []float32{1, 0}},
			},
		})
	}))
	defer srv.Close()

	emb := &OpenAIMemoryEmbedder{
		Endpoint: srv.URL + "/v1",
		Model:    "text-embedding-3-small",
		APIKey:   "sk-emb",
	}
	vecs, err := emb.Embed(context.Background(), []string{"a", "b"})
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if len(vecs) != 2 || vecs[0][0] != 1 || vecs[1][1] != 1 {
		t.Fatalf("unexpected reordered vectors: %+v", vecs)
	}
}

func TestMemoryIndexSearchAppliesHybridRerank(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	idx, err := OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	if err := idx.Add("project", cwd, "auth token cache settings", "auth,cache"); err != nil {
		t.Fatal(err)
	}
	if err := idx.Add("project", cwd, "oauth expired refresh guide", "auth,oauth"); err != nil {
		t.Fatal(err)
	}
	prev := memoryEmbedderOverride
	t.Cleanup(func() { memoryEmbedderOverride = prev })
	memoryEmbedderOverride = stubEmbedder{
		vecs: [][]float32{{0, 1}, {1, 0}, {0, 1}},
	}
	hits, err := idx.Search(cwd, "auth", 5)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 2 {
		t.Fatalf("expected 2 hits, got %+v", hits)
	}
	if !strings.Contains(hits[0].Content, "oauth") {
		t.Fatalf("expected hybrid semantic rerank to promote oauth entry first, got %+v", hits)
	}
}
