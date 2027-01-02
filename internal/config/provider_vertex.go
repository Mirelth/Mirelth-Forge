package config

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// vertexProvider uses Vertex AI's generateContent REST API with API-key (express)
// authentication. It is non-streaming; Stream synthesizes one completion, which
// is enough for the agent loop (single-request tool streaming is separate).
type vertexProvider struct {
	cfg  synth.Config
	http *http.Client
}

func newVertexProvider(c synth.Config) (synth.Provider, error) {
	if strings.TrimSpace(c.APIKey) == "" {
		return nil, fmt.Errorf("vertex provider 需要 API key（GOOGLE_API_KEY 或 VERTEX_API_KEY）")
	}
	return &vertexProvider{cfg: c, http: &http.Client{Timeout: 180 * time.Second}}, nil
}

// vertexModelBase returns the model resource URL without a method suffix.
func vertexModelBase(cfg Config) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		project := strings.TrimSpace(os.Getenv("VERTEX_PROJECT"))
		location := strings.TrimSpace(os.Getenv("VERTEX_LOCATION"))
		if location == "" {
			location = "us-central1"
		}
		if project == "" {
			return "", fmt.Errorf("vertex 需要 VERTEX_PROJECT 或 --base-url")
		}
		base = fmt.Sprintf("https://%s-aiplatform.googleapis.com/v1/projects/%s/locations/%s/publishers/google/models/%s",
			location, project, location, url.PathEscape(cfg.Model))
	}
	if strings.HasSuffix(base, ":generateContent") {
		base = strings.TrimSuffix(base, ":generateContent")
	}
	if strings.HasSuffix(base, ":streamGenerateContent") {
		base = strings.TrimSuffix(base, ":streamGenerateContent")
	}
	return base, nil
}

func (p *vertexProvider) endpoint() (string, error) {
	base, err := vertexModelBase(cfgFromSynthVertex(p.cfg))
	if err != nil {
		return "", err
	}
	return base + ":generateContent", nil
}

// cfgFromSynthVertex adapts synth.Config for the shared URL builder.
func cfgFromSynthVertex(c synth.Config) Config {
	return Config{Provider: "vertex", BaseURL: c.BaseURL, Model: c.Model}
}

// vertexStreamEndpoint is the SSE endpoint used by the single-request tool path.
// The API key travels in the x-goog-api-key header, never in the URL, so it
// cannot leak through *url.Error messages or HTTP proxy logs.
func vertexStreamEndpoint(cfg Config) (string, error) {
	base, err := vertexModelBase(cfg)
	if err != nil {
		return "", err
	}
	return base + ":streamGenerateContent?alt=sse", nil
}

// setVertexAuth attaches the API key using Vertex's header-based auth.
func setVertexAuth(req *http.Request, key string) {
	if strings.TrimSpace(key) != "" {
		req.Header.Set("x-goog-api-key", key)
	}
}

type vertexPart struct {
	Text         string            `json:"text,omitempty"`
	FunctionCall *vertexCall       `json:"functionCall,omitempty"`
	FunctionResp *vertexRespPart   `json:"functionResponse,omitempty"`
	InlineData   *vertexInlineData `json:"inlineData,omitempty"`
}
type vertexInlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}
type vertexCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}
type vertexRespPart struct {
	Name     string         `json:"name"`
	Response map[string]any `json:"response"`
}
type vertexContent struct {
	Role  string       `json:"role"`
	Parts []vertexPart `json:"parts"`
}
type vertexResponse struct {
	ModelVersion string `json:"modelVersion"`
	Candidates   []struct {
		Content      vertexContent `json:"content"`
		FinishReason string        `json:"finishReason"`
	} `json:"candidates"`
	UsageMetadata *struct {
		PromptTokenCount     int `json:"promptTokenCount"`
		CandidatesTokenCount int `json:"candidatesTokenCount"`
		TotalTokenCount      int `json:"totalTokenCount"`
	} `json:"usageMetadata"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// vertexContents converts Synth messages into Gemini contents. Tool results are
// mapped back to the originating function name via the assistant tool_calls.
func vertexContents(msgs []synth.ChatMessage) ([]vertexContent, string) {
	msgs = ProjectToolImageWindow(msgs)
	var contents []vertexContent
	system := ""
	idToName := map[string]string{}
	for _, m := range msgs {
		switch m.Role {
		case "system":
			if system != "" {
				system += "\n\n"
			}
			system += m.Content
		case "assistant":
			for _, tc := range m.ToolCalls {
				idToName[tc.ID] = tc.Name
			}
			parts := []vertexPart{}
			if m.Content != "" {
				parts = append(parts, vertexPart{Text: m.Content})
			}
			for _, tc := range m.ToolCalls {
				args := json.RawMessage(tc.Arguments)
				if len(args) == 0 || !json.Valid(args) {
					args = json.RawMessage("{}")
				}
				parts = append(parts, vertexPart{FunctionCall: &vertexCall{Name: tc.Name, Args: args}})
			}
			if len(parts) > 0 {
				contents = append(contents, vertexContent{Role: "model", Parts: parts})
			}
		case "tool":
			name := idToName[m.ToolCallID]
			if name == "" {
				name = "tool"
			}
			clean, payloads, _ := ToolMessageWireContent(m.Content)
			part := vertexPart{
				FunctionResp: &vertexRespPart{Name: name, Response: map[string]any{"content": clean}},
			}
			imageParts := make([]vertexPart, 0, len(payloads))
			for _, payload := range payloads {
				imageParts = append(imageParts, vertexPart{
					InlineData: &vertexInlineData{MimeType: payload.MIME, Data: payload.Base64},
				})
			}
			if n := len(contents); n > 0 && contents[n-1].Role == "user" {
				contents[n-1].Parts = append(contents[n-1].Parts, part)
				contents[n-1].Parts = append(contents[n-1].Parts, imageParts...)
			} else {
				parts := append([]vertexPart{part}, imageParts...)
				contents = append(contents, vertexContent{Role: "user", Parts: parts})
			}
		default:
			part := vertexPart{Text: m.Content}
			if n := len(contents); n > 0 && contents[n-1].Role == "user" {
				contents[n-1].Parts = append(contents[n-1].Parts, part)
			} else {
				contents = append(contents, vertexContent{Role: "user", Parts: []vertexPart{part}})
			}
		}
	}
	return contents, system
}

func vertexToolDeclarations(tools []synth.ToolDefinition) []map[string]any {
	sorted := make([]synth.ToolDefinition, len(tools))
	copy(sorted, tools)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].Function.Name < sorted[j].Function.Name
	})
	out := make([]map[string]any, 0, len(sorted))
	for _, t := range sorted {
		fn := map[string]any{"name": t.Function.Name}
		if t.Function.Description != "" {
			fn["description"] = t.Function.Description
		}
		if t.Function.Parameters != nil {
			fn["parameters"] = t.Function.Parameters
		}
		out = append(out, fn)
	}
	return out
}

// vertexBlockedFinishReason reports finishReason values where Gemini refused
// to generate content for safety/policy reasons. Retrying these requests
// cannot succeed and would triple latency while hiding the real cause.
func vertexBlockedFinishReason(reason string) bool {
	switch strings.ToUpper(strings.TrimSpace(reason)) {
	case "SAFETY", "RECITATION", "PROHIBITED_CONTENT", "BLOCKLIST", "SPII", "IMAGE_SAFETY":
		return true
	}
	return false
}

func vertexBlockedError(reason string) string {
	return "vertex: response blocked by safety filter (" + strings.ToUpper(strings.TrimSpace(reason)) + ")"
}

func vertexCachedContentName(env string) string {
	for _, key := range []string{env, "FORGE_VERTEX_CACHED_CONTENT"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return ""
}

func (p *vertexProvider) call(ctx context.Context, msgs []synth.ChatMessage, tools []synth.ToolDefinition, maxTokens int) (*synth.CompletionResponse, []synth.FunctionCall, error) {
	endpoint, err := p.endpoint()
	if err != nil {
		return nil, nil, err
	}
	contents, system := vertexContents(msgs)
	payload := map[string]any{"contents": contents}
	if cached := vertexCachedContentName("FORGE_VERTEX_CACHED_CONTENT"); cached != "" {
		// Vertex/Gemini rejects cachedContent combined with systemInstruction or tools (HTTP 400).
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
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	setVertexAuth(req, p.cfg.APIKey)
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("vertex 请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, nil, fmt.Errorf("vertex HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed vertexResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, nil, fmt.Errorf("解析 vertex 响应失败：%w", err)
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return nil, nil, fmt.Errorf("vertex: %s", parsed.Error.Message)
	}
	out := &synth.CompletionResponse{Model: p.cfg.Model}
	var calls []synth.FunctionCall
	if len(parsed.Candidates) > 0 {
		if vertexBlockedFinishReason(parsed.Candidates[0].FinishReason) {
			return nil, nil, fmt.Errorf("%s", vertexBlockedError(parsed.Candidates[0].FinishReason))
		}
		for i, part := range parsed.Candidates[0].Content.Parts {
			if part.Text != "" {
				out.Content += part.Text
			}
			if part.FunctionCall != nil {
				args := "{}"
				if len(part.FunctionCall.Args) > 0 {
					args = string(part.FunctionCall.Args)
				}
				calls = append(calls, synth.FunctionCall{
					ID:        fmt.Sprintf("vertex_call_%d", i),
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
	return out, calls, nil
}

func (p *vertexProvider) Complete(ctx context.Context, req *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	out, _, err := p.call(ctx, req.Messages, nil, req.MaxTokens)
	return out, err
}

func (p *vertexProvider) Stream(ctx context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	out, err := p.Complete(ctx, req)
	if err != nil {
		return nil, err
	}
	ch := make(chan synth.Chunk, 4)
	go func() {
		defer close(ch)
		if out.Content != "" {
			ch <- synth.Chunk{Content: out.Content}
		}
		u := out.Usage
		ch <- synth.Chunk{Done: true, Usage: &u}
	}()
	return ch, nil
}

func (p *vertexProvider) CallTools(ctx context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	out, calls, err := p.call(ctx, req.Messages, req.Tools, 0)
	if err != nil {
		return nil, err
	}
	return &synth.ToolCallResponse{Content: out.Content, ToolCalls: calls, Usage: out.Usage}, nil
}

func (p *vertexProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: p.cfg.Model, Provider: "vertex", SupportsTools: true, SupportsStreaming: true}
}
