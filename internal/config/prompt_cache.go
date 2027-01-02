package config

import synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"

// openAIUsage is the usage block shared by OpenAI-compatible streaming chunks
// and non-streaming responses. It understands both the OpenAI prompt caching
// breakdown (prompt_tokens_details.cached_tokens) and DeepSeek's
// prompt_cache_hit_tokens / prompt_cache_miss_tokens counters.
type openAIUsage struct {
	PromptTokens         int                        `json:"prompt_tokens"`
	CompletionTokens     int                        `json:"completion_tokens"`
	TotalTokens          int                        `json:"total_tokens"`
	PromptTokensDetails  *openAIPromptTokensDetails `json:"prompt_tokens_details"`
	PromptCacheHitTokens int                        `json:"prompt_cache_hit_tokens"`
	// DeepSeek reports the uncached prompt remainder as prompt_cache_miss_tokens.
	PromptCacheMissTokens int `json:"prompt_cache_miss_tokens"`
}

type openAIPromptTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

func (u *openAIUsage) toSynthUsage() *synth.Usage {
	if u == nil {
		return nil
	}
	return &synth.Usage{
		PromptTokens:     u.PromptTokens,
		CompletionTokens: u.CompletionTokens,
		TotalTokens:      u.TotalTokens,
	}
}

// cacheReadTokens normalizes the provider-specific prompt cache counters into
// a single cache-read total. DeepSeek's hit counter wins when both fields are
// present; when only miss tokens are reported the hit count is derived from
// prompt_tokens - prompt_cache_miss_tokens.
func (u *openAIUsage) cacheReadTokens() int {
	if u == nil {
		return 0
	}
	cached := 0
	if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
		cached = u.PromptTokensDetails.CachedTokens
	}
	if u.PromptCacheHitTokens > cached {
		cached = u.PromptCacheHitTokens
	}
	if cached == 0 && u.PromptCacheMissTokens > 0 && u.PromptTokens > u.PromptCacheMissTokens {
		cached = u.PromptTokens - u.PromptCacheMissTokens
	}
	if cached < 0 {
		return 0
	}
	if u.PromptTokens > 0 && cached > u.PromptTokens {
		cached = u.PromptTokens
	}
	return cached
}

// cacheMissTokens returns the uncached prompt remainder. DeepSeek reports it
// explicitly; for OpenAI-style cached_tokens the remainder is derived from
// prompt_tokens so both protocols report the same split.
func (u *openAIUsage) cacheMissTokens() int {
	if u == nil {
		return 0
	}
	if u.PromptCacheMissTokens > 0 {
		return u.PromptCacheMissTokens
	}
	hit := u.cacheReadTokens()
	if hit > 0 && u.PromptTokens > hit {
		return u.PromptTokens - hit
	}
	return 0
}

// PromptCacheMissProvider is implemented by providers that expose the uncached
// prompt remainder (DeepSeek prompt_cache_miss_tokens) alongside CacheStats.
type PromptCacheMissProvider interface {
	CacheMissTokens() int
}
