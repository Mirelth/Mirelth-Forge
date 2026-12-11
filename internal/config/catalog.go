package config

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

// models_catalog.json is generated from a models.dev snapshot by
// scripts/gen_models_catalog.mjs. It stays embedded so the model directory is
// available offline; update the snapshot when a provider adds models.
//
//go:embed models_catalog.json
var modelsCatalogJSON []byte

// CatalogProvider is one provider entry from the offline models.dev snapshot.
type CatalogProvider struct {
	ID   string   `json:"id"`
	Name string   `json:"name"`
	API  string   `json:"api,omitempty"`
	Env  []string `json:"env,omitempty"`
	NPM  string   `json:"npm,omitempty"`
	Doc  string   `json:"doc,omitempty"`
}

// CatalogModel is one model entry from the offline models.dev snapshot.
type CatalogModel struct {
	ID         string  `json:"id"`
	Provider   string  `json:"provider"`
	Name       string  `json:"name"`
	Context    int     `json:"context"`
	Output     int     `json:"output"`
	Input      float64 `json:"input"`
	OutputCost float64 `json:"output_cost"`
	CacheRead  float64 `json:"cache_read"`
	Reasoning  bool    `json:"reasoning"`
	ToolCall   bool    `json:"tool_call"`
	Vision     bool    `json:"vision"`
}

// CatalogSnapshot is the generated file format.
type CatalogSnapshot struct {
	Source    string            `json:"source"`
	UpdatedAt string            `json:"updated_at"`
	ETag      string            `json:"etag"`
	Providers []CatalogProvider `json:"providers"`
	Models    []CatalogModel    `json:"models"`
}

var (
	catalogOnce sync.Once
	catalogData CatalogSnapshot
	catalogErr  error
)

func loadCatalogData() CatalogSnapshot {
	catalogOnce.Do(func() {
		catalogErr = json.Unmarshal(modelsCatalogJSON, &catalogData)
	})
	return catalogData
}

// CatalogStats reports the embedded directory size and snapshot date.
func CatalogStats() (providers, models int, updatedAt string, err error) {
	data := loadCatalogData()
	if catalogErr != nil {
		return 0, 0, "", catalogErr
	}
	return len(data.Providers), len(data.Models), data.UpdatedAt, nil
}

// SearchCatalog filters the embedded directory by substring (model id, model
// name, or provider id) and optional exact provider. Results stay sorted by
// provider then model id. limit <= 0 returns every match.
func SearchCatalog(query, provider string, limit int) []CatalogModel {
	data := loadCatalogData()
	if catalogErr != nil {
		return nil
	}
	q := strings.ToLower(strings.TrimSpace(query))
	p := strings.ToLower(strings.TrimSpace(provider))
	out := make([]CatalogModel, 0, 64)
	for _, m := range data.Models {
		if p != "" && strings.ToLower(m.Provider) != p {
			continue
		}
		if q != "" {
			if !strings.Contains(strings.ToLower(m.ID), q) &&
				!strings.Contains(strings.ToLower(m.Name), q) &&
				!strings.Contains(strings.ToLower(m.Provider), q) {
				continue
			}
		}
		out = append(out, m)
		if limit > 0 && len(out) >= limit {
			return out
		}
	}
	return out
}

// LookupCatalogModel resolves an exact id, exact display name, provider-stripped
// id, or unique prefix from the embedded directory.
func LookupCatalogModel(model string) (CatalogModel, bool) {
	data := loadCatalogData()
	if catalogErr != nil {
		return CatalogModel{}, false
	}
	low := strings.ToLower(strings.TrimSpace(model))
	if low == "" {
		return CatalogModel{}, false
	}
	for _, m := range data.Models {
		if strings.ToLower(m.ID) == low || strings.ToLower(m.Name) == low {
			return m, true
		}
	}
	if idx := strings.LastIndexByte(low, '/'); idx >= 0 {
		tail := low[idx+1:]
		for _, m := range data.Models {
			if strings.ToLower(m.ID) == tail {
				return m, true
			}
		}
	}
	var best CatalogModel
	bestLen := 0
	for _, m := range data.Models {
		id := strings.ToLower(m.ID)
		if strings.HasPrefix(low, id) && len(id) > bestLen {
			best, bestLen = m, len(id)
		}
	}
	if bestLen > 0 {
		return best, true
	}
	return CatalogModel{}, false
}

// Spec converts a catalog entry to the existing pricing/context shape.
func (m CatalogModel) Spec() ModelSpec {
	return ModelSpec{
		ID:                   m.ID,
		Provider:             m.Provider,
		ContextWindow:        m.Context,
		PromptPricePer1M:     m.Input,
		CompletionPricePer1M: m.OutputCost,
		CacheReadPer1M:       m.CacheRead,
		ToolCall:             m.ToolCall,
		Vision:               m.Vision,
		Reasoning:            m.Reasoning,
	}
}

// FormatCatalog renders a human-readable, bounded view of the directory.
func FormatCatalog(query, provider string, limit int) string {
	data := loadCatalogData()
	if catalogErr != nil {
		return fmt.Sprintf("模型目录加载失败：%v", catalogErr)
	}
	matches := SearchCatalog(query, provider, 0)
	var sb strings.Builder
	fmt.Fprintf(&sb, "models.dev 目录：%d providers / %d models（离线快照", len(data.Providers), len(data.Models))
	if data.UpdatedAt != "" {
		fmt.Fprintf(&sb, "，更新于 %s", data.UpdatedAt)
	}
	sb.WriteString("）")
	if strings.TrimSpace(query) != "" || strings.TrimSpace(provider) != "" {
		fmt.Fprintf(&sb, "\n筛选：query=%q provider=%q，命中 %d 条", strings.TrimSpace(query), strings.TrimSpace(provider), len(matches))
	}
	if len(matches) == 0 {
		sb.WriteString("\n未找到匹配项。试试 forge models claude，或 forge models --provider openai")
		return sb.String()
	}
	shown := matches
	if limit > 0 && len(shown) > limit {
		shown = shown[:limit]
	}
	sb.WriteString("\n")
	for _, m := range shown {
		var caps []string
		if m.ToolCall {
			caps = append(caps, "tools")
		}
		if m.Reasoning {
			caps = append(caps, "thinking")
		}
		if m.Vision {
			caps = append(caps, "vision")
		}
		capStr := ""
		if len(caps) > 0 {
			capStr = " [" + strings.Join(caps, ",") + "]"
		}
		fmt.Fprintf(&sb, "  %-22s %-46s ctx=%-6s in=$%-6.2f out=$%-6.2f%s\n",
			m.Provider, m.ID, FormatContextLength(m.Context), m.Input, m.OutputCost, capStr)
	}
	if len(shown) < len(matches) {
		fmt.Fprintf(&sb, "… 仅显示前 %d 条（共 %d 条）；用 --limit 0 或更精确的关键词查看其余。\n", len(shown), len(matches))
	}
	return strings.TrimRight(sb.String(), "\n")
}
