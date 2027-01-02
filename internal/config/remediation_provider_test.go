package config

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestOpenAIKeyFallbackOnlyForOpenAIProvider(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("FORGE_API_KEY", "")
	t.Setenv("SYNTH_LLM_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "sk-openai-only")
	for _, name := range []string{"azure", "vertex", "deepseek", "qwen", "glm"} {
		cfg := Load(Overrides{Provider: name, DataDir: tmp, Cwd: tmp})
		if cfg.APIKey == "sk-openai-only" {
			t.Fatalf("OPENAI_API_KEY leaked to provider %s", name)
		}
	}
	oai := Load(Overrides{Provider: "openai", DataDir: tmp, Cwd: tmp})
	if oai.APIKey != "sk-openai-only" {
		t.Fatalf("openai fallback missing: %q", oai.APIKey)
	}
}

func TestGeminiNativeCallUsesHeaderNotQueryKey(t *testing.T) {
	var gotPath, gotQuery, gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		gotKey = r.Header.Get("x-goog-api-key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`))
	}))
	defer srv.Close()
	p := newToolStreamProvider(&stubProvider{}, Config{
		Provider: "gemini", BaseURL: srv.URL, APIKey: "secret-key", Model: "gemini-test",
	}).(*toolStreamProvider)
	resp, err := p.geminiNativeCall(context.Background(), []synth.ChatMessage{{Role: "user", Content: "hi"}}, nil, 64)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Content != "ok" {
		t.Fatalf("content = %q", resp.Content)
	}
	if gotKey != "secret-key" {
		t.Fatalf("x-goog-api-key = %q", gotKey)
	}
	if strings.Contains(gotQuery, "key=") {
		t.Fatalf("key leaked into query: %q", gotQuery)
	}
	if !strings.HasSuffix(gotPath, "/models/gemini-test:generateContent") {
		t.Fatalf("path = %q", gotPath)
	}
}

func TestBedrockPromptCachingFalseDisablesCachePoints(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDEXAMPLE")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_REGION", "us-east-1")
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"output":{"message":{"role":"assistant","content":[{"text":"done"}]}}}`))
	}))
	defer srv.Close()
	p, err := newBedrockProvider(synth.Config{
		BaseURL: srv.URL, Model: "anthropic.claude",
		Extra: map[string]any{"prompt_caching": false},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.CallTools(context.Background(), &synth.ToolCallRequest{
		Messages: []synth.ChatMessage{{Role: "system", Content: "sys"}, {Role: "user", Content: "hi"}},
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(body)
	if strings.Contains(string(raw), "cachePoint") {
		t.Fatalf("prompt_caching=false must not emit cachePoint: %s", raw)
	}
}

func TestResponsesOmitsTemperatureForReasoningModels(t *testing.T) {
	for _, model := range []string{"o3", "o4-mini", "o1-preview"} {
		p := &toolStreamProvider{cfg: Config{Provider: "openai", Model: model, Temperature: 0.2}}
		payload := p.openAIResponsesPayload(context.Background(), &synth.CompletionRequest{Messages: []synth.ChatMessage{{Role: "user", Content: "hi"}}}, nil)
		if _, ok := payload["temperature"]; ok {
			t.Fatalf("%s payload should omit temperature: %+v", model, payload)
		}
	}
	p := &toolStreamProvider{cfg: Config{Provider: "openai", Model: "gpt-4o", Temperature: 0.2}}
	payload := p.openAIResponsesPayload(context.Background(), &synth.CompletionRequest{Messages: []synth.ChatMessage{{Role: "user", Content: "hi"}}}, nil)
	if payload["temperature"] != 0.2 {
		t.Fatalf("gpt-4o payload missing temperature: %+v", payload)
	}
}
