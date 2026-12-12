package config

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ProbeModelContext asks an OpenAI-compatible endpoint for the model's context
// window when the user did not configure one. Gateways expose it under
// context_length / context_window / max_input_tokens; when absent the caller
// keeps its default instead of guessing.
func ProbeModelContext(ctx context.Context, cfg Config) (int, error) {
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		return 0, fmt.Errorf("缺少模型名")
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		if p, ok := Presets[strings.ToLower(cfg.Provider)]; ok {
			base = strings.TrimRight(p.BaseURL, "/")
		}
	}
	if base == "" {
		return 0, fmt.Errorf("缺少 base URL")
	}
	if strings.Contains(base, "/chat/completions") {
		base = strings.TrimSuffix(base, "/chat/completions")
	}
	reqCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, base+"/models", nil)
	if err != nil {
		return 0, err
	}
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	resp, err := (&http.Client{Timeout: 1500 * time.Millisecond}).Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("models HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return 0, err
	}
	var parsed struct {
		Data []struct {
			ID            string `json:"id"`
			ContextLength int    `json:"context_length"`
			ContextWindow int    `json:"context_window"`
			MaxInput      int    `json:"max_input_tokens"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return 0, err
	}
	best, bestLen := 0, 0
	for _, m := range parsed.Data {
		win := m.ContextLength
		if win == 0 {
			win = m.ContextWindow
		}
		if win == 0 {
			win = m.MaxInput
		}
		if win <= 0 {
			continue
		}
		if strings.EqualFold(m.ID, model) {
			return win, nil
		}
		// Accept a provider-prefixed match ("openkodo/<model>") and a unique
		// suffix match; prefer the longest match to avoid ambiguity.
		if strings.HasSuffix(strings.ToLower(m.ID), "/"+strings.ToLower(model)) && len(m.ID) > bestLen {
			best, bestLen = win, len(m.ID)
		}
	}
	if best > 0 {
		return best, nil
	}
	return 0, fmt.Errorf("模型 %s 未在 /models 中返回上下文长度", model)
}
