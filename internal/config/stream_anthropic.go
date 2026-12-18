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
		Usage struct {
			InputTokens              int `json:"input_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int `json:"cache_read_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
	ContentBlock struct {
		Type  string          `json:"type"`
		ID    string          `json:"id"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	} `json:"content_block"`
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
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

func (p *toolStreamProvider) openAnthropicTools(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, budget *streamBudget) (<-chan toolStreamEvent, error) {
	msgs, sys := convertAnthropicMessages(req.Messages)
	applyHistoryCacheBreakpoint(msgs)
	maxTokens := p.cfg.MaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultAnthropicMaxTokens
	}
	payload := map[string]any{
		"model":      p.cfg.Model,
		"messages":   msgs,
		"max_tokens": maxTokens,
		"stream":     true,
	}
	if len(tools) > 0 {
		payload["tools"] = convertAnthropicTools(tools)
	}
	if sysBlocks := buildAnthropicSystemBlocks(sys); len(sysBlocks) > 0 {
		payload["system"] = sysBlocks
	}
	if p.cfg.Temperature > 0 {
		payload["temperature"] = p.cfg.Temperature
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
		var inputTokens, outputTokens int
		var cacheCreate, cacheRead int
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
				cacheCreate = ev.Message.Usage.CacheCreationInputTokens
				cacheRead = ev.Message.Usage.CacheReadInputTokens
				inputTokens = ev.Message.Usage.InputTokens + cacheCreate + cacheRead
			case "content_block_start":
				if ev.ContentBlock.Type == "tool_use" {
					sawData = true
					d := toolCallDelta{Index: ev.Index, ID: ev.ContentBlock.ID, Name: ev.ContentBlock.Name}
					// Some compatible gateways send the full input in the start block.
					if len(ev.ContentBlock.Input) > 0 && string(ev.ContentBlock.Input) != "{}" {
						d.Arguments = string(ev.ContentBlock.Input)
					}
					if !send(toolStreamEvent{Calls: []toolCallDelta{d}}) {
						return
					}
				}
			case "content_block_delta":
				delta := toolStreamEvent{}
				if ev.Delta.Text != "" {
					delta.Content = ev.Delta.Text
					sawData = true
				}
				if ev.Delta.PartialJSON != "" {
					delta.Calls = []toolCallDelta{{Index: ev.Index, Arguments: ev.Delta.PartialJSON}}
					sawData = true
				}
				if delta.Content != "" || len(delta.Calls) > 0 {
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
				if ev.Delta.StopReason != "" {
					sawStop = true
				}
			case "message_stop":
				sawStop = true
				p.addCacheStats(cacheCreate, cacheRead)
				_ = send(toolStreamEvent{Done: true, Usage: usage()})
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
			p.addCacheStats(cacheCreate, cacheRead)
			_ = send(toolStreamEvent{Done: true, Usage: usage()})
			return
		}
		if sawData {
			_ = send(streamAbortError("missing message_stop"))
			return
		}
	}()
	return events, nil
}
