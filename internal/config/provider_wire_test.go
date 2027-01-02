package config

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func wireMessages() []synth.ChatMessage {
	return []synth.ChatMessage{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "hi"},
		{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: "call_1", Name: "read_file", Arguments: `{"path":"a.txt"}`}}},
		{Role: "tool", ToolCallID: "call_1", Content: "file body"},
	}
}

func TestAzureProviderRequestShapeAndToolCalls(t *testing.T) {
	var gotKey, gotPath, gotQuery string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey, gotPath, gotQuery = r.Header.Get("api-key"), r.URL.Path, r.URL.RawQuery
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok","tool_calls":[{"id":"c1","function":{"name":"read_file","arguments":"{\"path\":\"b.txt\"}"}}]}}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`))
	}))
	defer srv.Close()
	p, err := newAzureProvider(synth.Config{APIKey: "azure-key", BaseURL: srv.URL + "/openai/deployments/dep", Model: "gpt-4o"})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := p.CallTools(context.Background(), &synth.ToolCallRequest{Messages: wireMessages(), Tools: []synth.ToolDefinition{{
		Type: "function", Function: synth.FunctionDefinition{Name: "read_file", Parameters: map[string]any{"type": "object"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if gotKey != "azure-key" {
		t.Fatalf("api-key header = %q", gotKey)
	}
	if gotPath != "/openai/deployments/dep/chat/completions" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotQuery != "api-version=2024-10-21" {
		t.Fatalf("query = %q", gotQuery)
	}
	if _, ok := body["tools"]; !ok {
		t.Fatalf("request missing tools: %v", body)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "read_file" {
		t.Fatalf("tool calls = %+v", resp.ToolCalls)
	}
	if resp.Usage.TotalTokens != 12 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
	cch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: wireMessages()})
	if err != nil {
		t.Fatal(err)
	}
	var streamed string
	for c := range cch {
		streamed += c.Content
	}
	if streamed != "ok" {
		t.Fatalf("streamed = %q", streamed)
	}
}

func TestVertexRequestShapeAndFunctionCall(t *testing.T) {
	var body map[string]any
	var gotKey, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("x-goog-api-key")
		gotQuery = r.URL.RawQuery
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"thinking"},{"functionCall":{"name":"read_file","args":{"path":"b.txt"}}}]}}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":3,"totalTokenCount":12}}`))
	}))
	defer srv.Close()
	p, err := newVertexProvider(synth.Config{APIKey: "gk", BaseURL: srv.URL + "/models/gemini-test", Model: "gemini-test"})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := p.CallTools(context.Background(), &synth.ToolCallRequest{Messages: wireMessages(), Tools: []synth.ToolDefinition{{
		Type: "function", Function: synth.FunctionDefinition{Name: "read_file", Parameters: map[string]any{"type": "object"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if gotKey != "gk" {
		t.Fatalf("x-goog-api-key header = %q, want gk", gotKey)
	}
	if strings.Contains(gotQuery, "key=") {
		t.Fatalf("API key must not appear in query: %q", gotQuery)
	}
	if _, ok := body["systemInstruction"]; !ok {
		t.Fatalf("missing systemInstruction: %v", body)
	}
	if _, ok := body["tools"]; !ok {
		t.Fatalf("missing tools: %v", body)
	}
	contents, _ := body["contents"].([]any)
	if len(contents) < 3 {
		t.Fatalf("contents = %v", contents)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "read_file" || resp.Content != "thinking" {
		t.Fatalf("response = %+v", resp)
	}
	if resp.Usage.PromptTokens != 9 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
}

func TestBedrockConverseRequestAndToolUse(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDEXAMPLE")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_REGION", "us-east-1")
	var auth, bodyRaw string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		bodyRaw = string(raw)
		_ = json.Unmarshal(raw, &body)
		_, _ = w.Write([]byte(`{"output":{"message":{"role":"assistant","content":[{"text":"done"},{"toolUse":{"toolUseId":"tu1","name":"read_file","input":{"path":"b.txt"}}}]}},"usage":{"inputTokens":7,"outputTokens":2,"totalTokens":9}}`))
	}))
	defer srv.Close()
	p, err := newBedrockProvider(synth.Config{BaseURL: srv.URL, Model: "anthropic.claude", MaxTokens: 100})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := p.CallTools(context.Background(), &synth.ToolCallRequest{Messages: wireMessages(), Tools: []synth.ToolDefinition{{
		Type: "function", Function: synth.FunctionDefinition{Name: "read_file", Parameters: map[string]any{"type": "object"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/") {
		t.Fatalf("authorization = %q", auth)
	}
	if !strings.Contains(auth, "/us-east-1/bedrock/aws4_request") {
		t.Fatalf("authorization scope = %q", auth)
	}
	if !strings.Contains(auth, "SignedHeaders=content-type;host;x-amz-content-sha256;x-amz-date") {
		t.Fatalf("signed headers = %q", auth)
	}
	if _, ok := body["system"]; !ok {
		t.Fatalf("missing system block: %s", bodyRaw)
	}
	if _, ok := body["toolConfig"]; !ok {
		t.Fatalf("missing toolConfig: %s", bodyRaw)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "read_file" || resp.ToolCalls[0].Arguments != `{"path":"b.txt"}` {
		t.Fatalf("tool calls = %+v", resp.ToolCalls)
	}
	if resp.Usage.TotalTokens != 9 || resp.Content != "done" {
		t.Fatalf("response = %+v", resp)
	}
}

func TestBedrockAndVertexMergeParallelToolResults(t *testing.T) {
	msgs := []synth.ChatMessage{
		{Role: "user", Content: "check both"},
		{Role: "assistant", ToolCalls: []synth.FunctionCall{
			{ID: "c1", Name: "read_file", Arguments: `{"path":"a.go"}`},
			{ID: "c2", Name: "read_file", Arguments: `{"path":"b.go"}`},
		}},
		{Role: "tool", ToolCallID: "c1", Content: "body a"},
		{Role: "tool", ToolCallID: "c2", Content: "body b"},
	}
	bMsgs, _ := bedrockMessages(msgs)
	if len(bMsgs) != 3 {
		t.Fatalf("bedrock expected 3 alternating messages, got %d: %+v", len(bMsgs), bMsgs)
	}
	if bMsgs[2].Role != "user" || len(bMsgs[2].Content) != 2 {
		t.Fatalf("bedrock merged user message unexpected: %+v", bMsgs[2])
	}

	vMsgs, _ := vertexContents(msgs)
	if len(vMsgs) != 3 {
		t.Fatalf("vertex expected 3 alternating contents, got %d: %+v", len(vMsgs), vMsgs)
	}
	if vMsgs[2].Role != "user" || len(vMsgs[2].Parts) != 2 {
		t.Fatalf("vertex merged user content unexpected: %+v", vMsgs[2])
	}
}

func TestVertexStreamAssignsToolCallIDs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"functionCall\":{\"name\":\"read_file\",\"args\":{\"path\":\"a.go\"}}},{\"functionCall\":{\"name\":\"grep\",\"args\":{\"pattern\":\"x\"}}}]},\"finishReason\":\"STOP\"}]}\n\n"))
	}))
	defer srv.Close()
	p := newToolStreamProvider(&stubProvider{}, Config{Provider: "vertex", BaseURL: srv.URL + "/models/gemini-test", APIKey: "gk", Model: "gemini-test"}).(*toolStreamProvider)
	p.SetToolDefinitions(testTools())
	ch, err := p.Stream(context.Background(), &synth.CompletionRequest{Messages: testMessages()})
	if err != nil {
		t.Fatal(err)
	}
	drainChunks(t, ch)
	resp, err := p.CallTools(context.Background(), &synth.ToolCallRequest{Messages: testMessages(), Tools: testTools()})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.ToolCalls) != 2 || resp.ToolCalls[0].ID == "" || resp.ToolCalls[1].ID == "" || resp.ToolCalls[0].ID == resp.ToolCalls[1].ID {
		t.Fatalf("expected distinct non-empty vertex call IDs, got %+v", resp.ToolCalls)
	}
}
