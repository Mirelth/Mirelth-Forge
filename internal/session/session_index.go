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
	f, err := os.CreateTemp(filepath.Dir(path), ".summary-*.tmp")
	if err != nil {
		return
	}
	tmp := f.Name()
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
	}
}

// storedSession describes one on-disk session in either the append-only log
// layout (sessions/<id>/) or the legacy single-file layout (sessions/<id>.json).
type storedSession struct {
	id   string
	path string // storage file used as the cache-invalidation key
	info os.FileInfo
	log  bool
}

// listStoredSessions enumerates session storage, preferring the append-only log
// layout when both it and a legacy JSON exist for the same id.
func listStoredSessions(dataDir string) ([]storedSession, error) {
	dir := filepath.Join(dataDir, "sessions")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	logIDs := map[string]bool{}
	var out []storedSession
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || strings.HasPrefix(name, ".") || !IsValidID(name) {
			continue
		}
		var info os.FileInfo
		for _, candidate := range []string{"events.jsonl", "snapshot.json"} {
			fi, statErr := os.Stat(filepath.Join(dir, name, candidate))
			if statErr == nil && !fi.IsDir() {
				info = fi
				break
			}
		}
		if info == nil {
			continue
		}
		logIDs[name] = true
		out = append(out, storedSession{id: name, path: filepath.Join(dir, name), info: info, log: true})
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if id == "" || !IsValidID(id) || logIDs[id] {
			continue
		}
		info, infoErr := e.Info()
		if infoErr != nil {
			continue
		}
		out = append(out, storedSession{id: id, path: filepath.Join(dir, name), info: info})
	}
	return out, nil
}

// loadSessionSummaryAndText returns the summary and cached search text for a
// session, refreshing the sidecar when the session changed or has no cache.
func loadSessionSummaryAndText(dataDir string, entry storedSession) (SessionSummary, string, bool) {
	id := entry.id
	if id == "" || entry.info == nil {
		return SessionSummary{}, "", false
	}
	if raw, err := os.ReadFile(sessionCachePath(dataDir, id)); err == nil {
		var cached sessionCacheEntry
		if json.Unmarshal(raw, &cached) == nil &&
			cached.MTime == entry.info.ModTime().UnixNano() &&
			cached.Size == entry.info.Size() &&
			cached.Summary.ID == id {
			return cached.Summary, cached.SearchText, true
		}
	}
	var tree *Tree
	if entry.log {
		loaded, err := Load(dataDir, id)
		if err != nil {
			return SessionSummary{}, "", false
		}
		tree = loaded
	} else {
		raw, err := os.ReadFile(entry.path)
		if err != nil {
			return SessionSummary{}, "", false
		}
		var legacy Tree
		if err := json.Unmarshal(raw, &legacy); err != nil || legacy.ID == "" {
			return SessionSummary{}, "", false
		}
		tree = &legacy
	}
	summary := SessionSummary{
		ID:            tree.ID,
		Title:         tree.Title,
		Cwd:           tree.Cwd,
		CurrentBranch: tree.CurrentBranch,
		NodeCount:     len(tree.Nodes),
		UpdatedAt:     tree.UpdatedAt,
	}
	if tree.Source != nil {
		summary.Source = tree.Source.Kind
	}
	text := buildSessionSearchText(tree)
	writeSessionCache(dataDir, id, entry.info, summary, text)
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
	entries, err := listStoredSessions(dataDir)
	if err != nil {
		return nil, err
	}
	normFilter := ""
	if strings.TrimSpace(cwdFilter) != "" {
		normFilter = filepath.Clean(cwdFilter)
	}
	type rankedSession struct {
		summary SessionSummary
		score   float64
	}
	qLower := strings.ToLower(q)
	qTokens := sessionSearchTokens(q)
	var ranked []rankedSession
	for _, entry := range entries {
		summary, text, ok := loadSessionSummaryAndText(dataDir, entry)
		if !ok {
			continue
		}
		if normFilter != "" && !strings.EqualFold(filepath.Clean(summary.Cwd), normFilter) {
			continue
		}
		snippet := makeSessionSnippet(text, q, 60)
		titleHit := strings.Contains(strings.ToLower(summary.Title), qLower)
		score := 0.0
		if titleHit {
			score += 3.0
		}
		if snippet != "" {
			score += 4.0
		}
		if len(qTokens) > 1 {
			docTokens := make(map[string]struct{})
			for _, tok := range sessionSearchTokens(summary.Title + " " + text) {
				docTokens[tok] = struct{}{}
			}
			matched := 0.0
			firstHitTok := ""
			for _, tok := range qTokens {
				if _, ok := docTokens[tok]; ok {
					matched += ftsTokenWeight(tok)
					if firstHitTok == "" {
						firstHitTok = tok
					}
				}
			}
			if matched > 0 {
				totalW := 0.0
				for _, tok := range qTokens {
					totalW += ftsTokenWeight(tok)
				}
				if totalW > 0 {
					score += (matched / totalW) * 5.0
				}
				if snippet == "" && firstHitTok != "" {
					snippet = makeSessionSnippet(text, firstHitTok, 60)
				}
			}
		}
		if score <= 0 {
			continue
		}
		if snippet == "" {
			snippet = summary.Title
		}
		summary.Snippet = snippet
		ranked = append(ranked, rankedSession{summary: summary, score: score})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return ranked[i].summary.UpdatedAt > ranked[j].summary.UpdatedAt
	})
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}
	out := make([]SessionSummary, len(ranked))
	for i, r := range ranked {
		out[i] = r.summary
	}
	return out, nil
}

// sessionSearchTokens keeps kebab-case/snake_case identifiers intact while
// splitting CJK runs into overlapping 2-grams for bilingual transcript recall.
func sessionSearchTokens(text string) []string {
	tokens := make([]string, 0, 12)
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
			add(strings.ToLower(string(runes[i:j])))
			i = j
		default:
			i++
		}
	}
	return tokens
}
