package config

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

func envString(key string) string { return os.Getenv(key) }

// openAIStreamEndpoint mirrors Synth's OpenAI-compatible URL building.
func openAIStreamEndpoint(cfg Config) string {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	if cfg.Provider == "ollama" && !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	return base + "/chat/completions"
}

type openAIStreamDelta struct {
	Content   string `json:"content"`
	ToolCalls []struct {
		Index    int    `json:"index"`
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

type openAIStreamChunk struct {
	Choices []struct {
		Delta        openAIStreamDelta `json:"delta"`
		FinishReason string            `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// streamOpenAITools performs one streaming chat-completions request with tools.
func (p *toolStreamProvider) streamOpenAITools(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, key string) (<-chan synth.Chunk, error) {
	payload := map[string]any{
		"model":    p.cfg.Model,
		"messages": openAIMessages(req.Messages),
		"tools":    openAIToolPayload(tools),
		"stream":   true,
	}
	if p.cfg.Temperature > 0 {
		payload["temperature"] = p.cfg.Temperature
	}
	if p.cfg.MaxTokens > 0 {
		payload["max_tokens"] = p.cfg.MaxTokens
	}
	if p.cfg.ThinkingEffort != "" {
		// Mirror the reasoning_effort Synth passes through its Extra map.
		payload["reasoning_effort"] = string(p.cfg.ThinkingEffort)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, openAIStreamEndpoint(p.cfg), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	if p.cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
	}
	if p.cfg.Provider == "openrouter" {
		httpReq.Header.Set("HTTP-Referer", "https://github.com/Mirelth/Mirelth-Forge")
		httpReq.Header.Set("X-Title", "Forge")
	}

	resp, err := (&http.Client{}).Do(httpReq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("openai stream HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	// Some gateways/proxies ignore "stream": true and reply with a normal JSON
	// completion. Accept that shape instead of returning empty content.
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") {
		return p.openAIJSONFallback(ctx, resp, key)
	}

	events := make(chan toolStreamEvent, 64)
	go func() {
		defer close(events)
		defer resp.Body.Close()
		send := func(ev toolStreamEvent) bool {
			select {
			case events <- ev:
				return true
			case <-ctx.Done():
				return false
			}
		}
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "" {
				continue
			}
			if data == "[DONE]" {
				_ = send(toolStreamEvent{Done: true})
				return
			}
			var chunk openAIStreamChunk
			if err := json.Unmarshal([]byte(data), &chunk); err != nil {
				continue
			}
			if chunk.Error != nil && chunk.Error.Message != "" {
				_ = send(toolStreamEvent{Error: chunk.Error.Message})
				return
			}
			ev := toolStreamEvent{}
			if chunk.Usage != nil {
				ev.Usage = &synth.Usage{
					PromptTokens:     chunk.Usage.PromptTokens,
					CompletionTokens: chunk.Usage.CompletionTokens,
					TotalTokens:      chunk.Usage.TotalTokens,
				}
			}
			for _, choice := range chunk.Choices {
				if choice.Delta.Content != "" {
					ev.Content += choice.Delta.Content
				}
				for _, tc := range choice.Delta.ToolCalls {
					ev.Calls = append(ev.Calls, toolCallDelta{
						Index:     tc.Index,
						ID:        tc.ID,
						Name:      tc.Function.Name,
						Arguments: tc.Function.Arguments,
					})
				}
			}
			if ev.Content != "" || len(ev.Calls) > 0 || ev.Usage != nil {
				if !send(ev) {
					return
				}
			}
		}
		if err := sc.Err(); err != nil {
			_ = send(toolStreamEvent{Error: err.Error()})
			return
		}
		_ = send(toolStreamEvent{Done: true})
	}()
	return p.forwardEvents(ctx, events, key), nil
}

type openAINonStreamResponse struct {
	Choices []struct {
		Message struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
}

// openAIJSONFallback turns a non-streaming completion into a single event so
// providers that reject/ignore streaming still work with the single-request
// path.
func (p *toolStreamProvider) openAIJSONFallback(ctx context.Context, resp *http.Response, key string) (<-chan synth.Chunk, error) {
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	var parsed openAINonStreamResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("openai non-stream response parse: %w", err)
	}
	events := make(chan toolStreamEvent, 4)
	ev := toolStreamEvent{Done: true}
	if parsed.Usage != nil {
		ev.Usage = &synth.Usage{
			PromptTokens:     parsed.Usage.PromptTokens,
			CompletionTokens: parsed.Usage.CompletionTokens,
			TotalTokens:      parsed.Usage.TotalTokens,
		}
	}
	if len(parsed.Choices) > 0 {
		ev.Content = parsed.Choices[0].Message.Content
		for i, tc := range parsed.Choices[0].Message.ToolCalls {
			ev.Calls = append(ev.Calls, toolCallDelta{
				Index:     i,
				ID:        tc.ID,
				Name:      tc.Function.Name,
				Arguments: tc.Function.Arguments,
			})
		}
	}
	events <- ev
	close(events)
	return p.forwardEvents(ctx, events, key), nil
}
