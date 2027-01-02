package config

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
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
	Content          string `json:"content"`
	ReasoningContent string `json:"reasoning_content"`
	Reasoning        string `json:"reasoning"`
	ToolCalls        []struct {
		Index    int    `json:"index"`
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

type openAIStreamChunk struct {
	Model   string `json:"model"`
	Choices []struct {
		Delta        openAIStreamDelta `json:"delta"`
		FinishReason string            `json:"finish_reason"`
	} `json:"choices"`
	Usage *openAIUsage `json:"usage"`
	Error *struct {
		Type    string `json:"type"`
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// streamOpenAITools performs one streaming chat-completions request with tools.
func (p *toolStreamProvider) streamOpenAITools(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, key string) (<-chan synth.Chunk, error) {
	return p.resilientToolStream(ctx, req, tools, key, func(budget *streamBudget) (<-chan toolStreamEvent, error) {
		return p.openOpenAITools(ctx, req, tools, budget)
	}), nil
}

// openAIPromptCacheKey returns a stable prompt_cache_key for OpenAI / Azure
// endpoints (or an explicit FORGE_PROMPT_CACHE_KEY override). Third-party
// OpenAI-compatible gateways receive no key by default to stay compatible.
func openAIPromptCacheKey(cfg Config) string {
	if raw := strings.TrimSpace(os.Getenv("FORGE_PROMPT_CACHE_KEY")); raw != "" {
		switch strings.ToLower(raw) {
		case "0", "false", "off", "no":
			return ""
		default:
			return raw
		}
	}
	provider := strings.ToLower(strings.TrimSpace(cfg.Provider))
	if provider != "openai" && provider != "azure" && provider != "azure-openai" {
		return ""
	}
	// Bind the cache key to provider, model, cwd and the resumed/active session
	// id so concurrent sessions on the same workspace cannot evict each other's
	// prompt cache buckets.
	sum := sha256.Sum256([]byte(provider + "\x00" + strings.TrimSpace(cfg.Model) + "\x00" +
		strings.TrimSpace(cfg.Cwd) + "\x00" + strings.TrimSpace(cfg.ResumeSession)))
	return "forge-" + hex.EncodeToString(sum[:])[:16]
}

func (p *toolStreamProvider) openAIPayload(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition) map[string]any {
	payload := map[string]any{
		"model":    p.requestModel(req),
		"messages": p.openAIWireMessages(req.Messages),
		"stream":   true,
	}
	if key := openAIPromptCacheKey(p.cfg); key != "" {
		payload["prompt_cache_key"] = key
	}
	if len(tools) > 0 {
		payload["tools"] = openAIToolPayload(tools)
	}
	if !modelRejectsTemperature(p.requestModel(req)) {
		if temp := p.requestTemperature(req); temp > 0 {
			payload["temperature"] = temp
		}
	}
	if maxTokens := p.requestMaxTokens(req); maxTokens > 0 {
		payload["max_tokens"] = maxTokens
	}
	if effort := p.effectiveReasoningEffort(ctx); effort != "" {
		// Mirror the reasoning_effort Synth passes through its Extra map.
		payload["reasoning_effort"] = effort
	}
	// Ask for a final usage frame so streaming turns can be costed. Providers
	// that reject the field are retried without it below.
	if !strings.EqualFold(os.Getenv("FORGE_STREAM_USAGE"), "0") {
		payload["stream_options"] = map[string]any{"include_usage": true}
	}
	return payload
}

func (p *toolStreamProvider) openOpenAITools(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, budget *streamBudget) (<-chan toolStreamEvent, error) {
	if useOpenAIResponsesAPI(p.cfg) {
		return p.openOpenAIResponses(ctx, req, tools, budget)
	}
	payload := p.openAIPayload(ctx, req, tools)
	build := func() (*http.Request, error) {
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		endpoint := openAIStreamEndpoint(p.cfg)
		if p.cfg.Provider == "azure" || p.cfg.Provider == "azure-openai" {
			endpoint = azureChatEndpoint(p.cfg)
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		if p.cfg.APIKey != "" {
			if p.cfg.Provider == "azure" || p.cfg.Provider == "azure-openai" {
				httpReq.Header.Set("api-key", p.cfg.APIKey)
			} else {
				httpReq.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
			}
		}
		if p.cfg.Provider == "openrouter" {
			httpReq.Header.Set("HTTP-Referer", "https://github.com/Mirelth/Mirelth-Forge")
			httpReq.Header.Set("X-Title", "Forge")
		}
		return httpReq, nil
	}

	resp, err := doStreamRequest(ctx, build, budget)
	if err != nil {
		// Some compatible gateways reject stream_options; retry once without it
		// when the shared retry budget still allows another request.
		if herr, ok := err.(*streamHTTPError); ok && herr.Status == http.StatusBadRequest &&
			strings.Contains(strings.ToLower(herr.Body), "stream_options") && budget.remaining() {
			delete(payload, "stream_options")
			resp, err = doStreamRequest(ctx, build, budget)
		}
		if err != nil {
			return nil, err
		}
	}

	// Some gateways/proxies ignore "stream": true and reply with a normal JSON
	// completion. Accept that shape instead of returning empty content.
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") {
		return p.openAIJSONEvents(resp)
	}

	events := make(chan toolStreamEvent, 64)
	go func() {
		defer close(events)
		body := newIdleBody(resp.Body, streamIdleTimeout())
		defer body.Close()
		send := func(ev toolStreamEvent) bool {
			select {
			case events <- ev:
				return true
			case <-ctx.Done():
				return false
			}
		}
		sawData := false
		sawDone := false
		var cacheRead, cacheMiss int
		sc := bufio.NewScanner(body)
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
			tel := StreamTelemetryFromContext(ctx)
			if data == "[DONE]" {
				sawDone = true
				if sawData {
					p.addCacheStats(0, cacheRead)
					p.addCacheMiss(cacheMiss)
				}
				_ = send(toolStreamEvent{
					Done:            true,
					CacheReadTokens: cacheRead,
					CacheMissTokens: cacheMiss,
				})
				return
			}
			var chunk openAIStreamChunk
			if err := json.Unmarshal([]byte(data), &chunk); err != nil {
				continue
			}
			tel.recordResponseModel(chunk.Model)
			if chunk.Usage != nil {
				u := chunk.Usage.toSynthUsage()
				if u != nil {
					tel.recordUsage(u.PromptTokens, u.CompletionTokens, chunk.Usage.cacheReadTokens(), 0, chunk.Usage.cacheMissTokens())
				}
			}
			if chunk.Error != nil && (chunk.Error.Message != "" || chunk.Error.Type != "" || chunk.Error.Code != "") {
				msg := strings.TrimSpace(chunk.Error.Message)
				if msg == "" {
					msg = strings.TrimSpace(chunk.Error.Type)
				}
				if msg == "" {
					msg = strings.TrimSpace(chunk.Error.Code)
				}
				if msg == "" {
					msg = "openai stream error"
				}
				permanent := permanentStreamErrorText(chunk.Error.Type + " " + chunk.Error.Code + " " + msg)
				_ = send(toolStreamEvent{Error: msg, Permanent: permanent})
				return
			}
			ev := toolStreamEvent{}
			if chunk.Usage != nil {
				ev.Usage = chunk.Usage.toSynthUsage()
				cacheRead = chunk.Usage.cacheReadTokens()
				cacheMiss = chunk.Usage.cacheMissTokens()
				ev.CacheReadTokens = cacheRead
				ev.CacheMissTokens = cacheMiss
			}
			for _, choice := range chunk.Choices {
				if choice.FinishReason != "" {
					tel.recordFinishReason(choice.FinishReason)
				}
				if choice.Delta.Content != "" {
					ev.Content += choice.Delta.Content
				}
				if r := choice.Delta.reasoningText(); r != "" {
					ev.Reasoning += r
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
			if ev.Content != "" || ev.Reasoning != "" || len(ev.Calls) > 0 || ev.Usage != nil {
				if ev.Content != "" || ev.Reasoning != "" || len(ev.Calls) > 0 {
					sawData = true
				}
				if !send(ev) {
					return
				}
			}
		}
		if err := sc.Err(); err != nil {
			_ = send(toolStreamEvent{Error: "provider stream read failed: " + err.Error()})
			return
		}
		if sawDone {
			return
		}
		if sawData {
			// Content was produced but the provider never sent [DONE]: the
			// answer may be cut mid-sentence, so make the failure explicit.
			_ = send(streamAbortError("missing completion marker"))
			return
		}
		// Nothing at all: close silently so streamWithRetry treats it as an
		// empty stream and retries with backoff.
	}()
	return events, nil
}

// openAIJSONEvents converts a non-streaming completion into events so the
// single-request path still works with providers that ignore "stream": true.
func (p *toolStreamProvider) openAIJSONEvents(resp *http.Response) (<-chan toolStreamEvent, error) {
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
	read, miss := 0, 0
	if parsed.Usage != nil {
		ev.Usage = parsed.Usage.toSynthUsage()
		read = parsed.Usage.cacheReadTokens()
		miss = parsed.Usage.cacheMissTokens()
		ev.CacheReadTokens = read
		ev.CacheMissTokens = miss
	}
	if len(parsed.Choices) > 0 {
		ev.Content = parsed.Choices[0].Message.Content
		ev.Reasoning = parsed.messageReasoning()
		for i, tc := range parsed.Choices[0].Message.ToolCalls {
			ev.Calls = append(ev.Calls, toolCallDelta{
				Index:     i,
				ID:        tc.ID,
				Name:      tc.Function.Name,
				Arguments: tc.Function.Arguments,
			})
		}
	}
	if ev.Content != "" || ev.Reasoning != "" || len(ev.Calls) > 0 {
		p.addCacheStats(0, read)
		p.addCacheMiss(miss)
	}
	events <- ev
	close(events)
	return events, nil
}

type openAINonStreamResponse struct {
	Choices []struct {
		Message struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
			ToolCalls        []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
	} `json:"choices"`
	Usage *openAIUsage `json:"usage"`
}
