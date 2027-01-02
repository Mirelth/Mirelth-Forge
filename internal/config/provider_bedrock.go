package config

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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

// bedrockProvider talks to the Bedrock Runtime Converse API. Streaming is
// synthesized from one completion: Bedrock's event-stream framing is binary and
// would need AWS's event-stream decoder, while the agent loop only needs chunks.
type bedrockProvider struct {
	cfg        synth.Config
	http       *http.Client
	region     string
	accessKey  string
	secretKey  string
	sessionKey string
}

func newBedrockProvider(c synth.Config) (synth.Provider, error) {
	region := firstNonEmpty(os.Getenv("AWS_REGION"), os.Getenv("AWS_DEFAULT_REGION"))
	if region == "" {
		region = "us-east-1"
	}
	p := &bedrockProvider{
		cfg:        c,
		http:       &http.Client{Timeout: 180 * time.Second},
		region:     region,
		accessKey:  strings.TrimSpace(os.Getenv("AWS_ACCESS_KEY_ID")),
		secretKey:  strings.TrimSpace(os.Getenv("AWS_SECRET_ACCESS_KEY")),
		sessionKey: strings.TrimSpace(os.Getenv("AWS_SESSION_TOKEN")),
	}
	if strings.TrimSpace(c.BaseURL) == "" && (p.accessKey == "" || p.secretKey == "") {
		return nil, fmt.Errorf("bedrock provider 需要 AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY（以及 AWS_REGION）")
	}
	return p, nil
}

func (p *bedrockProvider) endpoint() string {
	base := strings.TrimRight(strings.TrimSpace(p.cfg.BaseURL), "/")
	if base != "" {
		if strings.HasSuffix(base, "/converse") {
			return base
		}
		return base + "/model/" + url.PathEscape(p.cfg.Model) + "/converse"
	}
	return fmt.Sprintf("https://bedrock-runtime.%s.amazonaws.com/model/%s/converse", p.region, url.PathEscape(p.cfg.Model))
}

type bedrockContent struct {
	Text       string `json:"text,omitempty"`
	CachePoint *struct {
		Type string `json:"type"`
	} `json:"cachePoint,omitempty"`
	ToolUse *struct {
		ToolUseID string          `json:"toolUseId"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
	} `json:"toolUse,omitempty"`
	ToolResult *struct {
		ToolUseID string `json:"toolUseId"`
		Content   []struct {
			Text string `json:"text"`
		} `json:"content"`
	} `json:"toolResult,omitempty"`
}

type bedrockMessage struct {
	Role    string           `json:"role"`
	Content []bedrockContent `json:"content"`
}

type bedrockResponse struct {
	Output struct {
		Message struct {
			Role    string           `json:"role"`
			Content []bedrockContent `json:"content"`
		} `json:"message"`
	} `json:"output"`
	Usage *struct {
		InputTokens  int `json:"inputTokens"`
		OutputTokens int `json:"outputTokens"`
		TotalTokens  int `json:"totalTokens"`
	} `json:"usage"`
	Message string `json:"message"`
}

func bedrockMessages(msgs []synth.ChatMessage) ([]bedrockMessage, string) {
	var out []bedrockMessage
	system := ""
	for _, m := range msgs {
		switch m.Role {
		case "system":
			if system != "" {
				system += "\n\n"
			}
			system += m.Content
		case "assistant":
			content := []bedrockContent{}
			if m.Content != "" {
				content = append(content, bedrockContent{Text: m.Content})
			}
			for _, tc := range m.ToolCalls {
				input := json.RawMessage(tc.Arguments)
				if len(input) == 0 || !json.Valid(input) {
					input = json.RawMessage("{}")
				}
				content = append(content, bedrockContent{ToolUse: &struct {
					ToolUseID string          `json:"toolUseId"`
					Name      string          `json:"name"`
					Input     json.RawMessage `json:"input"`
				}{ToolUseID: tc.ID, Name: tc.Name, Input: input}})
			}
			if len(content) > 0 {
				out = append(out, bedrockMessage{Role: "assistant", Content: content})
			}
		case "tool":
			part := bedrockContent{ToolResult: &struct {
				ToolUseID string `json:"toolUseId"`
				Content   []struct {
					Text string `json:"text"`
				} `json:"content"`
			}{ToolUseID: m.ToolCallID, Content: []struct {
				Text string `json:"text"`
			}{{Text: m.Content}}}}
			if n := len(out); n > 0 && out[n-1].Role == "user" {
				out[n-1].Content = append(out[n-1].Content, part)
			} else {
				out = append(out, bedrockMessage{Role: "user", Content: []bedrockContent{part}})
			}
		default:
			part := bedrockContent{Text: m.Content}
			if n := len(out); n > 0 && out[n-1].Role == "user" {
				out[n-1].Content = append(out[n-1].Content, part)
			} else {
				out = append(out, bedrockMessage{Role: "user", Content: []bedrockContent{part}})
			}
		}
	}
	return out, system
}

// promptCachingExtraEnabled interprets Extra["prompt_caching"] strictly:
// an explicit false/off/0 disables cache points instead of enabling them.
func promptCachingExtraEnabled(extra map[string]any) bool {
	v, ok := extra["prompt_caching"]
	if !ok || v == nil {
		return false
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "", "0", "false", "off", "no", "none":
			return false
		}
		return true
	case float64:
		return t != 0
	case int:
		return t != 0
	default:
		return true
	}
}

func (p *bedrockProvider) call(ctx context.Context, msgs []synth.ChatMessage, tools []synth.ToolDefinition, maxTokens int) (*synth.CompletionResponse, []synth.FunctionCall, error) {
	messages, system := bedrockMessages(msgs)
	payload := map[string]any{"messages": messages}
	cacheEnabled := promptCachingExtraEnabled(p.cfg.Extra)
	if cacheEnabled && len(messages) > 0 {
		last := &messages[len(messages)-1]
		last.Content = append(last.Content, bedrockContent{CachePoint: &struct {
			Type string `json:"type"`
		}{Type: "default"}})
		payload["messages"] = messages
	}
	if system != "" {
		sysBlocks := []map[string]any{{"text": system}}
		if cacheEnabled {
			sysBlocks = append(sysBlocks, map[string]any{"cachePoint": map[string]any{"type": "default"}})
		}
		payload["system"] = sysBlocks
	}
	inference := map[string]any{}
	if maxTokens > 0 {
		inference["maxTokens"] = maxTokens
	} else if p.cfg.MaxTokens > 0 {
		inference["maxTokens"] = p.cfg.MaxTokens
	}
	if p.cfg.Temperature > 0 {
		inference["temperature"] = p.cfg.Temperature
	}
	if len(inference) > 0 {
		payload["inferenceConfig"] = inference
	}
	if len(tools) > 0 {
		sortedTools := make([]synth.ToolDefinition, len(tools))
		copy(sortedTools, tools)
		sort.SliceStable(sortedTools, func(i, j int) bool {
			return sortedTools[i].Function.Name < sortedTools[j].Function.Name
		})
		specs := make([]map[string]any, 0, len(sortedTools))
		for _, t := range sortedTools {
			spec := map[string]any{"name": t.Function.Name}
			if t.Function.Description != "" {
				spec["description"] = t.Function.Description
			}
			schema := t.Function.Parameters
			if schema == nil {
				schema = map[string]any{"type": "object"}
			}
			spec["inputSchema"] = map[string]any{"json": schema}
			specs = append(specs, map[string]any{"toolSpec": spec})
		}
		payload["toolConfig"] = map[string]any{"tools": specs}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint(), bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if p.accessKey != "" && p.secretKey != "" {
		signAWSV4(req, body, p.accessKey, p.secretKey, p.sessionKey, p.region, "bedrock", time.Now().UTC())
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("bedrock 请求失败：%w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, nil, fmt.Errorf("bedrock HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed bedrockResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, nil, fmt.Errorf("解析 bedrock 响应失败：%w", err)
	}
	if parsed.Message != "" {
		return nil, nil, fmt.Errorf("bedrock: %s", parsed.Message)
	}
	out := &synth.CompletionResponse{Model: p.cfg.Model}
	var calls []synth.FunctionCall
	for _, c := range parsed.Output.Message.Content {
		if c.Text != "" {
			out.Content += c.Text
		}
		if c.ToolUse != nil {
			args := "{}"
			if len(c.ToolUse.Input) > 0 {
				args = string(c.ToolUse.Input)
			}
			calls = append(calls, synth.FunctionCall{ID: c.ToolUse.ToolUseID, Name: c.ToolUse.Name, Arguments: args})
		}
	}
	if parsed.Usage != nil {
		out.Usage = synth.Usage{PromptTokens: parsed.Usage.InputTokens, CompletionTokens: parsed.Usage.OutputTokens, TotalTokens: parsed.Usage.TotalTokens}
	}
	return out, calls, nil
}

func (p *bedrockProvider) Complete(ctx context.Context, req *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	out, _, err := p.call(ctx, req.Messages, nil, req.MaxTokens)
	return out, err
}

func (p *bedrockProvider) Stream(ctx context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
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

func (p *bedrockProvider) CallTools(ctx context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	out, calls, err := p.call(ctx, req.Messages, req.Tools, 0)
	if err != nil {
		return nil, err
	}
	return &synth.ToolCallResponse{Content: out.Content, ToolCalls: calls, Usage: out.Usage}, nil
}

func (p *bedrockProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: p.cfg.Model, Provider: "bedrock", SupportsTools: true, SupportsStreaming: false}
}

// signAWSV4 adds an AWS Signature Version 4 Authorization header. Only the
// headers Bedrock actually requires are signed, keeping the canonical request
// easy to audit.
func signAWSV4(req *http.Request, body []byte, accessKey, secretKey, sessionToken, region, service string, now time.Time) {
	amzDate := now.Format("20060102T150405Z")
	date := now.Format("20060102")
	payloadHash := sha256Hex(body)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	signed := []string{"content-type", "host", "x-amz-content-sha256", "x-amz-date"}
	if sessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", sessionToken)
		signed = append(signed, "x-amz-security-token")
	}
	headers := map[string]string{
		"content-type":         req.Header.Get("Content-Type"),
		"host":                 req.URL.Host,
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           amzDate,
	}
	if sessionToken != "" {
		headers["x-amz-security-token"] = sessionToken
	}
	var canonicalHeaders strings.Builder
	for _, h := range signed {
		canonicalHeaders.WriteString(h + ":" + strings.TrimSpace(headers[h]) + "\n")
	}
	signedHeaders := strings.Join(signed, ";")
	canonicalRequest := strings.Join([]string{
		req.Method,
		req.URL.EscapedPath(),
		req.URL.Query().Encode(),
		canonicalHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")
	scope := date + "/" + region + "/" + service + "/aws4_request"
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonicalRequest))
	kDate := hmacSHA256([]byte("AWS4"+secretKey), []byte(date))
	kRegion := hmacSHA256(kDate, []byte(region))
	kService := hmacSHA256(kRegion, []byte(service))
	kSigning := hmacSHA256(kService, []byte("aws4_request"))
	signature := hex.EncodeToString(hmacSHA256(kSigning, []byte(stringToSign)))
	req.Header.Set("Authorization", fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		accessKey, scope, signedHeaders, signature))
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key, data []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(data)
	return m.Sum(nil)
}
