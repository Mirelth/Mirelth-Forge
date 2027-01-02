package config

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// useOpenAIResponsesAPI reports whether OpenAI-protocol requests should target
// the Responses API (/v1/responses) instead of /v1/chat/completions.
func useOpenAIResponsesAPI(cfg Config) bool {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("FORGE_OPENAI_WIRE_API")), "responses") {
		return true
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	return strings.HasSuffix(strings.ToLower(base), "/responses")
}

// openAIResponsesEndpoint builds the /responses URL from cfg.BaseURL.
func openAIResponsesEndpoint(cfg Config) string {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	low := strings.ToLower(base)
	if strings.HasSuffix(low, "/responses") {
		return base
	}
	if strings.HasSuffix(low, "/chat/completions") {
		return base[:len(base)-len("/chat/completions")] + "/responses"
	}
	return base + "/responses"
}

func openAIResponsesTools(tools []synth.ToolDefinition) []map[string]any {
	sorted := make([]synth.ToolDefinition, len(tools))
	copy(sorted, tools)
	sort.SliceStable(sorted, func(i, j int) bool {
		return sorted[i].Function.Name < sorted[j].Function.Name
	})
	out := make([]map[string]any, 0, len(sorted))
	for _, t := range sorted {
		params := t.Function.Parameters
		if params == nil {
			params = map[string]any{"type": "object"}
		}
		out = append(out, map[string]any{
			"type":        "function",
			"name":        t.Function.Name,
			"description": t.Function.Description,
			"parameters":  params,
		})
	}
	return out
}

func openAIResponsesInput(msgs []synth.ChatMessage) (instructions string, input []map[string]any) {
	msgs = ProjectToolImageWindow(msgs)
	var sysParts []string
	input = make([]map[string]any, 0, len(msgs))
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		role := strings.ToLower(strings.TrimSpace(m.Role))
		switch role {
		case "system":
			if txt := strings.TrimSpace(m.Content); txt != "" {
				sysParts = append(sysParts, txt)
			}
		case "assistant":
			if m.Content != "" {
				input = append(input, map[string]any{
					"role":    "assistant",
					"content": m.Content,
				})
			}
			for _, tc := range m.ToolCalls {
				args := tc.Arguments
				if strings.TrimSpace(args) == "" {
					args = "{}"
				}
				input = append(input, map[string]any{
					"type":      "function_call",
					"call_id":   tc.ID,
					"name":      tc.Name,
					"arguments": args,
				})
			}
		case "tool":
			var frames []map[string]any
			for i < len(msgs) && strings.EqualFold(strings.TrimSpace(msgs[i].Role), "tool") {
				tm := msgs[i]
				clean, payloads, _ := ToolMessageWireContent(tm.Content)
				input = append(input, map[string]any{
					"type":    "function_call_output",
					"call_id": tm.ToolCallID,
					"output":  clean,
				})
				for _, payload := range payloads {
					frames = append(frames, map[string]any{
						"role": "user",
						"content": []map[string]any{
							{"type": "input_text", "text": ToolImageFrameLabel(payload)},
							{"type": "input_image", "image_url": ToolImageDataURL(payload)},
						},
					})
				}
				i++
			}
			i--
			input = append(input, frames...)
		default:
			input = append(input, map[string]any{
				"role":    "user",
				"content": m.Content,
			})
		}
	}
	return strings.Join(sysParts, "\n\n"), input
}

func (p *toolStreamProvider) openAIResponsesPayload(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition) map[string]any {
	instructions, input := openAIResponsesInput(req.Messages)
	payload := map[string]any{
		"model":  p.requestModel(req),
		"input":  input,
		"stream": true,
	}
	if instructions != "" {
		payload["instructions"] = instructions
	}
	if key := openAIPromptCacheKey(p.cfg); key != "" {
		payload["prompt_cache_key"] = key
	}
	if len(tools) > 0 {
		payload["tools"] = openAIResponsesTools(tools)
	}
	if maxTokens := p.requestMaxTokens(req); maxTokens > 0 {
		payload["max_output_tokens"] = maxTokens
	}
	if !modelRejectsTemperature(p.requestModel(req)) {
		if temp := p.requestTemperature(req); temp > 0 {
			payload["temperature"] = temp
		}
	}
	if effort := p.effectiveReasoningEffort(ctx); effort != "" {
		payload["reasoning"] = map[string]any{"effort": effort}
	}
	return payload
}

type openAIResponsesUsage struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	TotalTokens        int `json:"total_tokens"`
	InputTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
}

type openAIResponsesError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type openAIResponsesInner struct {
	Model             string                `json:"model"`
	Status            string                `json:"status"`
	Usage             *openAIResponsesUsage `json:"usage"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Error *openAIResponsesError `json:"error"`
}

type responsesSSEPayload struct {
	Type        string `json:"type"`
	OutputIndex int    `json:"output_index"`
	ItemID      string `json:"item_id"`
	Delta       string `json:"delta"`
	Arguments   string `json:"arguments"`
	Item        *struct {
		Type      string `json:"type"`
		ID        string `json:"id"`
		CallID    string `json:"call_id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"item"`
	Response *openAIResponsesInner `json:"response"`
	Error    *openAIResponsesError `json:"error"`
}

func (p *toolStreamProvider) openOpenAIResponses(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, budget *streamBudget) (<-chan toolStreamEvent, error) {
	payload := p.openAIResponsesPayload(ctx, req, tools)
	build := func() (*http.Request, error) {
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		endpoint := openAIResponsesEndpoint(p.cfg)
		if isAzureProvider(p.cfg.Provider) {
			endpoint = azureResponsesEndpoint(p.cfg)
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		if p.cfg.APIKey != "" {
			if p.cfg.Provider == "azure" || p.cfg.Provider == "azure-openai" {
				httpReq.Header.Set("api-key", p.cfg.APIKey)
			} else {
				httpReq.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)
			}
		}
		return httpReq, nil
	}

	resp, err := doStreamRequest(ctx, build, budget)
	if err != nil {
		return nil, err
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") {
		return p.openAIResponsesJSONEvents(resp)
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
		indexByItem := map[string]int{}
		argsStreamed := map[int]bool{}
		itemSeen := map[int]bool{}
		sawData := false
		sc := bufio.NewScanner(body)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data == "" || data == "[DONE]" {
				continue
			}
			var ev responsesSSEPayload
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				continue
			}
			switch ev.Type {
			case "response.output_text.delta":
				if ev.Delta != "" {
					sawData = true
					if !send(toolStreamEvent{Content: ev.Delta}) {
						return
					}
				}
			case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
				if ev.Delta != "" {
					sawData = true
					if !send(toolStreamEvent{Reasoning: ev.Delta}) {
						return
					}
				}
			case "response.output_item.added":
				if ev.Item != nil && ev.Item.Type == "function_call" {
					sawData = true
					idx := ev.OutputIndex
					itemSeen[idx] = true
					if ev.Item.ID != "" {
						indexByItem[ev.Item.ID] = idx
					}
					d := toolCallDelta{Index: idx, ID: ev.Item.CallID, Name: ev.Item.Name}
					if d.ID == "" {
						d.ID = ev.Item.ID
					}
					if ev.Item.Arguments != "" {
						d.Arguments = ev.Item.Arguments
						argsStreamed[idx] = true
					}
					if !send(toolStreamEvent{Calls: []toolCallDelta{d}}) {
						return
					}
				}
			case "response.output_item.done":
				if ev.Item != nil && ev.Item.Type == "function_call" {
					sawData = true
					idx := ev.OutputIndex
					if ev.Item.ID != "" {
						indexByItem[ev.Item.ID] = idx
					}
					if !itemSeen[idx] {
						itemSeen[idx] = true
						d := toolCallDelta{Index: idx, ID: ev.Item.CallID, Name: ev.Item.Name}
						if d.ID == "" {
							d.ID = ev.Item.ID
						}
						if ev.Item.Arguments != "" && !argsStreamed[idx] {
							d.Arguments = ev.Item.Arguments
							argsStreamed[idx] = true
						}
						if !send(toolStreamEvent{Calls: []toolCallDelta{d}}) {
							return
						}
					} else if ev.Item.Arguments != "" && !argsStreamed[idx] {
						argsStreamed[idx] = true
						if !send(toolStreamEvent{Calls: []toolCallDelta{{Index: idx, Arguments: ev.Item.Arguments}}}) {
							return
						}
					}
				}
			case "response.function_call_arguments.delta":
				if ev.Delta != "" {
					sawData = true
					idx := ev.OutputIndex
					if mapped, ok := indexByItem[ev.ItemID]; ok {
						idx = mapped
					}
					argsStreamed[idx] = true
					if !send(toolStreamEvent{Calls: []toolCallDelta{{Index: idx, Arguments: ev.Delta}}}) {
						return
					}
				}
			case "response.function_call_arguments.done":
				if ev.Arguments != "" {
					idx := ev.OutputIndex
					if mapped, ok := indexByItem[ev.ItemID]; ok {
						idx = mapped
					}
					if !argsStreamed[idx] {
						sawData = true
						argsStreamed[idx] = true
						if !send(toolStreamEvent{Calls: []toolCallDelta{{Index: idx, Arguments: ev.Arguments}}}) {
							return
						}
					}
				}
			case "response.completed":
				tel := StreamTelemetryFromContext(ctx)
				if ev.Response != nil {
					tel.recordResponseModel(ev.Response.Model)
					tel.recordFinishReason(ev.Response.Status)
				}
				u, cacheRead := p.responsesUsage(ev.Response, sawData)
				if u != nil {
					tel.recordUsage(u.PromptTokens, u.CompletionTokens, cacheRead, 0, 0)
				}
				_ = send(toolStreamEvent{
					Done:            true,
					Usage:           u,
					CacheReadTokens: cacheRead,
				})
				return
			case "response.incomplete":
				tel := StreamTelemetryFromContext(ctx)
				if ev.Response != nil {
					tel.recordResponseModel(ev.Response.Model)
				}
				reason := "incomplete"
				if ev.Response != nil && ev.Response.IncompleteDetails != nil && ev.Response.IncompleteDetails.Reason != "" {
					reason = ev.Response.IncompleteDetails.Reason
				}
				tel.recordFinishReason(reason)
				u, cacheRead := p.responsesUsage(ev.Response, sawData)
				if u != nil || cacheRead > 0 {
					if !send(toolStreamEvent{Usage: u, CacheReadTokens: cacheRead}) {
						return
					}
				}
				_ = send(streamAbortError("response incomplete: " + reason))
				return
			case "response.failed":
				msg := "responses stream failed"
				if ev.Response != nil && ev.Response.Error != nil && ev.Response.Error.Message != "" {
					msg = ev.Response.Error.Message
				}
				_ = send(toolStreamEvent{Error: "openai responses: " + msg, Permanent: permanentStreamErrorText(msg)})
				return
			case "error":
				msg := "responses stream error"
				if ev.Error != nil && ev.Error.Message != "" {
					msg = ev.Error.Message
				}
				_ = send(toolStreamEvent{Error: fmt.Sprintf("openai responses: %s", msg), Permanent: permanentStreamErrorText(msg)})
				return
			}
		}
		if err := sc.Err(); err != nil {
			_ = send(toolStreamEvent{Error: "provider stream read failed: " + err.Error()})
			return
		}
		if sawData {
			_ = send(streamAbortError("missing response.completed"))
		}
	}()
	return events, nil
}

func isAzureProvider(provider string) bool {
	p := strings.ToLower(strings.TrimSpace(provider))
	return p == "azure" || p == "azure-openai"
}

// responsesUsage extracts usage and cached-token telemetry from a Responses
// API response block, booking cache stats once per successful response.
func (p *toolStreamProvider) responsesUsage(resp *openAIResponsesInner, sawData bool) (*synth.Usage, int) {
	if resp == nil || resp.Usage == nil {
		return nil, 0
	}
	ru := resp.Usage
	total := ru.TotalTokens
	if total == 0 {
		total = ru.InputTokens + ru.OutputTokens
	}
	u := &synth.Usage{
		PromptTokens:     ru.InputTokens,
		CompletionTokens: ru.OutputTokens,
		TotalTokens:      total,
	}
	cacheRead := 0
	if ru.InputTokensDetails != nil && ru.InputTokensDetails.CachedTokens > 0 {
		cacheRead = ru.InputTokensDetails.CachedTokens
	}
	if sawData && cacheRead > 0 {
		p.addCacheStats(0, cacheRead)
	}
	return u, cacheRead
}

type openAIResponsesNonStreamResponse struct {
	Output []struct {
		Type      string `json:"type"`
		ID        string `json:"id"`
		CallID    string `json:"call_id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
		Content   []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"output"`
	Usage *openAIResponsesUsage `json:"usage"`
	Error *openAIResponsesError `json:"error"`
}

func (p *toolStreamProvider) openAIResponsesJSONEvents(resp *http.Response) (<-chan toolStreamEvent, error) {
	defer resp.Body.Close()
	var parsed openAIResponsesNonStreamResponse
	dec := json.NewDecoder(io.LimitReader(resp.Body, 32<<20))
	if err := dec.Decode(&parsed); err != nil {
		return nil, fmt.Errorf("openai responses json parse: %w", err)
	}
	events := make(chan toolStreamEvent, 2)
	if parsed.Error != nil && (parsed.Error.Message != "" || parsed.Error.Code != "") {
		msg := strings.TrimSpace(parsed.Error.Message)
		if msg == "" {
			msg = strings.TrimSpace(parsed.Error.Code)
		}
		if msg == "" {
			msg = "responses error"
		}
		events <- toolStreamEvent{Error: "openai responses: " + msg, Permanent: permanentStreamErrorText(msg)}
		close(events)
		return events, nil
	}
	ev := toolStreamEvent{Done: true}
	callIdx := 0
	for _, item := range parsed.Output {
		switch item.Type {
		case "message":
			for _, c := range item.Content {
				if (c.Type == "output_text" || c.Type == "text") && c.Text != "" {
					ev.Content += c.Text
				}
			}
		case "function_call":
			args := item.Arguments
			if strings.TrimSpace(args) == "" {
				args = "{}"
			}
			id := item.CallID
			if id == "" {
				id = item.ID
			}
			ev.Calls = append(ev.Calls, toolCallDelta{Index: callIdx, ID: id, Name: item.Name, Arguments: args})
			callIdx++
		}
	}
	if parsed.Usage != nil {
		ev.Usage = &synth.Usage{
			PromptTokens:     parsed.Usage.InputTokens,
			CompletionTokens: parsed.Usage.OutputTokens,
			TotalTokens:      parsed.Usage.TotalTokens,
		}
		if parsed.Usage.TotalTokens == 0 {
			ev.Usage.TotalTokens = parsed.Usage.InputTokens + parsed.Usage.OutputTokens
		}
		if parsed.Usage.InputTokensDetails != nil && parsed.Usage.InputTokensDetails.CachedTokens > 0 {
			ev.CacheReadTokens = parsed.Usage.InputTokensDetails.CachedTokens
			p.addCacheStats(0, ev.CacheReadTokens)
		}
	}
	events <- ev
	close(events)
	return events, nil
}
