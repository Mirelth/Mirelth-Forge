package config

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// geminiContents converts Synth messages to Gemini generateContent contents.
// Gemini and Vertex share the same parts wire shape, including inlineData for
// tool-produced images.
func geminiContents(msgs []synth.ChatMessage) ([]vertexContent, string) {
	return vertexContents(msgs)
}

func geminiNativeEndpoint(cfg Config, model string) string {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = "https://generativelanguage.googleapis.com"
	}
	if !strings.HasSuffix(base, "/v1beta") && !strings.HasSuffix(base, "/v1") {
		base += "/v1beta"
	}
	m := strings.TrimSpace(model)
	if m == "" {
		m = cfg.Model
	}
	return base + "/models/" + url.PathEscape(m) + ":generateContent"
}

// geminiNativeCall issues one Gemini generateContent request with the native
// inlineData serialization, retrying transient failures within the
// FORGE_STREAM_RETRIES budget. Used only when the conversation carries tool
// image markers: Synth's GeminiProvider only reads ChatMessage.Content and
// would drop the images, so tool-stream paths must send the native payload.
func (p *toolStreamProvider) geminiNativeCall(ctx context.Context, msgs []synth.ChatMessage, tools []synth.ToolDefinition, maxTokens int) (*synth.ToolCallResponse, error) {
	return p.geminiNativeCallBudget(ctx, msgs, tools, maxTokens, newStreamBudget(streamRetryAttempts()))
}

func (p *toolStreamProvider) geminiNativeCallBudget(ctx context.Context, msgs []synth.ChatMessage, tools []synth.ToolDefinition, maxTokens int, budget *streamBudget) (*synth.ToolCallResponse, error) {
	contents, system := geminiContents(msgs)
	payload := map[string]any{"contents": contents}
	if cached := vertexCachedContentName("FORGE_GEMINI_CACHED_CONTENT"); cached != "" {
		// Gemini rejects cachedContent combined with systemInstruction or tools (HTTP 400).
		payload["cachedContent"] = cached
	} else {
		if system != "" {
			payload["systemInstruction"] = map[string]any{"parts": []map[string]any{{"text": system}}}
		}
		if len(tools) > 0 {
			payload["tools"] = []map[string]any{{"functionDeclarations": vertexToolDeclarations(tools)}}
		}
	}
	gen := map[string]any{}
	if maxTokens > 0 {
		gen["maxOutputTokens"] = maxTokens
	} else if p.cfg.MaxTokens > 0 {
		gen["maxOutputTokens"] = p.cfg.MaxTokens
	}
	if p.cfg.Temperature > 0 {
		gen["temperature"] = p.cfg.Temperature
	}
	if len(gen) > 0 {
		payload["generationConfig"] = gen
	}
	endpoint := geminiNativeEndpoint(p.cfg, p.cfg.Model)
	resp, err := doStreamRequest(ctx, func() (*http.Request, error) {
		body, merr := json.Marshal(payload)
		if merr != nil {
			return nil, merr
		}
		httpReq, rerr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if rerr != nil {
			return nil, rerr
		}
		httpReq.Header.Set("Content-Type", "application/json")
		if key := strings.TrimSpace(p.cfg.APIKey); key != "" {
			httpReq.Header.Set("x-goog-api-key", key)
		}
		return httpReq, nil
	}, budget)
	if err != nil {
		return nil, err
	}
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	_ = resp.Body.Close()
	if rerr != nil {
		return nil, fmt.Errorf("gemini 响应读取失败：%w", rerr)
	}
	var parsed vertexResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("解析 gemini 响应失败：%w", err)
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return nil, fmt.Errorf("gemini: %s", parsed.Error.Message)
	}
	out := &synth.ToolCallResponse{}
	if len(parsed.Candidates) > 0 {
		for i, part := range parsed.Candidates[0].Content.Parts {
			if part.Text != "" {
				out.Content += part.Text
			}
			if part.FunctionCall != nil {
				args := "{}"
				if len(part.FunctionCall.Args) > 0 {
					args = string(part.FunctionCall.Args)
				}
				out.ToolCalls = append(out.ToolCalls, synth.FunctionCall{
					ID:        fmt.Sprintf("gemini_call_%d", i),
					Name:      part.FunctionCall.Name,
					Arguments: args,
				})
			}
		}
	}
	if parsed.UsageMetadata != nil {
		out.Usage = synth.Usage{
			PromptTokens:     parsed.UsageMetadata.PromptTokenCount,
			CompletionTokens: parsed.UsageMetadata.CandidatesTokenCount,
			TotalTokens:      parsed.UsageMetadata.TotalTokenCount,
		}
	}
	return out, nil
}

// openGeminiNativeEvents adapts one retried Gemini native call into the
// protocol event stream consumed by resilientToolStream.
func (p *toolStreamProvider) openGeminiNativeEvents(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, budget *streamBudget) (<-chan toolStreamEvent, error) {
	resp, err := p.geminiNativeCallBudget(ctx, req.Messages, tools, req.MaxTokens, budget)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(resp.Content) == "" && len(resp.ToolCalls) == 0 {
		return nil, fmt.Errorf("gemini native response contained no content or tool calls")
	}
	ev := toolStreamEvent{Content: resp.Content, Done: true}
	for i, tc := range resp.ToolCalls {
		ev.Calls = append(ev.Calls, toolCallDelta{
			Index:     i,
			ID:        tc.ID,
			Name:      tc.Name,
			Arguments: tc.Arguments,
		})
	}
	if resp.Usage != (synth.Usage{}) {
		usage := resp.Usage
		ev.Usage = &usage
	}
	ch := make(chan toolStreamEvent, 1)
	ch <- ev
	close(ch)
	return ch, nil
}

// streamGeminiNativeTools answers one tool-enabled turn with a native Gemini
// request and caches the tool calls for the following CallTools call, sharing
// the same retry and non-streaming fallback path as Anthropic/OpenAI/Vertex.
func (p *toolStreamProvider) streamGeminiNativeTools(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, key string) (<-chan synth.Chunk, error) {
	return p.resilientToolStream(ctx, req, tools, key, func(budget *streamBudget) (<-chan toolStreamEvent, error) {
		return p.openGeminiNativeEvents(ctx, req, tools, budget)
	}), nil
}
