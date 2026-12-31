package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	memoryEmbedUsageMu      sync.RWMutex
	memoryEmbedUsageHandler func(model string, promptTokens, totalTokens int)
)

// SetMemoryEmbedUsageHandler installs a process-wide callback invoked whenever
// an OpenAIMemoryEmbedder HTTP response includes token usage.
func SetMemoryEmbedUsageHandler(fn func(model string, promptTokens, totalTokens int)) {
	memoryEmbedUsageMu.Lock()
	memoryEmbedUsageHandler = fn
	memoryEmbedUsageMu.Unlock()
}

// MemoryEmbedder computes dense vectors for optional hybrid semantic reranking
// on top of the zero-CGO SQLite FTS5 v3 lexical index.
type MemoryEmbedder interface {
	Embed(ctx context.Context, inputs []string) ([][]float32, error)
}

// OpenAIMemoryEmbedder calls any OpenAI-compatible /embeddings endpoint with a
// tight 3-second timeout and zero CGO dependencies.
type OpenAIMemoryEmbedder struct {
	Endpoint string
	Model    string
	APIKey   string
	Client   *http.Client
	OnUsage  func(model string, promptTokens, totalTokens int)
}

// memoryEmbedderOverride lets tests inject a deterministic embedder into
// MemoryIndex.Search without touching process env or external HTTP endpoints.
var memoryEmbedderOverride MemoryEmbedder

func activeMemoryEmbedder() MemoryEmbedder {
	if memoryEmbedderOverride != nil {
		return memoryEmbedderOverride
	}
	return MemoryEmbedderFromEnv()
}

// MemoryEmbedderFromEnv returns an opt-in OpenAIMemoryEmbedder when both
// FORGE_MEMORY_EMBED_URL and FORGE_MEMORY_EMBED_MODEL are configured, or nil
// when semantic reranking is disabled (the default).
func MemoryEmbedderFromEnv() MemoryEmbedder {
	url := strings.TrimSpace(os.Getenv("FORGE_MEMORY_EMBED_URL"))
	model := strings.TrimSpace(os.Getenv("FORGE_MEMORY_EMBED_MODEL"))
	if url == "" || model == "" {
		return nil
	}
	return &OpenAIMemoryEmbedder{
		Endpoint: url,
		Model:    model,
		APIKey:   strings.TrimSpace(os.Getenv("FORGE_MEMORY_EMBED_API_KEY")),
		Client:   &http.Client{Timeout: 3 * time.Second},
	}
}

// EmbeddingModel returns the stable model identifier used as the vector cache key.
func (e *OpenAIMemoryEmbedder) EmbeddingModel() string {
	if e == nil {
		return ""
	}
	return strings.TrimSpace(e.Model)
}

func (e *OpenAIMemoryEmbedder) Embed(ctx context.Context, inputs []string) ([][]float32, error) {
	if e == nil || strings.TrimSpace(e.Endpoint) == "" || strings.TrimSpace(e.Model) == "" {
		return nil, fmt.Errorf("memory embedder not configured")
	}
	if len(inputs) == 0 {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	bodyBytes, err := json.Marshal(map[string]any{
		"model": e.Model,
		"input": inputs,
	})
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(strings.TrimSpace(e.Endpoint), "/")
	if !strings.HasSuffix(strings.ToLower(endpoint), "/embeddings") {
		endpoint += "/embeddings"
	}
	req, err := http.NewRequestWithContext(cCtx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if e.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.APIKey)
	}
	client := e.Client
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("embedding HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
		Usage *struct {
			PromptTokens int `json:"prompt_tokens"`
			TotalTokens  int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	if parsed.Usage != nil && (parsed.Usage.PromptTokens > 0 || parsed.Usage.TotalTokens > 0) {
		m := strings.TrimSpace(e.Model)
		if e.OnUsage != nil {
			e.OnUsage(m, parsed.Usage.PromptTokens, parsed.Usage.TotalTokens)
		} else {
			memoryEmbedUsageMu.RLock()
			fn := memoryEmbedUsageHandler
			memoryEmbedUsageMu.RUnlock()
			if fn != nil {
				fn(m, parsed.Usage.PromptTokens, parsed.Usage.TotalTokens)
			}
		}
	}
	if len(parsed.Data) != len(inputs) {
		return nil, fmt.Errorf("embedding count mismatch: got %d, want %d", len(parsed.Data), len(inputs))
	}
	out := make([][]float32, len(inputs))
	for i, item := range parsed.Data {
		idx := item.Index
		if idx < 0 || idx >= len(out) {
			idx = i
		}
		out[idx] = item.Embedding
	}
	return out, nil
}

// CosineSimilarity computes cosine similarity between two equal-length vectors.
// Mismatched or zero-norm vectors return 0.
func CosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		av, bv := float64(a[i]), float64(b[i])
		dot += av * bv
		normA += av * av
		normB += bv * bv
	}
	if normA <= 0 || normB <= 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

// HybridRerankMemories blends lexical FTS rank (weight 0.55) with cosine
// similarity (weight 0.45). When emb is nil or fails, it falls back gracefully
// and returns recs in their original order. Lexical scores come from the real
// BM25/coverage rank plus importance and recency decay when present; records
// without a lexical rank keep positional order.
func HybridRerankMemories(ctx context.Context, emb MemoryEmbedder, query string, recs []MemoryRecord) []MemoryRecord {
	out := append([]MemoryRecord(nil), recs...)
	if emb == nil || strings.TrimSpace(query) == "" || len(out) <= 1 {
		return out
	}
	inputs := make([]string, 0, len(out)+1)
	inputs = append(inputs, query)
	for _, r := range out {
		inputs = append(inputs, r.Content)
	}
	vecs, err := emb.Embed(ctx, inputs)
	if err != nil || len(vecs) != len(inputs) {
		return out
	}
	return rerankMemoriesWithVectors(vecs[0], out, vecs[1:])
}

// rerankMemoriesWithVectors fuses normalized lexical scores (BM25/coverage +
// importance * decay) with semantic cosine similarity. If every record lacks a
// lexical rank (rank == 0), positional order is used as the lexical signal.
func rerankMemoriesWithVectors(qVec []float32, recs []MemoryRecord, vecs [][]float32) []MemoryRecord {
	out := append([]MemoryRecord(nil), recs...)
	if len(out) == 0 || len(vecs) != len(out) {
		return out
	}
	now := time.Now().UnixMilli()
	lex := make([]float64, len(out))
	maxLex := 0.0
	for i, r := range out {
		lex[i] = memoryRankScore(r, now)
		if lex[i] > maxLex {
			maxLex = lex[i]
		}
	}
	type scored struct {
		rec   MemoryRecord
		score float64
		orig  int
	}
	items := make([]scored, len(out))
	n := float64(len(out))
	for i, r := range out {
		var lexical float64
		if maxLex > 0 {
			lexical = lex[i] / maxLex
		} else {
			lexical = 1.0 - float64(i)/n
		}
		semScore := CosineSimilarity(qVec, vecs[i])
		if semScore < 0 {
			semScore = 0
		}
		items[i] = scored{rec: r, score: 0.55*lexical + 0.45*semScore, orig: i}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].score != items[j].score {
			return items[i].score > items[j].score
		}
		return items[i].orig < items[j].orig
	})
	for i := range items {
		out[i] = items[i].rec
	}
	return out
}
