package config

import (
	"strings"
	"testing"
)

func TestEmbeddedCatalogLoads(t *testing.T) {
	providers, models, updatedAt, err := CatalogStats()
	if err != nil {
		t.Fatalf("CatalogStats: %v", err)
	}
	if providers < 200 {
		t.Fatalf("providers = %d, want >= 200", providers)
	}
	if models < 7000 {
		t.Fatalf("models = %d, want >= 7000", models)
	}
	if updatedAt == "" {
		t.Fatal("expected a non-empty snapshot date")
	}
}

func TestSearchCatalog(t *testing.T) {
	hits := SearchCatalog("claude", "", 10)
	if len(hits) == 0 {
		t.Fatal("expected claude models")
	}
	for _, m := range SearchCatalog("", "openai", 5) {
		if m.Provider != "openai" {
			t.Fatalf("provider filter returned %q", m.Provider)
		}
	}
}

func TestLookupCatalogModelAndSpecFallback(t *testing.T) {
	data := loadCatalogData()
	if len(data.Models) == 0 {
		t.Fatal("empty catalog")
	}
	want := data.Models[0]
	got, ok := LookupCatalogModel(want.ID)
	if !ok || got.Provider != want.Provider {
		t.Fatalf("LookupCatalogModel(%q) = %+v, %v", want.ID, got, ok)
	}
	spec, ok := LookupModel(want.ID)
	if !ok {
		t.Fatalf("LookupModel(%q) did not fall back to the catalog", want.ID)
	}
	if spec.Provider != want.Provider {
		t.Fatalf("spec.Provider = %q, want %q", spec.Provider, want.Provider)
	}
}

func TestFormatCatalogIsBounded(t *testing.T) {
	out := FormatCatalog("", "", 3)
	if !strings.Contains(out, "models.dev 目录") {
		t.Fatalf("missing header: %s", out)
	}
	if !strings.Contains(out, "仅显示前 3 条") {
		t.Fatalf("missing truncation notice: %s", out)
	}
	if none := FormatCatalog("definitely-not-a-model-xyz", "", 5); !strings.Contains(none, "未找到匹配项") {
		t.Fatalf("missing no-result message: %s", none)
	}
}

func TestModelSpecCapabilities(t *testing.T) {
	spec, ok := LookupModel("claude-sonnet-4-5")
	if !ok {
		t.Fatal("curated model not found")
	}
	if !spec.ToolCall || !spec.Vision || !spec.Reasoning {
		t.Fatalf("curated anthropic model should advertise tools/vision/thinking: %+v", spec)
	}
	caps := spec.Capabilities()
	for _, want := range []string{"tools", "vision", "thinking", "cache"} {
		found := false
		for _, c := range caps {
			if c == want {
				found = true
			}
		}
		if !found {
			t.Fatalf("capabilities %v missing %q", caps, want)
		}
	}

	cat, ok := LookupCatalogModel("302ai/claude-3-5-haiku-20241022")
	if !ok {
		t.Skip("catalog snapshot does not contain the sample model")
	}
	if !cat.ToolCall || !cat.Vision {
		t.Fatalf("catalog model should carry tools/vision flags: %+v", cat)
	}
}

func TestModelSupportsCapabilities(t *testing.T) {
	cases := []struct {
		model, cap string
		want       bool
	}{
		{"claude-sonnet-4-5", "tools", true},
		{"claude-sonnet-4-5", "vision", true},
		{"claude-sonnet-4-5", "thinking", true},
		{"claude-sonnet-4-5", "cache", true},
		{"deepseek-chat", "vision", false},
		{"deepseek-chat", "thinking", false},
		{"deepseek-reasoner", "thinking", true},
		{"custom-unknown-model", "tools", true},
		{"custom-unknown-model", "vision", true},
	}
	for _, tc := range cases {
		if got := ModelSupports(tc.model, tc.cap); got != tc.want {
			t.Errorf("ModelSupports(%q, %q) = %v, want %v", tc.model, tc.cap, got, tc.want)
		}
	}
	if ModelSupports("claude-sonnet-4-5", "teleport") {
		t.Error("unknown capability should be unsupported")
	}
}

func TestBuildMultimodalProviderRejectsNonVisionModel(t *testing.T) {
	cfg := Config{Provider: "deepseek", Model: "deepseek-chat", APIKey: "test-key", BaseURL: "https://api.deepseek.com"}
	mm, err := BuildMultimodalProvider(cfg)
	if err != nil {
		t.Fatalf("BuildMultimodalProvider: %v", err)
	}
	if mm != nil {
		t.Fatal("expected nil multimodal provider for a text-only catalog model")
	}
}
