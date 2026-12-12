package config

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// ModelProbe is provider-discovered metadata for one model.
type ModelProbe struct {
	Context         int
	PromptPerToken  float64
	OutputPerToken  float64
	CacheReadPerTok float64
	Tools           bool
	Vision          bool
	Reasoning       bool
	HasTools        bool
	HasVision       bool
	HasReasoning    bool
}

// ProbeModel asks an OpenAI-compatible endpoint for the model's context window,
// per-token pricing and capabilities. Gateways expose these under different
// names, so several spellings are accepted; absent fields stay zero.
func ProbeModel(ctx context.Context, cfg Config) (ModelProbe, error) {
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		return ModelProbe{}, fmt.Errorf("缺少模型名")
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		if p, ok := Presets[strings.ToLower(cfg.Provider)]; ok {
			base = strings.TrimRight(p.BaseURL, "/")
		}
	}
	if base == "" {
		return ModelProbe{}, fmt.Errorf("缺少 base URL")
	}
	if strings.Contains(base, "/chat/completions") {
		base = strings.TrimSuffix(base, "/chat/completions")
	}
	reqCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+"/models", nil)
	if err != nil {
		return ModelProbe{}, err
	}
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	resp, err := (&http.Client{Timeout: 1500 * time.Millisecond}).Do(req)
	if err != nil {
		return ModelProbe{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ModelProbe{}, fmt.Errorf("models HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return ModelProbe{}, err
	}
	var parsed struct {
		Data []struct {
			ID            string `json:"id"`
			ContextLength int    `json:"context_length"`
			ContextWindow int    `json:"context_window"`
			MaxInput      int    `json:"max_input_tokens"`
			ToolCall      *bool  `json:"tool_call"`
			Reasoning     *bool  `json:"reasoning"`
			Pricing       *struct {
				Prompt      string `json:"prompt"`
				Completion  string `json:"completion"`
				InputCache  string `json:"input_cache_read"`
				InputPer1M  string `json:"input_per_1m"`
				OutputPer1M string `json:"output_per_1m"`
			} `json:"pricing"`
			SupportedParameters []string `json:"supported_parameters"`
			Modalities          *struct {
				Input []string `json:"input"`
			} `json:"modalities"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return ModelProbe{}, err
	}
	best := ModelProbe{}
	bestLen := 0
	found := false
	for _, m := range parsed.Data {
		win := m.ContextLength
		if win == 0 {
			win = m.ContextWindow
		}
		if win == 0 {
			win = m.MaxInput
		}
		exact := strings.EqualFold(m.ID, model)
		suffix := strings.HasSuffix(strings.ToLower(m.ID), "/"+strings.ToLower(model))
		if !exact && !suffix {
			continue
		}
		if !exact && len(m.ID) < bestLen {
			continue
		}
		probe := ModelProbe{Context: win}
		if m.Pricing != nil {
			probe.PromptPerToken = parsePrice(m.Pricing.Prompt)
			probe.OutputPerToken = parsePrice(m.Pricing.Completion)
			probe.CacheReadPerTok = parsePrice(m.Pricing.InputCache)
			if m.Pricing.InputPer1M != "" || m.Pricing.OutputPer1M != "" {
				probe.PromptPerToken = parsePrice(m.Pricing.InputPer1M) / 1_000_000
				probe.OutputPerToken = parsePrice(m.Pricing.OutputPer1M) / 1_000_000
			}
		}
		if m.ToolCall != nil {
			probe.Tools = *m.ToolCall
			probe.HasTools = true
		}
		if m.Reasoning != nil {
			probe.Reasoning = *m.Reasoning
			probe.HasReasoning = true
		}
		for _, p := range m.SupportedParameters {
			if p == "tools" {
				probe.Tools = true
				probe.HasTools = true
			}
		}
		if m.Modalities != nil {
			probe.HasVision = true
			for _, in := range m.Modalities.Input {
				if in == "image" {
					probe.Vision = true
				}
			}
		}
		best, bestLen, found = probe, len(m.ID), true
		if exact {
			break
		}
	}
	if !found {
		return ModelProbe{}, fmt.Errorf("模型 %s 未在 /models 中返回", model)
	}
	return best, nil
}

// ProbeModelContext is the context-window-only convenience wrapper.
func ProbeModelContext(ctx context.Context, cfg Config) (int, error) {
	probe, err := ProbeModel(ctx, cfg)
	if err != nil {
		return 0, err
	}
	if probe.Context <= 0 {
		return 0, fmt.Errorf("模型 %s 未返回上下文长度", cfg.Model)
	}
	return probe.Context, nil
}

func parsePrice(raw string) float64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}
