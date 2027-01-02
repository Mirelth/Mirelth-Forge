package config

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// openAIMessagesWithToolImages renders OpenAI wire messages with the same
// reasoning replay semantics as openAIMessagesWithReasoning, and additionally
// serializes tool image markers.
//
// OpenAI's chat-completions API rejects image content parts inside a "tool"
// message on most gateways, so the default shape emits a synthetic user image
// frame after the contiguous tool-result block (never between parallel tool
// results, which gateways reject with 400). Setting FORGE_TOOL_IMAGE_OPENAI=direct
// (or FORGE_TOOL_IMAGE_DIRECT=1) emits image parts inline on the tool message
// instead for gateways that accept it.
func openAIMessagesWithToolImages(msgs []synth.ChatMessage, lookup func(string, []synth.FunctionCall) string) []map[string]any {
	msgs = ProjectToolImageWindow(msgs)
	lastUser := -1
	for i, m := range msgs {
		if m.Role == "user" {
			lastUser = i
		}
	}
	direct := ToolImageDirectOpenAI()
	out := make([]map[string]any, 0, len(msgs))
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		switch m.Role {
		case "tool":
			var frames []map[string]any
			for i < len(msgs) && msgs[i].Role == "tool" {
				tm := msgs[i]
				clean, payloads, _ := ToolMessageWireContent(tm.Content)
				if direct && len(payloads) > 0 {
					parts := make([]map[string]any, 0, len(payloads)+1)
					if strings.TrimSpace(clean) != "" {
						parts = append(parts, map[string]any{"type": "text", "text": clean})
					}
					for _, payload := range payloads {
						parts = append(parts, openAIToolImagePart(payload))
					}
					out = append(out, map[string]any{
						"role":         "tool",
						"tool_call_id": tm.ToolCallID,
						"content":      parts,
					})
				} else {
					out = append(out, map[string]any{
						"role":         "tool",
						"tool_call_id": tm.ToolCallID,
						"content":      clean,
					})
					for _, payload := range payloads {
						frames = append(frames, openAISyntheticImageFrame(payload))
					}
				}
				i++
			}
			i--
			out = append(out, frames...)
		case "assistant":
			msg := map[string]any{"role": "assistant", "content": m.Content}
			if len(m.ToolCalls) > 0 {
				calls := make([]map[string]any, 0, len(m.ToolCalls))
				for _, tc := range m.ToolCalls {
					args := tc.Arguments
					if strings.TrimSpace(args) == "" {
						args = "{}"
					}
					calls = append(calls, map[string]any{
						"id":   tc.ID,
						"type": "function",
						"function": map[string]any{
							"name":      tc.Name,
							"arguments": args,
						},
					})
				}
				msg["tool_calls"] = calls
				if lookup != nil && i > lastUser {
					if r := lookup(m.Content, m.ToolCalls); r != "" {
						msg["reasoning_content"] = r
					}
				}
			}
			out = append(out, msg)
		case "system":
			out = append(out, map[string]any{"role": "system", "content": m.Content})
		default:
			out = append(out, map[string]any{"role": "user", "content": m.Content})
		}
	}
	return out
}

func openAIToolImagePart(payload ToolImagePayload) map[string]any {
	return map[string]any{
		"type": "image_url",
		"image_url": map[string]any{
			"url": ToolImageDataURL(payload),
		},
	}
}

func openAISyntheticImageFrame(payload ToolImagePayload) map[string]any {
	return map[string]any{
		"role": "user",
		"content": []map[string]any{
			{"type": "text", "text": ToolImageFrameLabel(payload)},
			openAIToolImagePart(payload),
		},
	}
}

// openAINativePayload builds a non-streaming OpenAI-compatible request from
// the same image-aware wire messages used by the streaming path.
func (p *toolStreamProvider) openAINativePayload(req *synth.CompletionRequest, tools []synth.ToolDefinition) map[string]any {
	model := p.cfg.Model
	if strings.TrimSpace(model) == "" && req != nil {
		model = req.Model
	}
	payload := map[string]any{
		"model":    model,
		"messages": p.openAIWireMessages(req.Messages),
		"stream":   false,
	}
	if len(tools) > 0 {
		payload["tools"] = openAIToolPayload(tools)
	}
	if p.cfg.Temperature > 0 {
		payload["temperature"] = p.cfg.Temperature
	}
	if p.cfg.MaxTokens > 0 {
		payload["max_tokens"] = p.cfg.MaxTokens
	}
	if p.cfg.ThinkingEffort != "" {
		payload["reasoning_effort"] = string(p.cfg.ThinkingEffort)
	}
	return payload
}

// openAINativeCall issues one non-streaming OpenAI-compatible request built
// from openAIWireMessages. Used on fallback and CallTools cache-miss paths when
// tool images are present, because the wrapped Synth OpenAI-compatible
// provider only reads ChatMessage.Content and would drop the images while
// leaking raw markers.
func (p *toolStreamProvider) openAINativeCall(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition) (*synth.ToolCallResponse, error) {
	payload := p.openAINativePayload(req, tools)
	endpoint := openAIStreamEndpoint(p.cfg)
	if p.cfg.Provider == "azure" || p.cfg.Provider == "azure-openai" {
		endpoint = azureChatEndpoint(p.cfg)
	}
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
	}, newStreamBudget(streamRetryAttempts()))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("openai non-stream response read: %w", err)
	}
	var parsed openAINonStreamResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("openai non-stream response parse: %w", err)
	}
	out := &synth.ToolCallResponse{}
	if len(parsed.Choices) > 0 {
		msg := parsed.Choices[0].Message
		out.Content = msg.Content
		for i, tc := range msg.ToolCalls {
			id := tc.ID
			if id == "" {
				id = fmt.Sprintf("openai_call_%d", i)
			}
			out.ToolCalls = append(out.ToolCalls, synth.FunctionCall{
				ID:        id,
				Name:      tc.Function.Name,
				Arguments: tc.Function.Arguments,
			})
		}
	}
	if parsed.Usage != nil {
		if usage := parsed.Usage.toSynthUsage(); usage != nil {
			out.Usage = *usage
		}
		p.addCacheStats(0, parsed.Usage.cacheReadTokens())
		p.addCacheMiss(parsed.Usage.cacheMissTokens())
	}
	return out, nil
}
