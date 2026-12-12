package config

import (
	"fmt"
	"sort"
	"strings"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// ModelSpec captures context limits, token/cache pricing (USD per 1M tokens),
// and modality/reasoning capabilities for known LLM models.
type ModelSpec struct {
	ID                   string
	Provider             string
	ContextWindow        int
	PromptPricePer1M     float64
	CompletionPricePer1M float64
	CacheReadPer1M       float64
	ToolCall             bool
	Vision               bool
	Reasoning            bool
}

// Capabilities returns the model's advertised capability labels for /model and
// the catalog. "cache" means a discounted cache-read price is known.
// ModelSupports reports whether the named model advertises the given capability
// ("tools", "thinking", "vision", "cache"). Models outside both the curated and
// embedded catalogs are assumed capable so custom endpoints keep every feature
// unless their metadata says otherwise.
func ModelSupports(model, capability string) bool {
	spec, ok := LookupModel(model)
	if !ok {
		return true
	}
	switch capability {
	case "tools":
		return spec.ToolCall
	case "thinking":
		return spec.Reasoning
	case "vision":
		return spec.Vision
	case "cache":
		return spec.CacheReadPer1M > 0
	default:
		return false
	}
}

func (m ModelSpec) Capabilities() []string {
	var out []string
	if m.ToolCall {
		out = append(out, "tools")
	}
	if m.Reasoning {
		out = append(out, "thinking")
	}
	if m.Vision {
		out = append(out, "vision")
	}
	if m.CacheReadPer1M > 0 {
		out = append(out, "cache")
	}
	return out
}

var ModelCatalog = []ModelSpec{
	{ID: "gpt-4.1", Provider: "openai", ContextWindow: 1000000, PromptPricePer1M: 2.00, CompletionPricePer1M: 8.00, CacheReadPer1M: 0.50, Vision: true},
	{ID: "gpt-4.1-mini", Provider: "openai", ContextWindow: 1000000, PromptPricePer1M: 0.40, CompletionPricePer1M: 1.60, CacheReadPer1M: 0.10, Vision: true},
	{ID: "gpt-4o", Provider: "openai", ContextWindow: 128000, PromptPricePer1M: 2.50, CompletionPricePer1M: 10.00, CacheReadPer1M: 1.25, Vision: true},
	{ID: "gpt-4o-mini", Provider: "openai", ContextWindow: 128000, PromptPricePer1M: 0.15, CompletionPricePer1M: 0.60, CacheReadPer1M: 0.075, Vision: true},
	{ID: "o3", Provider: "openai", ContextWindow: 200000, PromptPricePer1M: 2.00, CompletionPricePer1M: 8.00, CacheReadPer1M: 0.50, Vision: true, Reasoning: true},
	{ID: "o4-mini", Provider: "openai", ContextWindow: 200000, PromptPricePer1M: 1.10, CompletionPricePer1M: 4.40, CacheReadPer1M: 0.275, Vision: true, Reasoning: true},
	{ID: "claude-opus-4-1", Provider: "anthropic", ContextWindow: 200000, PromptPricePer1M: 15.00, CompletionPricePer1M: 75.00, CacheReadPer1M: 1.50, Vision: true, Reasoning: true},
	{ID: "claude-sonnet-4-5", Provider: "anthropic", ContextWindow: 200000, PromptPricePer1M: 3.00, CompletionPricePer1M: 15.00, CacheReadPer1M: 0.30, Vision: true, Reasoning: true},
	{ID: "claude-3-7-sonnet", Provider: "anthropic", ContextWindow: 200000, PromptPricePer1M: 3.00, CompletionPricePer1M: 15.00, CacheReadPer1M: 0.30, Vision: true, Reasoning: true},
	{ID: "claude-3-5-haiku", Provider: "anthropic", ContextWindow: 200000, PromptPricePer1M: 0.80, CompletionPricePer1M: 4.00, CacheReadPer1M: 0.08, Vision: true},
	{ID: "gemini-2.5-pro", Provider: "gemini", ContextWindow: 1000000, PromptPricePer1M: 1.25, CompletionPricePer1M: 10.00, CacheReadPer1M: 0.31, Vision: true, Reasoning: true},
	{ID: "gemini-2.5-flash", Provider: "gemini", ContextWindow: 1000000, PromptPricePer1M: 0.30, CompletionPricePer1M: 2.50, CacheReadPer1M: 0.075, Vision: true, Reasoning: true},
	{ID: "deepseek-chat", Provider: "deepseek", ContextWindow: 128000, PromptPricePer1M: 0.27, CompletionPricePer1M: 1.10, CacheReadPer1M: 0.07},
	{ID: "deepseek-reasoner", Provider: "deepseek", ContextWindow: 128000, PromptPricePer1M: 0.55, CompletionPricePer1M: 2.19, CacheReadPer1M: 0.14, Reasoning: true},
	{ID: "qwen3-coder-plus", Provider: "qwen", ContextWindow: 256000, PromptPricePer1M: 0.50, CompletionPricePer1M: 2.00, CacheReadPer1M: 0.10},
	{ID: "qwen-plus", Provider: "qwen", ContextWindow: 128000, PromptPricePer1M: 0.40, CompletionPricePer1M: 1.20, CacheReadPer1M: 0.10},
	{ID: "qwen-max", Provider: "qwen", ContextWindow: 128000, PromptPricePer1M: 1.60, CompletionPricePer1M: 6.40, CacheReadPer1M: 0.40},
	{ID: "glm-4.5", Provider: "glm", ContextWindow: 128000, PromptPricePer1M: 0.50, CompletionPricePer1M: 2.00, CacheReadPer1M: 0.12, Reasoning: true},
	{ID: "glm-4", Provider: "glm", ContextWindow: 128000, PromptPricePer1M: 0.70, CompletionPricePer1M: 0.70, CacheReadPer1M: 0.20},
	{ID: "mistral-large-latest", Provider: "mistral", ContextWindow: 128000, PromptPricePer1M: 2.00, CompletionPricePer1M: 6.00, CacheReadPer1M: 0.50},
	{ID: "command-r-plus", Provider: "cohere", ContextWindow: 128000, PromptPricePer1M: 2.50, CompletionPricePer1M: 10.00, CacheReadPer1M: 0.60},
	{ID: "anthropic/claude-sonnet-4", Provider: "openrouter", ContextWindow: 200000, PromptPricePer1M: 3.00, CompletionPricePer1M: 15.00, CacheReadPer1M: 0.30, Vision: true, Reasoning: true},
}

// SynthPricingMap returns the pricing table formatted for synth.NewCostTracker.
func SynthPricingMap() map[string]synth.ModelPricing {
	out := make(map[string]synth.ModelPricing, len(ModelCatalog))
	for _, m := range ModelCatalog {
		out[m.ID] = synth.ModelPricing{
			Model:                m.ID,
			Provider:             m.Provider,
			PromptPricePer1M:     m.PromptPricePer1M,
			CompletionPricePer1M: m.CompletionPricePer1M,
		}
	}
	return out
}

// LookupModel resolves model metadata by exact or prefix match (case-insensitive).
func LookupModel(model string) (ModelSpec, bool) {
	low := strings.ToLower(strings.TrimSpace(model))
	if low == "" {
		return ModelSpec{}, false
	}
	if spec, ok := lookupRuntimeModel(low); ok {
		return spec, true
	}
	for _, m := range ModelCatalog {
		if strings.ToLower(m.ID) == low {
			m.ToolCall = true
			return m, true
		}
	}
	// Strip provider prefix e.g. "openai/gpt-4o"
	if idx := strings.LastIndexByte(low, '/'); idx >= 0 {
		tail := low[idx+1:]
		for _, m := range ModelCatalog {
			if strings.ToLower(m.ID) == tail {
				m.ToolCall = true
				return m, true
			}
		}
		low = tail
	}
	bestIdx := -1
	bestLen := 0
	for i, m := range ModelCatalog {
		id := strings.ToLower(m.ID)
		if strings.HasPrefix(low, id) && len(id) > bestLen {
			bestIdx = i
			bestLen = len(id)
		}
	}
	if bestIdx >= 0 {
		m := ModelCatalog[bestIdx]
		m.ToolCall = true
		return m, true
	}
	// Fall back to the embedded models.dev directory for context/pricing of
	// providers and models not in the curated table.
	if m, ok := LookupCatalogModel(model); ok {
		return m.Spec(), true
	}
	return ModelSpec{}, false
}

// EstimateCostUSD calculates turn USD cost with optional cache-read discount.
func EstimateCostUSD(model string, inTok, outTok, cachedTok int) float64 {
	spec, ok := LookupModel(model)
	if !ok {
		return 0
	}
	if cachedTok < 0 {
		cachedTok = 0
	}
	if cachedTok > inTok {
		cachedTok = inTok
	}
	uncached := inTok - cachedTok
	cost := (float64(uncached)*spec.PromptPricePer1M +
		float64(cachedTok)*spec.CacheReadPer1M +
		float64(outTok)*spec.CompletionPricePer1M) / 1_000_000.0
	return cost
}

// FormatModelCatalog formats available models (optionally filtered by provider).
func FormatModelCatalog(providerFilter string) string {
	filter := strings.ToLower(strings.TrimSpace(providerFilter))
	list := make([]ModelSpec, 0, len(ModelCatalog))
	for _, m := range ModelCatalog {
		if filter != "" && strings.ToLower(m.Provider) != filter {
			continue
		}
		list = append(list, m)
	}
	if len(list) == 0 {
		return fmt.Sprintf("未在内置目录中找到服务商 %q 的模型（可使用任意自定义 --model）。", providerFilter)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Provider != list[j].Provider {
			return list[i].Provider < list[j].Provider
		}
		return list[i].ID < list[j].ID
	})
	var sb strings.Builder
	sb.WriteString("内置模型目录与定价（USD / 1M tokens）：")
	for _, m := range list {
		var caps []string
		if m.Vision {
			caps = append(caps, "vision")
		}
		if m.Reasoning {
			caps = append(caps, "thinking")
		}
		capStr := ""
		if len(caps) > 0 {
			capStr = " [" + strings.Join(caps, ",") + "]"
		}
		fmt.Fprintf(&sb, "\n  %-10s %-24s ctx=%-5s in=$%-5.2f out=$%-5.2f cache=$%.2f%s",
			m.Provider, m.ID, FormatContextLength(m.ContextWindow),
			m.PromptPricePer1M, m.CompletionPricePer1M, m.CacheReadPer1M, capStr)
	}
	return sb.String()
}
