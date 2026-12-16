package config

import (
	"fmt"
	"strings"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

type providerFactory func(synth.Config) (synth.Provider, error)

// providerFactories is the single place that maps a provider name to its
// constructor. OpenAI-compatible providers (including openrouter and
// siliconflow) share the OpenAI constructor; unknown names also fall back to
// it so a custom endpoint only needs a --base-url and a model name.
var providerFactories = map[string]providerFactory{
	"ollama": func(c synth.Config) (synth.Provider, error) {
		return synth.NewOllamaProvider(c)
	},
	"anthropic":    newAnthropicProvider,
	"azure":        newAzureProvider,
	"vertex":       newVertexProvider,
	"bedrock":      newBedrockProvider,
	"azure-openai": newAzureProvider,
	"gemini": func(c synth.Config) (synth.Provider, error) {
		return synth.NewGeminiProvider(c)
	},
	"deepseek": func(c synth.Config) (synth.Provider, error) {
		return synth.NewDeepSeekProvider(c)
	},
	"qwen": func(c synth.Config) (synth.Provider, error) {
		return synth.NewQwenProvider(c)
	},
	"glm": func(c synth.Config) (synth.Provider, error) {
		return synth.NewGLMProvider(c)
	},
	"mistral": func(c synth.Config) (synth.Provider, error) {
		return synth.NewMistralProvider(c)
	},
	"cohere": func(c synth.Config) (synth.Provider, error) {
		return synth.NewCohereProvider(c)
	},
	"openai": func(c synth.Config) (synth.Provider, error) {
		return synth.NewOpenAIProvider(c)
	},
	"openrouter": func(c synth.Config) (synth.Provider, error) {
		return synth.NewOpenAIProvider(c)
	},
	"siliconflow": func(c synth.Config) (synth.Provider, error) {
		return synth.NewOpenAIProvider(c)
	},
}

// BuildProvider constructs a Synth v8.0 LLM Provider wrapped in ResilientProvider for remote calls.
func BuildProvider(cfg Config) (synth.Provider, error) {
	extra := map[string]any{}
	if cfg.ContextLength > 0 {
		extra["context_length"] = cfg.ContextLength
	}
	if cfg.ThinkingEffort != "" {
		extra["reasoning_effort"] = string(cfg.ThinkingEffort)
		extra["thinking_effort"] = string(cfg.ThinkingEffort)
	}
	if cfg.Provider != "demo" && cfg.Provider != "mock" && cfg.Provider != "ollama" {
		extra["prompt_caching"] = true
		extra["cache_control"] = "ephemeral"
	}
	llmCfg := synth.Config{
		APIKey:      cfg.APIKey,
		BaseURL:     cfg.BaseURL,
		Model:       cfg.Model,
		Temperature: cfg.Temperature,
		MaxTokens:   cfg.MaxTokens,
		Extra:       extra,
	}

	if cfg.Provider == "" {
		cfg.Provider = "openai"
	}
	if cfg.Provider == "demo" || cfg.Provider == "mock" {
		return synth.NewDemoProvider(), nil
	}
	factory := providerFactories[cfg.Provider]
	if factory == nil {
		// Unknown custom provider names are OpenAI-compatible endpoints.
		factory = func(c synth.Config) (synth.Provider, error) {
			return synth.NewOpenAIProvider(c)
		}
	}
	p, err := factory(llmCfg)
	if err != nil {
		return nil, err
	}
	raw := p
	direct, hasCacheStats := p.(CacheStatsProvider)
	if rp, rerr := synth.NewResilientProvider(p, synth.DefaultResilientConfig()); rerr == nil {
		p = rp
	}
	if hasCacheStats {
		// Keep the original provider as the cache-stats source: the resilient
		// wrapper does not forward optional interfaces.
		p = &cacheAwareProvider{Provider: p, cache: direct}
	}
	// Single-request tool calls: stream with tool schemas and answer the
	// following CallTools from the captured result (see streamtools.go).
	tsp := newToolStreamProvider(p, cfg).(*toolStreamProvider)
	// Delegated Stream calls use the raw provider so the wrapper's
	// FORGE_STREAM_RETRIES retry budget is not stacked on ResilientProvider's
	// own stream retry loop.
	tsp.streamSource = raw
	return tsp, nil
}

type cacheAwareProvider struct {
	synth.Provider
	cache CacheStatsProvider
}

func (c *cacheAwareProvider) CacheStats() CacheStats {
	return c.cache.CacheStats()
}

// BuildMultimodalProvider constructs a Synth v8.0 MultimodalProvider for turns
// that carry image attachments. Returns (nil, nil) for offline/local-only modes
// without vision routing.
func BuildMultimodalProvider(cfg Config) (synth.MultimodalProvider, error) {
	if cfg.Provider == "demo" || cfg.Provider == "mock" || cfg.Provider == "ollama" {
		return nil, nil
	}
	lower := strings.ToLower(cfg.BaseURL)
	isLocalhost := strings.HasPrefix(lower, "http://localhost") ||
		strings.HasPrefix(lower, "http://127.0.0.1") ||
		strings.HasPrefix(lower, "http://[::1]")
	if cfg.APIKey == "" && !isLocalhost {
		return nil, nil
	}
	// A model explicitly catalogued without vision must not receive image
	// payloads; the engine falls back to text and warns instead.
	if !ModelSupports(cfg.Model, "vision") {
		return nil, nil
	}
	llmCfg := synth.Config{
		APIKey:      cfg.APIKey,
		BaseURL:     cfg.BaseURL,
		Model:       cfg.Model,
		Temperature: cfg.Temperature,
		MaxTokens:   cfg.MaxTokens,
	}
	return synth.NewMultimodalProvider(llmCfg)
}

func Warning(cfg Config) string {
	if cfg.Provider == "demo" || cfg.Provider == "mock" || cfg.Provider == "ollama" || cfg.APIKey != "" {
		return ""
	}
	lower := strings.ToLower(cfg.BaseURL)
	if strings.HasPrefix(lower, "http://localhost") || strings.HasPrefix(lower, "http://127.0.0.1") || strings.HasPrefix(lower, "http://[::1]") {
		return ""
	}
	return fmt.Sprintf("未检测到 %s API Key，请设置 FORGE_API_KEY 或 SYNTH_LLM_API_KEY（离线体验可用 --provider demo）。", cfg.Provider)
}

// ---- System-level managed policy ----
//
// Managed policy is loaded exclusively from a fixed, OS-specific root. It is
// deliberately not configurable through environment variables, config.json,
// CLI flags, or the working directory: those are exactly the layers an
// enterprise policy must be able to overrule.
