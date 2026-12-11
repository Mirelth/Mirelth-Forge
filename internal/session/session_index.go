package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// sessionSearchTextLimit bounds how much conversation text is cached per
// session for full-text session search. The cap keeps 100+ sessions cheap to
// scan while still covering titles and typical recent turns.
const sessionSearchTextLimit = 16000

type sessionCacheEntry struct {
	MTime      int64          `json:"mtime"`
	Size       int64          `json:"size"`
	Summary    SessionSummary `json:"summary"`
	SearchText string         `json:"searchText"`
}

func sessionCachePath(dataDir, id string) string {
	return filepath.Join(dataDir, "sessions", ".summaries", id+".json")
}

func buildSessionSearchText(t *Tree) string {
	var sb strings.Builder
	sb.WriteString(t.Title)
	sb.WriteString("\n")
	seen := make(map[string]bool, len(t.Nodes))
	for _, id := range t.Order {
		n := t.Nodes[id]
		if n == nil || n.Content == "" {
			continue
		}
		seen[id] = true
		if sb.Len() >= sessionSearchTextLimit*4 {
			break
		}
		sb.WriteString(n.Content)
		sb.WriteString("\n")
	}
	// Nodes missing from Order (older sessions) are still searchable.
	for id, n := range t.Nodes {
		if seen[id] || n == nil || n.Content == "" {
			continue
		}
		if sb.Len() >= sessionSearchTextLimit*4 {
			break
		}
		sb.WriteString(n.Content)
		sb.WriteString("\n")
	}
	runes := []rune(sb.String())
	if len(runes) > sessionSearchTextLimit {
		runes = runes[:sessionSearchTextLimit]
	}
	return string(runes)
}

func writeSessionCache(dataDir, id string, info os.FileInfo, summary SessionSummary, searchText string) {
	entry := sessionCacheEntry{
		MTime:      info.ModTime().UnixNano(),
		Size:       info.Size(),
		Summary:    summary,
		SearchText: searchText,
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return
	}
	path := sessionCachePath(dataDir, id)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// loadSessionSummaryAndText returns the summary and cached search text for a
// session file, refreshing the sidecar when the session changed or has no cache.
func loadSessionSummaryAndText(dataDir, path string, info os.FileInfo) (SessionSummary, string, bool) {
	id := strings.TrimSuffix(filepath.Base(path), ".json")
	if id == "" {
		return SessionSummary{}, "", false
	}
	if raw, err := os.ReadFile(sessionCachePath(dataDir, id)); err == nil {
		var entry sessionCacheEntry
		if json.Unmarshal(raw, &entry) == nil &&
			entry.MTime == info.ModTime().UnixNano() &&
			entry.Size == info.Size() &&
			entry.Summary.ID == id {
			return entry.Summary, entry.SearchText, true
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return SessionSummary{}, "", false
	}
	var t Tree
	if err := json.Unmarshal(raw, &t); err != nil || t.ID == "" {
		return SessionSummary{}, "", false
	}
	summary := SessionSummary{
		ID:            t.ID,
		Title:         t.Title,
		Cwd:           t.Cwd,
		CurrentBranch: t.CurrentBranch,
		NodeCount:     len(t.Nodes),
		UpdatedAt:     t.UpdatedAt,
	}
	text := buildSessionSearchText(&t)
	writeSessionCache(dataDir, id, info, summary, text)
	return summary, text, true
}

func makeSessionSnippet(text, query string, radius int) string {
	if radius <= 0 {
		radius = 60
	}
	runes := []rune(text)
	if len(runes) == 0 || query == "" {
		return ""
	}
	low := []rune(strings.ToLower(text))
	q := []rune(strings.ToLower(query))
	if len(q) == 0 || len(q) > len(low) {
		return ""
	}
	idx := -1
	for i := 0; i+len(q) <= len(low); i++ {
		match := true
		for j := range q {
			if low[i+j] != q[j] {
				match = false
				break
			}
		}
		if match {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ""
	}
	start := idx - radius
	if start < 0 {
		start = 0
	}
	end := idx + len(q) + radius
	if end > len(runes) {
		end = len(runes)
	}
	snippet := strings.TrimSpace(string(runes[start:end]))
	snippet = strings.Join(strings.Fields(snippet), " ")
	if start > 0 {
		snippet = "…" + snippet
	}
	if end < len(runes) {
		snippet += "…"
	}
	return snippet
}

// SearchSessions searches titles and cached conversation text across saved
// sessions, returning newest-first matches with a highlighted snippet. It
// reuses the summary sidecars written by ListSessions, so repeat searches over
// a hundred sessions touch small files instead of re-parsing every transcript.
func SearchSessions(dataDir, cwdFilter, query string, limit int) ([]SessionSummary, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return ListSessions(dataDir, cwdFilter, limit)
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	dir := filepath.Join(dataDir, "sessions")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	normFilter := ""
	if strings.TrimSpace(cwdFilter) != "" {
		normFilter = filepath.Clean(cwdFilter)
	}
	var out []SessionSummary
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		summary, text, ok := loadSessionSummaryAndText(dataDir, filepath.Join(dir, e.Name()), info)
		if !ok {
			continue
		}
		if normFilter != "" && !strings.EqualFold(filepath.Clean(summary.Cwd), normFilter) {
			continue
		}
		snippet := makeSessionSnippet(text, q, 60)
		titleHit := strings.Contains(strings.ToLower(summary.Title), strings.ToLower(q))
		if snippet == "" && !titleHit {
			continue
		}
		if snippet == "" {
			snippet = summary.Title
		}
		summary.Snippet = snippet
		out = append(out, summary)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt > out[j].UpdatedAt
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
