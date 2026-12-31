package session

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"strings"
	"time"
)

// memoryEmbeddingModel resolves the cache key for an embedder. Embedders that
// expose EmbeddingModel() get exact model-versioned caching; others fall back
// to their concrete type name.
func memoryEmbeddingModel(emb MemoryEmbedder) string {
	if emb == nil {
		return ""
	}
	if m, ok := emb.(interface{ EmbeddingModel() string }); ok {
		if name := strings.TrimSpace(m.EmbeddingModel()); name != "" {
			return name
		}
	}
	return fmt.Sprintf("%T", emb)
}

func encodeEmbeddingVector(vec []float32) []byte {
	if len(vec) == 0 {
		return nil
	}
	out := make([]byte, len(vec)*4)
	for i, v := range vec {
		binary.LittleEndian.PutUint32(out[i*4:], math.Float32bits(v))
	}
	return out
}

func decodeEmbeddingVector(raw []byte, dim int) []float32 {
	if len(raw) == 0 || len(raw)%4 != 0 {
		return nil
	}
	if dim > 0 && len(raw) != dim*4 {
		return nil
	}
	out := make([]float32, len(raw)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
	}
	return out
}

func memoryQueryHash(query string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(query)))
	return hex.EncodeToString(sum[:])
}

// loadMemoryEmbeddings returns persisted vectors for ids under model.
func (m *MemoryIndex) loadMemoryEmbeddings(ids []int64, model string) (map[int64][]float32, error) {
	out := map[int64][]float32{}
	if m == nil || m.db == nil || len(ids) == 0 || strings.TrimSpace(model) == "" {
		return out, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, 0, len(ids)+1)
	args = append(args, model)
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}
	rows, err := m.db.Query(
		`SELECT memory_id, dim, vector FROM memory_embeddings
		 WHERE model=? AND memory_id IN (`+strings.Join(placeholders, ",")+`)`,
		args...,
	)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var dim int
		var raw []byte
		if err := rows.Scan(&id, &dim, &raw); err != nil {
			return out, err
		}
		if vec := decodeEmbeddingVector(raw, dim); len(vec) > 0 {
			out[id] = vec
		}
	}
	return out, rows.Err()
}

func (m *MemoryIndex) saveMemoryEmbedding(id int64, model string, vec []float32) error {
	if m == nil || m.db == nil || id <= 0 || len(vec) == 0 {
		return nil
	}
	raw := encodeEmbeddingVector(vec)
	_, err := m.db.Exec(
		`INSERT INTO memory_embeddings(memory_id, model, dim, vector, updated_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(memory_id) DO UPDATE SET model=excluded.model, dim=excluded.dim,
		   vector=excluded.vector, updated_at=excluded.updated_at`,
		id, model, len(vec), raw, time.Now().UnixMilli(),
	)
	return err
}

func (m *MemoryIndex) loadQueryEmbedding(model, query string) ([]float32, bool) {
	if m == nil || m.db == nil || strings.TrimSpace(model) == "" || strings.TrimSpace(query) == "" {
		return nil, false
	}
	var dim int
	var raw []byte
	err := m.db.QueryRow(
		`SELECT dim, vector FROM memory_query_embeddings WHERE model=? AND query_hash=?`,
		model, memoryQueryHash(query),
	).Scan(&dim, &raw)
	if err != nil {
		return nil, false
	}
	vec := decodeEmbeddingVector(raw, dim)
	return vec, len(vec) > 0
}

func (m *MemoryIndex) saveQueryEmbedding(model, query string, vec []float32) error {
	if m == nil || m.db == nil || strings.TrimSpace(model) == "" || strings.TrimSpace(query) == "" || len(vec) == 0 {
		return nil
	}
	_, err := m.db.Exec(
		`INSERT INTO memory_query_embeddings(model, query_hash, dim, vector, updated_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(model, query_hash) DO UPDATE SET dim=excluded.dim, vector=excluded.vector, updated_at=excluded.updated_at`,
		model, memoryQueryHash(query), len(vec), encodeEmbeddingVector(vec), time.Now().UnixMilli(),
	)
	return err
}

// hybridRerankPersisted reranks candidates using persisted memory vectors and
// a cached query vector, embedding (and persisting) only cache misses. On any
// embedder failure it degrades gracefully to the lexical ordering.
func (m *MemoryIndex) hybridRerankPersisted(ctx context.Context, emb MemoryEmbedder, query string, recs []MemoryRecord, limit int) []MemoryRecord {
	fallback := func() []MemoryRecord {
		if limit > 0 && len(recs) > limit {
			return recs[:limit]
		}
		return recs
	}
	if emb == nil || m == nil || m.db == nil || strings.TrimSpace(query) == "" || len(recs) == 0 {
		return fallback()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	model := memoryEmbeddingModel(emb)
	ids := make([]int64, 0, len(recs))
	for _, r := range recs {
		if r.ID > 0 {
			ids = append(ids, r.ID)
		}
	}
	cached, err := m.loadMemoryEmbeddings(ids, model)
	if err != nil {
		return fallback()
	}
	queryVec, queryCached := m.loadQueryEmbedding(model, query)

	var need []string
	if !queryCached {
		need = append(need, query)
	}
	var missing []int
	for i, r := range recs {
		if _, ok := cached[r.ID]; !ok {
			missing = append(missing, i)
			need = append(need, r.Content)
		}
	}
	if len(need) > 0 {
		vecs, eerr := emb.Embed(ctx, need)
		if eerr != nil || len(vecs) != len(need) {
			return fallback()
		}
		offset := 0
		if !queryCached {
			queryVec = vecs[0]
			offset = 1
			if len(queryVec) > 0 {
				_ = m.saveQueryEmbedding(model, query, queryVec)
			}
		}
		for _, idx := range missing {
			vec := vecs[offset]
			offset++
			if len(vec) == 0 {
				continue
			}
			cached[recs[idx].ID] = vec
			_ = m.saveMemoryEmbedding(recs[idx].ID, model, vec)
		}
	}
	vecs := make([][]float32, len(recs))
	for i, r := range recs {
		vec, ok := cached[r.ID]
		if !ok || len(vec) == 0 {
			return fallback()
		}
		vecs[i] = vec
	}
	if len(queryVec) == 0 {
		return fallback()
	}
	reranked := rerankMemoriesWithVectors(queryVec, recs, vecs)
	if limit > 0 && len(reranked) > limit {
		reranked = reranked[:limit]
	}
	return reranked
}
