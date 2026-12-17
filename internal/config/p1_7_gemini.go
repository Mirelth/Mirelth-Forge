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
	"time"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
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
	return base + "/models/" + url.PathEscape(m) + ":generateContent?key=" + url.QueryEscape(cfg.APIKey)
}

// geminiNativeCall issues one non-streaming Gemini generateContent request with
// the native inlineData serialization. Used only when the conversation carries
// tool image markers: Synth's GeminiProvider only reads ChatMessage.Content and
// would drop the images, so the tool-stream path must send the native payload.
func (p *toolStreamProvider) geminiNativeCall(ctx context.Context, msgs []synth.ChatMessage, tools []synth.ToolDefinition, maxTokens int) (*synth.ToolCallResponse, error) {
	contents, system := geminiContents(msgs)
	payload := map[string]any{"contents": contents}
	if system != "" {
		payload["systemInstruction"] = map[string]any{"parts": []map[string]any{{"text": system}}}
	}
	if len(tools) > 0 {
		payload["tools"] = []map[string]any{{"functionDeclarations": vertexToolDeclarations(tools)}}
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
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, geminiNativeEndpoint(p.cfg, p.cfg.Model), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 180 * time.Second}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("gemini 请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &streamHTTPError{Status: resp.StatusCode, Body: strings.TrimSpace(string(raw))}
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

// streamGeminiNativeTools answers one tool-enabled turn with a native Gemini
// request (non-streaming, replayed as chunks) and caches the tool calls for the
// following CallTools call, mirroring the single-request contract.
func (p *toolStreamProvider) streamGeminiNativeTools(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, key string) (<-chan synth.Chunk, error) {
	resp, err := p.geminiNativeCall(ctx, req.Messages, tools, req.MaxTokens)
	if err != nil {
		return nil, err
	}
	p.storeCached(key, resp)
	return streamToolResponse(ctx, resp), nil
}
