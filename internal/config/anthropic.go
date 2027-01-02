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
	"sync"
	"time"

	forgeversion "github.com/Mirelth/Mirelth-Forge/internal/version"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

const (
	defaultAnthropicBaseURL   = "https://api.anthropic.com"
	defaultAnthropicMaxTokens = 32768
	anthropicAPIVersionHeader = "2023-06-01"
)

// CacheStats reports cumulative provider-native prompt caching token counters.
type CacheStats struct {
	CacheReadTokens     int
	CacheCreationTokens int
}

// CacheStatsProvider is implemented by providers that expose native prompt cache telemetry.
type CacheStatsProvider interface {
	CacheStats() CacheStats
}

// nativeAnthropicProvider implements synth.Provider for the Anthropic Messages API
// with full tool_use / tool_result block conversion, native ephemeral Prompt Caching
// breakpoints (system prefix + tools tail + stable history), and cache token accounting.
type nativeAnthropicProvider struct {
	cfg         synth.Config
	baseURL     string
	httpClient  *http.Client
	streamHTTP  *http.Client
	cacheMu     sync.Mutex
	cacheRead   int
	cacheCreate int
	thinking    anthropicThinkingBridge
}

func (p *nativeAnthropicProvider) recordCacheUsage(creation, read int) {
	if creation <= 0 && read <= 0 {
		return
	}
	p.cacheMu.Lock()
	p.cacheCreate += creation
	p.cacheRead += read
	p.cacheMu.Unlock()
}

func (p *nativeAnthropicProvider) CacheStats() CacheStats {
	p.cacheMu.Lock()
	defer p.cacheMu.Unlock()
	return CacheStats{
		CacheReadTokens:     p.cacheRead,
		CacheCreationTokens: p.cacheCreate,
	}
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
		streamHTTP: newStreamHTTPClient(),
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
	req.Header.Set("User-Agent", "forge-go/"+forgeversion.Get())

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
		Type      string          `json:"type"`
		Text      string          `json:"text,omitempty"`
		ID        string          `json:"id,omitempty"`
		Name      string          `json:"name,omitempty"`
		Input     json.RawMessage `json:"input,omitempty"`
		Thinking  string          `json:"thinking,omitempty"`
		Signature string          `json:"signature,omitempty"`
	} `json:"content"`
	Usage struct {
		InputTokens              int `json:"input_tokens"`
		OutputTokens             int `json:"output_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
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
	return convertAnthropicMessagesWithThinking(msgs, nil)
}

// convertAnthropicMessagesWithThinking converts Synth messages for the
// Anthropic Messages API. When lookup is non-nil it re-injects stored
// thinking+signature blocks ahead of the text/tool_use blocks of assistant
// tool-call messages so interleaved thinking survives multi-round tool loops.
func convertAnthropicMessagesWithThinking(msgs []synth.ChatMessage, lookup func(string) (anthropicThinking, bool)) ([]map[string]any, string) {
	msgs = ProjectToolImageWindow(msgs)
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
			if lookup != nil && len(m.ToolCalls) > 0 {
				if th, ok := lookup(assistantReasoningFingerprint(m.Content, m.ToolCalls)); ok && strings.TrimSpace(th.Signature) != "" {
					blocks = append(blocks, map[string]any{
						"type":      "thinking",
						"thinking":  th.Thinking,
						"signature": th.Signature,
					})
				}
			}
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
			clean, payloads, _ := ToolMessageWireContent(m.Content)
			block := map[string]any{
				"type":        "tool_result",
				"tool_use_id": m.ToolCallID,
				"content":     clean,
			}
			if len(payloads) > 0 {
				contentBlocks := make([]map[string]any, 0, len(payloads)+1)
				if strings.TrimSpace(clean) != "" {
					contentBlocks = append(contentBlocks, map[string]any{"type": "text", "text": clean})
				}
				for _, payload := range payloads {
					contentBlocks = append(contentBlocks, map[string]any{
						"type": "image",
						"source": map[string]any{
							"type":       "base64",
							"media_type": payload.MIME,
							"data":       payload.Base64,
						},
					})
				}
				block["content"] = contentBlocks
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

// buildAnthropicSystemBlocks splits the system prompt into a byte-stable
// cached prefix (base prompt + trusted project instructions + skill index)
// and an uncached dynamic tail (<persistent-memory> / <environment>).
func buildAnthropicSystemBlocks(sys string) []map[string]any {
	sys = strings.TrimSpace(sys)
	if sys == "" {
		return nil
	}
	splitIdx := -1
	for _, marker := range []string{"\n\n<persistent-memory>", "\n\n<environment>"} {
		if idx := strings.Index(sys, marker); idx > 0 {
			if splitIdx == -1 || idx < splitIdx {
				splitIdx = idx
			}
		}
	}
	if splitIdx > 0 {
		staticPart := strings.TrimSpace(sys[:splitIdx])
		dynamicPart := strings.TrimSpace(sys[splitIdx:])
		blocks := []map[string]any{
			{
				"type":          "text",
				"text":          staticPart,
				"cache_control": map[string]string{"type": "ephemeral"},
			},
		}
		if dynamicPart != "" {
			blocks = append(blocks, map[string]any{
				"type": "text",
				"text": dynamicPart,
			})
		}
		return blocks
	}
	return []map[string]any{
		{
			"type":          "text",
			"text":          sys,
			"cache_control": map[string]string{"type": "ephemeral"},
		},
	}
}

// applyHistoryCacheBreakpoint marks the last content block of the penultimate
// message with an ephemeral cache breakpoint so multi-turn histories reuse cached KV.
func applyHistoryCacheBreakpoint(msgs []map[string]any) {
	if len(msgs) < 2 {
		return
	}
	target := msgs[len(msgs)-2]
	blocks, ok := target["content"].([]map[string]any)
	if !ok || len(blocks) == 0 {
		return
	}
	blocks[len(blocks)-1]["cache_control"] = map[string]string{"type": "ephemeral"}
}

const anthropicAdvancedToolUseBeta = "advanced-tool-use-2025-11-20"

func convertAnthropicTools(tools []synth.ToolDefinition) []map[string]any {
	out, _ := convertAnthropicToolsWithDefer(tools, nil)
	return out
}

func convertAnthropicToolsWithDefer(tools []synth.ToolDefinition, deferred map[string]bool) ([]map[string]any, bool) {
	out := make([]map[string]any, 0, len(tools))
	hasDeferred := false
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
		entry := map[string]any{
			"name":         t.Function.Name,
			"description":  t.Function.Description,
			"input_schema": schema,
		}
		if deferred != nil && deferred[t.Function.Name] {
			entry["defer_loading"] = true
			hasDeferred = true
		}
		out = append(out, entry)
	}
	if len(out) > 0 {
		out[len(out)-1]["cache_control"] = map[string]string{"type": "ephemeral"}
	}
	return out, hasDeferred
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
	var lookup func(string) (anthropicThinking, bool)
	if p.anthropicThinkingReplayEnabled() {
		lookup = p.thinking.lookup
	}
	msgs, sys := convertAnthropicMessagesWithThinking(req.Messages, lookup)
	applyHistoryCacheBreakpoint(msgs)
	payload := map[string]any{
		"model":      p.resolveModel(req.Model),
		"messages":   msgs,
		"max_tokens": p.resolveMaxTokens(req.MaxTokens),
	}
	if sysBlocks := buildAnthropicSystemBlocks(sys); len(sysBlocks) > 0 {
		payload["system"] = sysBlocks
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
	p.recordCacheUsage(resp.Usage.CacheCreationInputTokens, resp.Usage.CacheReadInputTokens)
	totalIn := resp.Usage.InputTokens + resp.Usage.CacheCreationInputTokens + resp.Usage.CacheReadInputTokens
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
			PromptTokens:     totalIn,
			CompletionTokens: resp.Usage.OutputTokens,
			TotalTokens:      totalIn + resp.Usage.OutputTokens,
		},
	}, nil
}

func (p *nativeAnthropicProvider) Stream(ctx context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	var lookup func(string) (anthropicThinking, bool)
	if p.anthropicThinkingReplayEnabled() {
		lookup = p.thinking.lookup
	}
	msgs, sys := convertAnthropicMessagesWithThinking(req.Messages, lookup)
	applyHistoryCacheBreakpoint(msgs)
	payload := map[string]any{
		"model":      p.resolveModel(req.Model),
		"messages":   msgs,
		"max_tokens": p.resolveMaxTokens(req.MaxTokens),
		"stream":     true,
	}
	if sysBlocks := buildAnthropicSystemBlocks(sys); len(sysBlocks) > 0 {
		payload["system"] = sysBlocks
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
	httpReq.Header.Set("User-Agent", "forge-go/"+forgeversion.Get())

	attemptCtx, cancelAttempt := context.WithCancel(ctx)
	httpReq = httpReq.WithContext(attemptCtx)
	resp, err := p.streamHTTP.Do(httpReq)
	if err != nil {
		cancelAttempt()
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		cancelAttempt()
		return nil, fmt.Errorf("anthropic HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	body := newIdleBody(&cancelBody{ReadCloser: resp.Body, cancel: cancelAttempt}, streamIdleTimeout())

	ch := make(chan synth.Chunk, 32)
	go func() {
		defer close(ch)
		defer body.Close()
		send := func(c synth.Chunk) bool {
			select {
			case ch <- c:
				return true
			case <-ctx.Done():
				return false
			}
		}

		sc := bufio.NewScanner(body)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		var baseInput, inputTokens, cacheCreate, cacheRead int
		var streamText, streamThinking strings.Builder
		var streamSignature string
		sawData, sawStop := false, false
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
				Index   int    `json:"index"`
				Message struct {
					Usage struct {
						InputTokens              int `json:"input_tokens"`
						CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
						CacheReadInputTokens     int `json:"cache_read_input_tokens"`
					} `json:"usage"`
				} `json:"message"`
				ContentBlock struct {
					Type      string `json:"type"`
					Thinking  string `json:"thinking"`
					Signature string `json:"signature"`
				} `json:"content_block"`
				Delta struct {
					Type       string `json:"type"`
					Text       string `json:"text"`
					Thinking   string `json:"thinking"`
					Signature  string `json:"signature"`
					StopReason string `json:"stop_reason"`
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
			if json.Unmarshal([]byte(data), &evt) != nil {
				continue
			}
			switch evt.Type {
			case "message_start":
				u := evt.Message.Usage
				baseInput = u.InputTokens
				cacheCreate = u.CacheCreationInputTokens
				cacheRead = u.CacheReadInputTokens
				inputTokens = baseInput + u.CacheCreationInputTokens + u.CacheReadInputTokens
			case "content_block_start":
				if evt.ContentBlock.Type == "thinking" {
					if evt.ContentBlock.Thinking != "" {
						streamThinking.WriteString(evt.ContentBlock.Thinking)
					}
					if evt.ContentBlock.Signature != "" {
						streamSignature = evt.ContentBlock.Signature
					}
				}
			case "content_block_delta":
				if evt.Delta.Thinking != "" {
					streamThinking.WriteString(evt.Delta.Thinking)
				}
				if evt.Delta.Signature != "" {
					streamSignature = evt.Delta.Signature
				}
				if evt.Delta.Type == "text_delta" && evt.Delta.Text != "" {
					streamText.WriteString(evt.Delta.Text)
					sawData = true
					if !send(synth.Chunk{Content: evt.Delta.Text}) {
						return
					}
				}
			case "message_delta":
				if evt.Delta.StopReason != "" {
					sawStop = true
				}
				if evt.Usage.CacheCreationInputTokens > 0 {
					cacheCreate = evt.Usage.CacheCreationInputTokens
				}
				if evt.Usage.CacheReadInputTokens > 0 {
					cacheRead = evt.Usage.CacheReadInputTokens
				}
				// message_delta can carry the final cache token counts; recompute
				// the prompt total from the message_start base so inputTokens
				// reflects the updated cache buckets instead of the stale start.
				inputTokens = baseInput + cacheCreate + cacheRead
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
				sawStop = true
				p.recordCacheUsage(cacheCreate, cacheRead)
				p.storeAnthropicThinking(streamText.String(), nil, anthropicThinking{Thinking: streamThinking.String(), Signature: streamSignature})
				_ = send(synth.Chunk{Done: true})
				return
			case "error":
				msg := evt.Error.Message
				switch {
				case evt.Error.Type != "" && msg != "":
					// Keep the type in the emitted text so permanent error
					// types (e.g. invalid_request_error) survive classification.
					msg = evt.Error.Type + ": " + msg
				case msg == "":
					msg = evt.Error.Type
				}
				if msg == "" {
					msg = "anthropic stream error"
				}
				_ = send(synth.Chunk{Error: msg, Done: true})
				return
			}
		}
		if ctx.Err() != nil {
			return
		}
		if err := sc.Err(); err != nil {
			_ = send(synth.Chunk{Error: err.Error(), Done: true})
			return
		}
		if sawStop {
			p.recordCacheUsage(cacheCreate, cacheRead)
			p.storeAnthropicThinking(streamText.String(), nil, anthropicThinking{Thinking: streamThinking.String(), Signature: streamSignature})
			_ = send(synth.Chunk{Done: true})
			return
		}
		if sawData {
			_ = send(synth.Chunk{Error: "provider stream truncated: missing message_stop", Done: true})
		}
	}()

	return ch, nil
}

func (p *nativeAnthropicProvider) CallTools(ctx context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	var lookup func(string) (anthropicThinking, bool)
	if p.anthropicThinkingReplayEnabled() {
		lookup = p.thinking.lookup
	}
	msgs, sys := convertAnthropicMessagesWithThinking(req.Messages, lookup)
	applyHistoryCacheBreakpoint(msgs)
	payload := map[string]any{
		"model":      p.resolveModel(req.Model),
		"messages":   msgs,
		"max_tokens": p.resolveMaxTokens(0),
	}
	if sysBlocks := buildAnthropicSystemBlocks(sys); len(sysBlocks) > 0 {
		payload["system"] = sysBlocks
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
	p.recordCacheUsage(resp.Usage.CacheCreationInputTokens, resp.Usage.CacheReadInputTokens)
	totalIn := resp.Usage.InputTokens + resp.Usage.CacheCreationInputTokens + resp.Usage.CacheReadInputTokens

	out := &synth.ToolCallResponse{
		Usage: synth.Usage{
			PromptTokens:     totalIn,
			CompletionTokens: resp.Usage.OutputTokens,
			TotalTokens:      totalIn + resp.Usage.OutputTokens,
		},
	}
	var text strings.Builder
	var thinking strings.Builder
	var signature string
	for _, b := range resp.Content {
		switch b.Type {
		case "text":
			text.WriteString(b.Text)
		case "thinking":
			thinking.WriteString(b.Thinking)
			if b.Signature != "" {
				signature = b.Signature
			}
		case "tool_use":
			out.ToolCalls = append(out.ToolCalls, synth.FunctionCall{
				ID:        b.ID,
				Name:      b.Name,
				Arguments: parseAnthropicToolInput(b.Input),
			})
		}
	}
	out.Content = text.String()
	p.storeAnthropicThinking(out.Content, out.ToolCalls, anthropicThinking{Thinking: thinking.String(), Signature: signature})
	return out, nil
}
