package config

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// streamAnthropicTools performs one streaming Messages API request with tools.
func (p *toolStreamProvider) streamAnthropicTools(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, key string) (<-chan synth.Chunk, error) {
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
		"tools":      convertAnthropicTools(tools),
	}
	if sysBlocks := buildAnthropicSystemBlocks(sys); len(sysBlocks) > 0 {
		payload["system"] = sysBlocks
	}
	if p.cfg.Temperature > 0 {
		payload["temperature"] = p.cfg.Temperature
	}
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

	resp, err := (&http.Client{}).Do(httpReq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("anthropic stream HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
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
		var inputTokens, outputTokens int
		var cacheCreate, cacheRead int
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
				}
				if ev.Delta.PartialJSON != "" {
					delta.Calls = []toolCallDelta{{Index: ev.Index, Arguments: ev.Delta.PartialJSON}}
				}
				if delta.Content != "" || len(delta.Calls) > 0 {
					if !send(delta) {
						return
					}
				}
			case "message_delta":
				outputTokens = ev.Usage.OutputTokens
			case "message_stop":
				p.addCacheStats(cacheCreate, cacheRead)
				_ = send(toolStreamEvent{Done: true, Usage: usage()})
				return
			case "error":
				_ = send(toolStreamEvent{Error: "anthropic stream error"})
				return
			}
		}
		if err := sc.Err(); err != nil {
			_ = send(toolStreamEvent{Error: err.Error()})
			return
		}
		_ = send(toolStreamEvent{Done: true, Usage: usage()})
	}()
	return p.forwardEvents(ctx, events, key), nil
}
