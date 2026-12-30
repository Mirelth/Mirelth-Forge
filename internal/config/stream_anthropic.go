package config

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// anthropicStreamURL matches nativeAnthropicProvider.endpoint().
func anthropicStreamURL(cfg Config) string {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = defaultAnthropicBaseURL
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/messages"
	}
	return base + "/v1/messages"
}

type anthropicStreamPayload struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message struct {
		Model string `json:"model"`
		Usage struct {
			InputTokens              int `json:"input_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int `json:"cache_read_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
	ContentBlock struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
		Thinking  string          `json:"thinking"`
		Signature string          `json:"signature"`
	} `json:"content_block"`
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage struct {
		OutputTokens             int `json:"output_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	} `json:"usage"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// streamAnthropicTools performs one streaming Messages API request with tools.
func (p *toolStreamProvider) streamAnthropicTools(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, key string) (<-chan synth.Chunk, error) {
	return p.resilientToolStream(ctx, req, tools, key, func(budget *streamBudget) (<-chan toolStreamEvent, error) {
		return p.openAnthropicTools(ctx, req, tools, budget)
	}), nil
}

const anthropicInterleavedThinkingBeta = "interleaved-thinking-2025-05-14"

// anthropicThinkingBudget computes the extended thinking budget_tokens for an
// Anthropic Messages request. Returns 0 when thinking is disabled or when
// maxTokens is too small to satisfy Anthropic's 1024 <= budget < max_tokens rule.
func anthropicThinkingBudget(cfg Config, tsReq *TurnStreamRequest, maxTokens int) int {
	enabled := false
	if tsReq != nil {
		enabled = tsReq.ThinkingEnabled
	} else {
		enabled = cfg.ThinkingEffort != "" && cfg.ThinkingEffort != ThinkingOff
	}
	if !enabled || maxTokens < 2048 {
		return 0
	}
	budget := 8192
	switch cfg.ThinkingEffort {
	case ThinkingLow:
		budget = 2048
	case ThinkingHigh:
		budget = 16384
	case ThinkingMedium, "":
		budget = 8192
	}
	if budget >= maxTokens {
		budget = maxTokens - 1024
	}
	if budget < 1024 {
		return 0
	}
	return budget
}

func (p *toolStreamProvider) openAnthropicTools(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, budget *streamBudget) (<-chan toolStreamEvent, error) {
	maxTokens := p.requestMaxTokens(req)
	if maxTokens <= 0 {
		maxTokens = defaultAnthropicMaxTokens
	}
	tsReq := turnStreamRequestFromContext(ctx)
	thinkingBudget := anthropicThinkingBudget(p.cfg, tsReq, maxTokens)
	var thinkingLookup func(string) (anthropicThinking, bool)
	if thinkingBudget > 0 {
		thinkingLookup = p.anthropicThinkingLookup()
	}
	msgs, sys := convertAnthropicMessagesWithThinking(req.Messages, thinkingLookup)
	applyHistoryCacheBreakpoint(msgs)
	payload := map[string]any{
		"model":      p.requestModel(req),
		"messages":   msgs,
		"max_tokens": maxTokens,
		"stream":     true,
	}
	var deferred map[string]bool
	if tsReq != nil {
		deferred = tsReq.DeferredTools
	}
	hasDeferred := false
	if len(tools) > 0 {
		payload["tools"], hasDeferred = convertAnthropicToolsWithDefer(tools, deferred)
	}
	if sysBlocks := buildAnthropicSystemBlocks(sys); len(sysBlocks) > 0 {
		payload["system"] = sysBlocks
	}
	if thinkingBudget > 0 {
		payload["thinking"] = map[string]any{
			"type":          "enabled",
			"budget_tokens": thinkingBudget,
		}
	} else if temp := p.requestTemperature(req); temp > 0 {
		payload["temperature"] = temp
	}

	var betas []string
	if thinkingBudget > 0 && len(tools) > 0 {
		betas = append(betas, anthropicInterleavedThinkingBeta)
	}
	if hasDeferred {
		betas = append(betas, anthropicAdvancedToolUseBeta)
	}

	resp, err := doStreamRequest(ctx, func() (*http.Request, error) {
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, anthropicStreamURL(p.cfg), bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("x-api-key", p.cfg.APIKey)
		httpReq.Header.Set("anthropic-version", anthropicAPIVersionHeader)
		if len(betas) > 0 {
			httpReq.Header.Set("anthropic-beta", strings.Join(betas, ","))
		}
		httpReq.Header.Set("Accept", "text/event-stream")
		return httpReq, nil
	}, budget)
	if err != nil {
		return nil, err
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
		var baseInput, inputTokens, outputTokens int
		var cacheCreate, cacheRead int
		var streamText, streamThinking strings.Builder
		var streamSignature string
		acc := newToolCallAccumulator()
		sawData, sawStop := false, false
		usage := func() *synth.Usage {
			if inputTokens == 0 && outputTokens == 0 {
				return nil
			}
			return &synth.Usage{
				PromptTokens:     inputTokens,
				CompletionTokens: outputTokens,
				TotalTokens:      inputTokens + outputTokens,
			}
		}
		tel := StreamTelemetryFromContext(ctx)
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
			var ev anthropicStreamPayload
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				continue
			}
			switch ev.Type {
			case "message_start":
				tel.recordResponseModel(ev.Message.Model)
				baseInput = ev.Message.Usage.InputTokens
				cacheCreate = ev.Message.Usage.CacheCreationInputTokens
				cacheRead = ev.Message.Usage.CacheReadInputTokens
				inputTokens = baseInput + cacheCreate + cacheRead
			case "content_block_start":
				if ev.ContentBlock.Type == "thinking" {
					if ev.ContentBlock.Thinking != "" {
						streamThinking.WriteString(ev.ContentBlock.Thinking)
					}
					if ev.ContentBlock.Signature != "" {
						streamSignature = ev.ContentBlock.Signature
					}
				}
				if ev.ContentBlock.Type == "tool_use" {
					sawData = true
					d := toolCallDelta{Index: ev.Index, ID: ev.ContentBlock.ID, Name: ev.ContentBlock.Name}
					// Some compatible gateways send the full input in the start block.
					if len(ev.ContentBlock.Input) > 0 && string(ev.ContentBlock.Input) != "{}" {
						d.Arguments = string(ev.ContentBlock.Input)
					}
					acc.add(d)
					if !send(toolStreamEvent{Calls: []toolCallDelta{d}}) {
						return
					}
				}
			case "content_block_delta":
				delta := toolStreamEvent{}
				if ev.Delta.Thinking != "" {
					streamThinking.WriteString(ev.Delta.Thinking)
					delta.Reasoning = ev.Delta.Thinking
					sawData = true
				}
				if ev.Delta.Signature != "" {
					streamSignature = ev.Delta.Signature
				}
				if ev.Delta.Text != "" {
					streamText.WriteString(ev.Delta.Text)
					delta.Content = ev.Delta.Text
					sawData = true
				}
				if ev.Delta.PartialJSON != "" {
					d := toolCallDelta{Index: ev.Index, Arguments: ev.Delta.PartialJSON}
					acc.add(d)
					delta.Calls = []toolCallDelta{d}
					sawData = true
				}
				if delta.Reasoning != "" || delta.Content != "" || len(delta.Calls) > 0 {
					if !send(delta) {
						return
					}
				}
			case "message_delta":
				outputTokens = ev.Usage.OutputTokens
				if ev.Usage.CacheCreationInputTokens > 0 {
					cacheCreate = ev.Usage.CacheCreationInputTokens
				}
				if ev.Usage.CacheReadInputTokens > 0 {
					cacheRead = ev.Usage.CacheReadInputTokens
				}
				if ev.Usage.CacheCreationInputTokens > 0 {
					cacheCreate = ev.Usage.CacheCreationInputTokens
				}
				if ev.Usage.CacheReadInputTokens > 0 {
					cacheRead = ev.Usage.CacheReadInputTokens
				}
				// Recompute the prompt total from the message_start base so the
				// updated cache buckets are reflected in reported usage.
				inputTokens = baseInput + cacheCreate + cacheRead
				if ev.Delta.StopReason != "" {
					sawStop = true
					tel.recordFinishReason(ev.Delta.StopReason)
				}
			case "message_stop":
				tel.recordUsage(inputTokens, outputTokens, cacheRead, cacheCreate, 0)
				sawStop = true
				if sawData {
					p.addCacheStats(cacheCreate, cacheRead)
				}
				p.storeAnthropicThinking(streamText.String(), acc.result(), anthropicThinking{Thinking: streamThinking.String(), Signature: streamSignature})
				_ = send(toolStreamEvent{
					Done:                true,
					Usage:               usage(),
					CacheReadTokens:     cacheRead,
					CacheCreationTokens: cacheCreate,
				})
				return
			case "error":
				msg := strings.TrimSpace(ev.Error.Message)
				typ := strings.TrimSpace(ev.Error.Type)
				switch {
				case typ != "" && msg != "":
					// Keep the type in the emitted text so permanent error
					// types (e.g. invalid_request_error) survive classification.
					msg = typ + ": " + msg
				case msg == "":
					msg = typ
				}
				if msg == "" {
					msg = "anthropic stream error"
				}
				permanent := permanentStreamErrorText(typ + " " + msg)
				_ = send(toolStreamEvent{Error: "anthropic: " + msg, Permanent: permanent})
				return
			}
		}
		if err := sc.Err(); err != nil {
			_ = send(toolStreamEvent{Error: "provider stream read failed: " + err.Error()})
			return
		}
		if sawStop {
			tel.recordUsage(inputTokens, outputTokens, cacheRead, cacheCreate, 0)
			if sawData {
				p.addCacheStats(cacheCreate, cacheRead)
			}
			p.storeAnthropicThinking(streamText.String(), acc.result(), anthropicThinking{Thinking: streamThinking.String(), Signature: streamSignature})
			_ = send(toolStreamEvent{
				Done:                true,
				Usage:               usage(),
				CacheReadTokens:     cacheRead,
				CacheCreationTokens: cacheCreate,
			})
			return
		}
		if sawData {
			_ = send(streamAbortError("missing message_stop"))
			return
		}
	}()
	return events, nil
}
