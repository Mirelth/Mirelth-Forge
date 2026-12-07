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
	"time"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

const (
	defaultAnthropicBaseURL   = "https://api.anthropic.com"
	defaultAnthropicMaxTokens = 8192
	anthropicAPIVersionHeader = "2023-06-01"
)

// nativeAnthropicProvider implements synth.Provider for the Anthropic Messages API
// with full tool_use / tool_result block conversion and json.RawMessage tool input parsing.
type nativeAnthropicProvider struct {
	cfg        synth.Config
	baseURL    string
	httpClient *http.Client
	streamHTTP *http.Client
}

func newAnthropicProvider(cfg synth.Config) (synth.Provider, error) {
	if strings.TrimSpace(cfg.APIKey) == "" {
		return nil, fmt.Errorf("API key is required")
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = defaultAnthropicBaseURL
	}
	return &nativeAnthropicProvider{
		cfg:        cfg,
		baseURL:    base,
		httpClient: &http.Client{Timeout: 180 * time.Second},
		streamHTTP: &http.Client{},
	}, nil
}

func (p *nativeAnthropicProvider) endpoint() string {
	if strings.HasSuffix(p.baseURL, "/v1") {
		return p.baseURL + "/messages"
	}
	return p.baseURL + "/v1/messages"
}

func (p *nativeAnthropicProvider) resolveModel(override string) string {
	if strings.TrimSpace(override) != "" {
		return strings.TrimSpace(override)
	}
	return p.cfg.Model
}

func (p *nativeAnthropicProvider) resolveMaxTokens(override int) int {
	if override > 0 {
		return override
	}
	if p.cfg.MaxTokens > 0 {
		return p.cfg.MaxTokens
	}
	return defaultAnthropicMaxTokens
}

func (p *nativeAnthropicProvider) Info() synth.ModelInfo {
	maxCtx := 200000
	if spec, ok := LookupModel(p.cfg.Model); ok && spec.ContextWindow > 0 {
		maxCtx = spec.ContextWindow
	}
	return synth.ModelInfo{
		Name:              p.cfg.Model,
		Provider:          "anthropic",
		MaxContext:        maxCtx,
		SupportsTools:     true,
		SupportsStreaming: true,
	}
}

func (p *nativeAnthropicProvider) doJSON(ctx context.Context, payload map[string]any) ([]byte, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint(), bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", p.cfg.APIKey)
	req.Header.Set("anthropic-version", anthropicAPIVersionHeader)
	req.Header.Set("User-Agent", "forge-go/0.3.1")

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 512 {
			msg = msg[:512] + "..."
		}
		return nil, fmt.Errorf("anthropic HTTP %d: %s", resp.StatusCode, msg)
	}
	return raw, nil
}

type anthropicMessageResp struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Role    string `json:"role"`
	Content []struct {
		Type  string          `json:"type"`
		Text  string          `json:"text,omitempty"`
		ID    string          `json:"id,omitempty"`
		Name  string          `json:"name,omitempty"`
		Input json.RawMessage `json:"input,omitempty"`
	} `json:"content"`
	Usage struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

func parseAnthropicToolInput(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "{}"
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			s = strings.TrimSpace(s)
			if s == "" {
				return "{}"
			}
			return s
		}
	}
	return string(trimmed)
}

func convertAnthropicMessages(msgs []synth.ChatMessage) ([]map[string]any, string) {
	var sysParts []string
	type msgEntry struct {
		role   string
		blocks []map[string]any
	}
	var entries []msgEntry
	appendBlocks := func(role string, blocks ...map[string]any) {
		if len(blocks) == 0 {
			return
		}
		if n := len(entries); n > 0 && entries[n-1].role == role {
			entries[n-1].blocks = append(entries[n-1].blocks, blocks...)
			return
		}
		entries = append(entries, msgEntry{role: role, blocks: blocks})
	}

	for _, m := range msgs {
		switch m.Role {
		case "system":
			if txt := strings.TrimSpace(m.Content); txt != "" {
				sysParts = append(sysParts, txt)
			}
		case "assistant":
			var blocks []map[string]any
			if m.Content != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": m.Content})
			}
			for _, tc := range m.ToolCalls {
				var inputObj any = map[string]any{}
				if raw := strings.TrimSpace(tc.Arguments); raw != "" {
					var parsed any
					if json.Unmarshal([]byte(raw), &parsed) == nil && parsed != nil {
						inputObj = parsed
					}
				}
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  tc.Name,
					"input": inputObj,
				})
			}
			appendBlocks("assistant", blocks...)
		case "tool":
			block := map[string]any{
				"type":        "tool_result",
				"tool_use_id": m.ToolCallID,
				"content":     m.Content,
			}
			if m.IsToolError {
				block["is_error"] = true
			}
			appendBlocks("user", block)
		default:
			role := m.Role
			if role != "user" && role != "assistant" {
				role = "user"
			}
			if m.Content != "" {
				appendBlocks(role, map[string]any{"type": "text", "text": m.Content})
			}
		}
	}

	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, map[string]any{
			"role":    e.role,
			"content": e.blocks,
		})
	}
	return out, strings.Join(sysParts, "\n\n")
}

func convertAnthropicTools(tools []synth.ToolDefinition) []map[string]any {
	out := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		schema := map[string]any{"type": "object"}
		if t.Function.Parameters != nil {
			schema = t.Function.Parameters
			if _, ok := schema["type"]; !ok {
				cp := make(map[string]any, len(schema)+1)
				for k, v := range schema {
					cp[k] = v
				}
				cp["type"] = "object"
				schema = cp
			}
		}
		out = append(out, map[string]any{
			"name":         t.Function.Name,
			"description":  t.Function.Description,
			"input_schema": schema,
		})
	}
	return out
}

func (p *nativeAnthropicProvider) resolveTemperature(override *float64) *float64 {
	if override != nil {
		return override
	}
	if p.cfg.Temperature > 0 {
		v := p.cfg.Temperature
		return &v
	}
	return nil
}

func (p *nativeAnthropicProvider) Complete(ctx context.Context, req *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	msgs, sys := convertAnthropicMessages(req.Messages)
	payload := map[string]any{
		"model":      p.resolveModel(req.Model),
		"messages":   msgs,
		"max_tokens": p.resolveMaxTokens(req.MaxTokens),
	}
	if sys != "" {
		payload["system"] = sys
	}
	if temp := p.resolveTemperature(req.Temperature); temp != nil {
		payload["temperature"] = *temp
	}

	raw, err := p.doJSON(ctx, payload)
	if err != nil {
		return nil, err
	}
	var resp anthropicMessageResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("failed to parse anthropic response: %w", err)
	}
	var text strings.Builder
	for _, b := range resp.Content {
		if b.Type == "text" {
			text.WriteString(b.Text)
		}
	}
	return &synth.CompletionResponse{
		ID:      resp.ID,
		Model:   resp.Model,
		Role:    resp.Role,
		Content: text.String(),
		Usage: synth.Usage{
			PromptTokens:     resp.Usage.InputTokens,
			CompletionTokens: resp.Usage.OutputTokens,
			TotalTokens:      resp.Usage.InputTokens + resp.Usage.OutputTokens,
		},
	}, nil
}

func (p *nativeAnthropicProvider) Stream(ctx context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	msgs, sys := convertAnthropicMessages(req.Messages)
	payload := map[string]any{
		"model":      p.resolveModel(req.Model),
		"messages":   msgs,
		"max_tokens": p.resolveMaxTokens(req.MaxTokens),
		"stream":     true,
	}
	if sys != "" {
		payload["system"] = sys
	}
	if temp := p.resolveTemperature(req.Temperature); temp != nil {
		payload["temperature"] = *temp
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint(), bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-api-key", p.cfg.APIKey)
	httpReq.Header.Set("anthropic-version", anthropicAPIVersionHeader)
	httpReq.Header.Set("Accept", "text/event-stream")
	httpReq.Header.Set("User-Agent", "forge-go/0.3.1")

	resp, err := p.streamHTTP.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("anthropic HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}

	ch := make(chan synth.Chunk, 32)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		send := func(c synth.Chunk) bool {
			select {
			case ch <- c:
				return true
			case <-ctx.Done():
				return false
			}
		}

		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		var inputTokens int
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "" || data == "[DONE]" {
				continue
			}
			var evt struct {
				Type    string `json:"type"`
				Message struct {
					Usage struct {
						InputTokens int `json:"input_tokens"`
					} `json:"usage"`
				} `json:"message"`
				Delta struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"delta"`
				Usage struct {
					OutputTokens int `json:"output_tokens"`
				} `json:"usage"`
				Error struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal([]byte(data), &evt) != nil {
				continue
			}
			switch evt.Type {
			case "message_start":
				inputTokens = evt.Message.Usage.InputTokens
			case "content_block_delta":
				if evt.Delta.Type == "text_delta" && evt.Delta.Text != "" {
					if !send(synth.Chunk{Content: evt.Delta.Text}) {
						return
					}
				}
			case "message_delta":
				if evt.Usage.OutputTokens > 0 || inputTokens > 0 {
					if !send(synth.Chunk{Usage: &synth.Usage{
						PromptTokens:     inputTokens,
						CompletionTokens: evt.Usage.OutputTokens,
						TotalTokens:      inputTokens + evt.Usage.OutputTokens,
					}}) {
						return
					}
				}
			case "message_stop":
				_ = send(synth.Chunk{Done: true})
				return
			case "error":
				msg := evt.Error.Message
				if msg == "" {
					msg = "anthropic stream error"
				}
				_ = send(synth.Chunk{Error: msg, Done: true})
				return
			}
		}
		if err := sc.Err(); err != nil && ctx.Err() == nil {
			_ = send(synth.Chunk{Error: err.Error(), Done: true})
			return
		}
		_ = send(synth.Chunk{Done: true})
	}()

	return ch, nil
}

func (p *nativeAnthropicProvider) CallTools(ctx context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	msgs, sys := convertAnthropicMessages(req.Messages)
	payload := map[string]any{
		"model":      p.resolveModel(req.Model),
		"messages":   msgs,
		"max_tokens": p.resolveMaxTokens(0),
	}
	if sys != "" {
		payload["system"] = sys
	}
	if len(req.Tools) > 0 {
		payload["tools"] = convertAnthropicTools(req.Tools)
	}
	if p.cfg.Temperature > 0 {
		payload["temperature"] = p.cfg.Temperature
	}

	raw, err := p.doJSON(ctx, payload)
	if err != nil {
		return nil, err
	}
	var resp anthropicMessageResp
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("failed to parse anthropic response: %w", err)
	}

	out := &synth.ToolCallResponse{
		Usage: synth.Usage{
			PromptTokens:     resp.Usage.InputTokens,
			CompletionTokens: resp.Usage.OutputTokens,
			TotalTokens:      resp.Usage.InputTokens + resp.Usage.OutputTokens,
		},
	}
	var text strings.Builder
	for _, b := range resp.Content {
		switch b.Type {
		case "text":
			text.WriteString(b.Text)
		case "tool_use":
			out.ToolCalls = append(out.ToolCalls, synth.FunctionCall{
				ID:        b.ID,
				Name:      b.Name,
				Arguments: parseAnthropicToolInput(b.Input),
			})
		}
	}
	out.Content = text.String()
	return out, nil
}
