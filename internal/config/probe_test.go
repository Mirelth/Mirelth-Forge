package config

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProbeModelContext(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"other-model","context_length":8192},{"id":"openkodo/test-model","context_length":1000000}]}`))
	}))
	defer srv.Close()
	n, err := ProbeModelContext(context.Background(), Config{Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "k", Model: "test-model"})
	if err != nil || n != 1000000 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if _, err := ProbeModelContext(context.Background(), Config{Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "k", Model: "missing"}); err == nil {
		t.Fatal("expected error for unknown model")
	}
}

func TestProbeModelPricingCapabilitiesAndCost(t *testing.T) {
	ResetRuntimeModels()
	defer ResetRuntimeModels()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"openkodo/test-model","context_length":1000000,"tool_call":true,"reasoning":true,
			"supported_parameters":["tools"],
			"pricing":{"prompt":"0.00000015","completion":"0.0000006","input_cache_read":"0.000000003"},
			"modalities":{"input":["text","image"]}}]}`))
	}))
	defer srv.Close()
	cfg := Config{Provider: "openai", BaseURL: srv.URL + "/v1", APIKey: "k", Model: "test-model"}
	probe, err := ProbeModel(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if probe.Context != 1000000 || !probe.Tools || !probe.Vision || !probe.Reasoning {
		t.Fatalf("probe = %+v", probe)
	}
	if probe.PromptPerToken != 0.00000015 || probe.OutputPerToken != 0.0000006 {
		t.Fatalf("prices = %+v", probe)
	}
	RegisterRuntimeModel(ModelSpec{
		ID: "test-model", Provider: "openai", ContextWindow: probe.Context,
		PromptPricePer1M: probe.PromptPerToken * 1e6, CompletionPricePer1M: probe.OutputPerToken * 1e6,
		CacheReadPer1M: probe.CacheReadPerTok * 1e6, ToolCall: probe.Tools, Vision: probe.Vision,
	})
	spec, ok := LookupModel("openkodo/test-model")
	if !ok || spec.ContextWindow != 1000000 {
		t.Fatalf("lookup = %+v ok=%v", spec, ok)
	}
	cost := EstimateCostUSD("openkodo/test-model", 1_000_000, 100_000, 0)
	if cost <= 0 {
		t.Fatalf("estimated cost = %v, want > 0", cost)
	}
	const want = 0.15 + 0.06
	if diff := cost - want; diff > 1e-9 || diff < -1e-9 {
		t.Fatalf("cost = %v, want %v", cost, want)
	}
}
