package config

import (
	"strings"
	"testing"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestProviderFactoriesCoverPresets(t *testing.T) {
	for name := range Presets {
		switch name {
		case "demo", "mock":
			continue
		}
		if providerFactories[name] == nil {
			t.Errorf("provider preset %q has no constructor in providerFactories", name)
		}
	}
}

func TestUnknownProviderFallsBackToOpenAI(t *testing.T) {
	// An unknown name must remain usable as an OpenAI-compatible endpoint.
	p, err := BuildProvider(Config{
		Provider: "my-custom-openai-compatible",
		APIKey:   "test-key",
		Model:    "some-model",
		BaseURL:  "http://127.0.0.1:1/v1",
	})
	if err != nil {
		t.Fatalf("BuildProvider returned error for an OpenAI-compatible custom provider: %v", err)
	}
	if p == nil {
		t.Fatal("BuildProvider returned a nil provider")
	}
}

func TestForgeDemoProviderSanitizesBranding(t *testing.T) {
	p, err := BuildProvider(Config{Provider: "demo"})
	if err != nil {
		t.Fatalf("BuildProvider(demo): %v", err)
	}
	if !IsDemoProvider(p) {
		t.Fatalf("expected IsDemoProvider(true) for %T", p)
	}
	for _, prompt := range []string{"hello", "status check"} {
		resp, cerr := p.Complete(t.Context(), &synth.CompletionRequest{
			Messages: []synth.ChatMessage{{Role: "user", Content: prompt}},
		})
		if cerr != nil {
			t.Fatalf("Complete(%q): %v", prompt, cerr)
		}
		for _, leaked := range []string{"SYNTH_LLM_API_KEY", "synth config set", "synth profile"} {
			if strings.Contains(resp.Content, leaked) {
				t.Fatalf("demo output leaked %q:\n%s", leaked, resp.Content)
			}
		}
		if !strings.Contains(resp.Content, "FORGE_API_KEY") {
			t.Fatalf("demo output missing FORGE_API_KEY:\n%s", resp.Content)
		}
	}
}
