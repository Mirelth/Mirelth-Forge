package config

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// azureOpenAIProvider talks to Azure OpenAI's deployment-scoped REST API. It is
// deliberately non-streaming: Azure deployment names and api-version live in
// the URL, while streaming support differs per api-version and is synthesized
// here from a single completion, which keeps the agent loop unchanged.
type azureOpenAIProvider struct {
	cfg  synth.Config
	http *http.Client
}

func newAzureProvider(c synth.Config) (synth.Provider, error) {
	if strings.TrimSpace(c.APIKey) == "" {
		return nil, fmt.Errorf("azure provider 需要 API key（设置 AZURE_OPENAI_API_KEY）")
	}
	if strings.TrimSpace(c.BaseURL) == "" {
		return nil, fmt.Errorf("azure provider 需要 --base-url（例如 https://<resource>.openai.azure.com/openai/deployments/<deployment>）")
	}
	return &azureOpenAIProvider{cfg: c, http: &http.Client{Timeout: 180 * time.Second}}, nil
}

// azureAPIVersion resolves the Azure OpenAI REST API version.
func azureAPIVersion() string {
	version := strings.TrimSpace(os.Getenv("FORGE_AZURE_API_VERSION"))
	if version == "" {
		version = "2024-10-21"
	}
	return version
}

// appendAzureAPIVersion appends the api-version query parameter without
// clobbering an existing query string or duplicating an explicit version.
func appendAzureAPIVersion(base string) string {
	version := azureAPIVersion()
	if strings.Contains(base, "api-version=") {
		return base
	}
	if strings.Contains(base, "?") {
		return base + "&api-version=" + version
	}
	return base + "?api-version=" + version
}

// azureChatEndpoint builds the deployment-scoped chat completions URL.
func azureChatEndpoint(cfg Config) string {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if !strings.Contains(base, "/chat/completions") {
		base += "/chat/completions"
	}
	return appendAzureAPIVersion(base)
}

// azureResponsesEndpoint builds the Responses API URL with the Azure
// api-version query parameter attached.
func azureResponsesEndpoint(cfg Config) string {
	return appendAzureAPIVersion(openAIResponsesEndpoint(cfg))
}

func (p *azureOpenAIProvider) url() string {
	return azureChatEndpoint(cfgFromSynth(p.cfg))
}

// cfgFromSynth adapts synth.Config for helpers shared with the streaming path.
func cfgFromSynth(c synth.Config) Config {
	return Config{Provider: "azure", BaseURL: c.BaseURL, Model: c.Model, MaxTokens: c.MaxTokens, Temperature: c.Temperature}
}

func (p *azureOpenAIProvider) post(ctx context.Context, payload map[string]any) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("api-key", p.cfg.APIKey)
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("azure 请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("azure HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func (p *azureOpenAIProvider) basePayload(req *synth.CompletionRequest) map[string]any {
	payload := map[string]any{
		"messages": openAIMessages(req.Messages),
		"stream":   false,
	}
	if req.MaxTokens > 0 {
		payload["max_tokens"] = req.MaxTokens
	} else if p.cfg.MaxTokens > 0 {
		payload["max_tokens"] = p.cfg.MaxTokens
	}
	temp := p.cfg.Temperature
	if req.Temperature != nil {
		temp = *req.Temperature
	}
	if temp > 0 {
		payload["temperature"] = temp
	}
	return payload
}

type azureResponse struct {
	Choices []struct {
		Message struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
}

func (p *azureOpenAIProvider) Complete(ctx context.Context, req *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	raw, err := p.post(ctx, p.basePayload(req))
	if err != nil {
		return nil, err
	}
	var parsed azureResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("解析 azure 响应失败：%w", err)
	}
	out := &synth.CompletionResponse{Model: p.cfg.Model}
	if len(parsed.Choices) > 0 {
		out.Content = parsed.Choices[0].Message.Content
	}
	if parsed.Usage != nil {
		out.Usage = synth.Usage{
			PromptTokens:     parsed.Usage.PromptTokens,
			CompletionTokens: parsed.Usage.CompletionTokens,
			TotalTokens:      parsed.Usage.TotalTokens,
		}
	}
	return out, nil
}

// Stream synthesizes a stream from one completion. Callers that need true SSE
// should use the openai-compatible provider against an Azure-compatible gateway.
func (p *azureOpenAIProvider) Stream(ctx context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	resp, err := p.Complete(ctx, req)
	if err != nil {
		return nil, err
	}
	ch := make(chan synth.Chunk, 4)
	go func() {
		defer close(ch)
		if resp.Content != "" {
			ch <- synth.Chunk{Content: resp.Content}
		}
		u := resp.Usage
		ch <- synth.Chunk{Done: true, Usage: &u}
	}()
	return ch, nil
}

func (p *azureOpenAIProvider) CallTools(ctx context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	payload := p.basePayload(&synth.CompletionRequest{Messages: req.Messages})
	payload["tools"] = openAIToolPayload(req.Tools)
	raw, err := p.post(ctx, payload)
	if err != nil {
		return nil, err
	}
	var parsed azureResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("解析 azure 响应失败：%w", err)
	}
	out := &synth.ToolCallResponse{}
	if len(parsed.Choices) > 0 {
		out.Content = parsed.Choices[0].Message.Content
		for i, tc := range parsed.Choices[0].Message.ToolCalls {
			id := tc.ID
			if id == "" {
				id = fmt.Sprintf("azure_call_%d", i)
			}
			out.ToolCalls = append(out.ToolCalls, synth.FunctionCall{ID: id, Name: tc.Function.Name, Arguments: tc.Function.Arguments})
		}
	}
	if parsed.Usage != nil {
		out.Usage = synth.Usage{PromptTokens: parsed.Usage.PromptTokens, CompletionTokens: parsed.Usage.CompletionTokens, TotalTokens: parsed.Usage.TotalTokens}
	}
	return out, nil
}

func (p *azureOpenAIProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: p.cfg.Model, Provider: "azure", SupportsTools: true, SupportsStreaming: true}
}
