package config

import (
	"context"
	"fmt"
	"strings"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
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
		return &forgeDemoProvider{inner: synth.NewDemoProvider()}, nil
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
	mm, err := synth.NewMultimodalProvider(llmCfg)
	if err != nil || mm == nil {
		return mm, err
	}
	return &presendMultimodalProvider{MultimodalProvider: mm, cfg: cfg}, nil
}

func Warning(cfg Config) string {
	if cfg.Provider == "demo" || cfg.Provider == "mock" || cfg.Provider == "ollama" || cfg.APIKey != "" {
		return ""
	}
	lower := strings.ToLower(cfg.BaseURL)
	if strings.HasPrefix(lower, "http://localhost") || strings.HasPrefix(lower, "http://127.0.0.1") || strings.HasPrefix(lower, "http://[::1]") {
		return ""
	}
	envHint := "FORGE_API_KEY"
	if pr, ok := Presets[strings.ToLower(cfg.Provider)]; ok && pr.KeyEnv != "" && pr.KeyEnv != "FORGE_API_KEY" {
		envHint = pr.KeyEnv + " 或 FORGE_API_KEY"
	}
	return fmt.Sprintf("未检测到 %s API Key，请设置 %s，或运行 forge --setup 配置（离线体验可用 --provider demo）。", cfg.Provider, envHint)
}

// forgeDemoProvider wraps upstream synth.DemoProvider so offline demo responses
// use Forge branding, env vars, and commands instead of upstream Synth strings.
type forgeDemoProvider struct {
	inner synth.Provider
}

// IsDemoProvider reports whether p is the built-in offline demo provider
// (either raw synth.DemoProvider or Forge's branded wrapper).
func IsDemoProvider(p synth.Provider) bool {
	if p == nil {
		return false
	}
	switch p.(type) {
	case *synth.DemoProvider, *forgeDemoProvider:
		return true
	}
	return false
}

var demoBrandingReplacer = strings.NewReplacer(
	"Synth 的 Demo 助手", "Forge 离线 Demo 助手",
	"SYNTH_LLM_API_KEY", "FORGE_API_KEY",
	"`synth config set api-key`", "/setup",
	"synth config set api-key", "/setup",
	"`synth profile` 查看 agent 的成长状态", "`forge --selftest` 进行离线自检",
	"`synth profile` 查看 agent 成长状态", "`forge --selftest` 进行离线自检",
	"`synth profile`", "`forge --selftest`",
	"synth profile", "`forge --selftest`",
)

func sanitizeDemoBranding(s string) string {
	return demoBrandingReplacer.Replace(s)
}

func (d *forgeDemoProvider) Info() synth.ModelInfo {
	return d.inner.Info()
}

func (d *forgeDemoProvider) Complete(ctx context.Context, req *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	resp, err := d.inner.Complete(ctx, req)
	if err != nil || resp == nil {
		return resp, err
	}
	cp := *resp
	cp.Content = sanitizeDemoBranding(cp.Content)
	return &cp, nil
}

func (d *forgeDemoProvider) CallTools(ctx context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	resp, err := d.inner.CallTools(ctx, req)
	if err != nil || resp == nil {
		return resp, err
	}
	cp := *resp
	cp.Content = sanitizeDemoBranding(cp.Content)
	return &cp, nil
}

func (d *forgeDemoProvider) Stream(ctx context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	src, err := d.inner.Stream(ctx, req)
	if err != nil {
		return nil, err
	}
	out := make(chan synth.Chunk, 16)
	go func() {
		defer close(out)
		var buf strings.Builder
		for c := range src {
			if c.Error != "" {
				c.Error = sanitizeDemoBranding(c.Error)
				out <- c
				return
			}
			if c.Content != "" {
				buf.WriteString(c.Content)
				continue
			}
			if buf.Len() > 0 {
				out <- synth.Chunk{Content: sanitizeDemoBranding(buf.String())}
				buf.Reset()
			}
			out <- c
		}
		if buf.Len() > 0 {
			out <- synth.Chunk{Content: sanitizeDemoBranding(buf.String())}
		}
	}()
	return out, nil
}

// ---- System-level managed policy ----
//
// Managed policy is loaded exclusively from a fixed, OS-specific root. It is
// deliberately not configurable through environment variables, config.json,
// CLI flags, or the working directory: those are exactly the layers an
// enterprise policy must be able to overrule.
