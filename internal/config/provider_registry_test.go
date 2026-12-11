package config

import "testing"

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
