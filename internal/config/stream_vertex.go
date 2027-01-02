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

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// streamVertexTools performs one SSE request against Vertex AI's
// streamGenerateContent endpoint, carrying tool declarations.
func (p *toolStreamProvider) streamVertexTools(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, key string) (<-chan synth.Chunk, error) {
	return p.resilientToolStream(ctx, req, tools, key, func(budget *streamBudget) (<-chan toolStreamEvent, error) {
		return p.openVertexTools(ctx, req, tools, budget)
	}), nil
}

func (p *toolStreamProvider) openVertexTools(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, budget *streamBudget) (<-chan toolStreamEvent, error) {
	vcfg := p.cfg
	if model := p.requestModel(req); strings.TrimSpace(model) != "" {
		vcfg.Model = model
	}
	endpoint, err := vertexStreamEndpoint(vcfg)
	if err != nil {
		return nil, err
	}
	contents, system := vertexContents(req.Messages)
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
	if maxTokens := p.requestMaxTokens(req); maxTokens > 0 {
		gen["maxOutputTokens"] = maxTokens
	}
	if temp := p.requestTemperature(req); temp > 0 {
		gen["temperature"] = temp
	}
	if len(gen) > 0 {
		payload["generationConfig"] = gen
	}
	resp, err := doStreamRequest(ctx, func() (*http.Request, error) {
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		setVertexAuth(httpReq, vcfg.APIKey)
		return httpReq, nil
	}, budget)
	if err != nil {
		return nil, err
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "application/json") {
		// Some proxies ignore alt=sse; parse the single JSON body as one event.
		return vertexJSONEvents(resp)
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
		sawData := false
		sawFinish := false
		callIdx := 0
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
			var parsed vertexResponse
			if err := json.Unmarshal([]byte(data), &parsed); err != nil {
				continue
			}
			tel := StreamTelemetryFromContext(ctx)
			tel.recordResponseModel(parsed.ModelVersion)
			if parsed.Error != nil && parsed.Error.Message != "" {
				_ = send(toolStreamEvent{Error: "vertex: " + parsed.Error.Message, Permanent: permanentStreamErrorText(parsed.Error.Message)})
				return
			}
			ev := toolStreamEvent{}
			if len(parsed.Candidates) > 0 {
				if vertexBlockedFinishReason(parsed.Candidates[0].FinishReason) {
					// Safety/policy refusal is permanent: surface the reason
					// instead of retrying it as an empty stream.
					_ = send(toolStreamEvent{Error: vertexBlockedError(parsed.Candidates[0].FinishReason), Permanent: true})
					return
				}
				if parsed.Candidates[0].FinishReason != "" {
					sawFinish = true
					tel.recordFinishReason(parsed.Candidates[0].FinishReason)
				}
				for _, part := range parsed.Candidates[0].Content.Parts {
					if part.Text != "" {
						ev.Content += part.Text
					}
					if part.FunctionCall != nil {
						args := "{}"
						if len(part.FunctionCall.Args) > 0 {
							args = string(part.FunctionCall.Args)
						}
						ev.Calls = append(ev.Calls, toolCallDelta{Index: callIdx, ID: fmt.Sprintf("vertex_call_%d", callIdx), Name: part.FunctionCall.Name, Arguments: args})
						callIdx++
					}
				}
			}
			if parsed.UsageMetadata != nil {
				ev.Usage = &synth.Usage{
					PromptTokens:     parsed.UsageMetadata.PromptTokenCount,
					CompletionTokens: parsed.UsageMetadata.CandidatesTokenCount,
					TotalTokens:      parsed.UsageMetadata.TotalTokenCount,
				}
				tel.recordUsage(ev.Usage.PromptTokens, ev.Usage.CompletionTokens, 0, 0, 0)
			}
			if ev.Content != "" || len(ev.Calls) > 0 || ev.Usage != nil {
				if ev.Content != "" || len(ev.Calls) > 0 {
					sawData = true
				}
				if !send(ev) {
					return
				}
			}
		}
		if err := sc.Err(); err != nil {
			_ = send(toolStreamEvent{Error: "provider stream read failed: " + err.Error()})
			return
		}
		if sawData && !sawFinish {
			// Clean EOF without a finishReason chunk: the response may be cut
			// short, so surface it as retryable truncation.
			_ = send(streamAbortError("missing finishReason"))
			return
		}
		if sawData {
			_ = send(toolStreamEvent{Done: true})
		}
	}()
	return events, nil
}

func vertexJSONEvents(resp *http.Response) (<-chan toolStreamEvent, error) {
	defer resp.Body.Close()
	var parsed vertexResponse
	dec := json.NewDecoder(io.LimitReader(resp.Body, 16<<20))
	if err := dec.Decode(&parsed); err != nil {
		return nil, err
	}
	events := make(chan toolStreamEvent, 4)
	ev := toolStreamEvent{Done: true}
	if len(parsed.Candidates) > 0 {
		if vertexBlockedFinishReason(parsed.Candidates[0].FinishReason) {
			events <- toolStreamEvent{Error: vertexBlockedError(parsed.Candidates[0].FinishReason), Permanent: true}
			close(events)
			return events, nil
		}
		for i, part := range parsed.Candidates[0].Content.Parts {
			if part.Text != "" {
				ev.Content += part.Text
			}
			if part.FunctionCall != nil {
				args := "{}"
				if len(part.FunctionCall.Args) > 0 {
					args = string(part.FunctionCall.Args)
				}
				ev.Calls = append(ev.Calls, toolCallDelta{Index: i, ID: fmt.Sprintf("vertex_call_%d", i), Name: part.FunctionCall.Name, Arguments: args})
			}
		}
	}
	if parsed.UsageMetadata != nil {
		ev.Usage = &synth.Usage{
			PromptTokens:     parsed.UsageMetadata.PromptTokenCount,
			CompletionTokens: parsed.UsageMetadata.CandidatesTokenCount,
			TotalTokens:      parsed.UsageMetadata.TotalTokenCount,
		}
	}
	events <- ev
	close(events)
	return events, nil
}
