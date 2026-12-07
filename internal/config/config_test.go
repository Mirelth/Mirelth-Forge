package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadAndBuildProvider(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("FORGE_API_KEY", "")
	t.Setenv("SYNTH_LLM_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "sk-openai-only")
	t.Setenv("ANTHROPIC_API_KEY", "")

	ant := Load(Overrides{Provider: "anthropic", DataDir: tmp, Cwd: tmp})
	if ant.APIKey != "" {
		t.Fatalf("OPENAI_API_KEY must not leak to anthropic, got %q", ant.APIKey)
	}
	if ant.Mode != ModeBuild || ant.Approval != ApprovalWrites {
		t.Fatalf("unexpected defaults: mode=%s approval=%s", ant.Mode, ant.Approval)
	}

	oai := Load(Overrides{Provider: "openai", DataDir: tmp, Cwd: tmp, Yes: true, Mode: ModePlan})
	if oai.APIKey != "sk-openai-only" {
		t.Fatalf("expected OPENAI_API_KEY fallback, got %q", oai.APIKey)
	}
	if oai.Approval != ApprovalNever || oai.Mode != ModePlan {
		t.Fatalf("overrides not applied: approval=%s mode=%s", oai.Approval, oai.Mode)
	}

	if err := SaveNonSensitive(oai); err != nil {
		t.Fatalf("SaveNonSensitive: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(tmp, "config.json"))
	if err != nil {
		t.Fatalf("read config.json: %v", err)
	}
	if len(raw) == 0 {
		t.Fatalf("empty config.json")
	}

	for _, name := range []string{"demo", "mock", "openai", "anthropic", "gemini", "deepseek", "qwen", "glm", "ollama", "mistral", "cohere"} {
		cfg := Load(Overrides{Provider: name, APIKey: "k-test", DataDir: tmp, Cwd: tmp})
		p, err := BuildProvider(cfg)
		if err != nil {
			t.Fatalf("BuildProvider(%s) failed: %v", name, err)
		}
		if p == nil {
			t.Fatalf("BuildProvider(%s) returned nil", name)
		}
	}
}

func TestContextLengthThinkingAndCredentials(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("FORGE_API_KEY", "")
	t.Setenv("SYNTH_LLM_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("DEEPSEEK_API_KEY", "")

	if n, ok := ParseContextLength("128k"); !ok || n != 128000 || FormatContextLength(n) != "128k" {
		t.Fatalf("unexpected 128k parse: %d %v", n, ok)
	}
	if n, ok := ParseContextLength("1M"); !ok || n != 1000000 || FormatContextLength(n) != "1M" {
		t.Fatalf("unexpected 1M parse: %d %v", n, ok)
	}
	if lvl, ok := ParseThinkingEffort("high"); !ok || lvl != ThinkingHigh {
		t.Fatalf("unexpected thinking parse: %q %v", lvl, ok)
	}

	// Fresh directory without API key needs onboarding
	fresh := Load(Overrides{Provider: "deepseek", DataDir: tmp, Cwd: tmp})
	if !NeedsOnboarding(fresh) {
		t.Fatalf("expected NeedsOnboarding=true for unconfigured deepseek")
	}

	// Save non-sensitive config + separate 0600 credentials
	fresh.ContextLength = 200000
	fresh.ThinkingEffort = ThinkingHigh
	fresh.APIKey = "sk-secret-123456"
	if err := SaveNonSensitive(fresh); err != nil {
		t.Fatal(err)
	}
	if err := SaveCredential(tmp, "deepseek", fresh.APIKey); err != nil {
		t.Fatal(err)
	}
	rawCfg, _ := os.ReadFile(filepath.Join(tmp, "config.json"))
	if string(rawCfg) == "" || filepath.Base(filepath.Join(tmp, "config.json")) != "config.json" {
		t.Fatalf("invalid config.json")
	}
	// config.json must not contain the secret
	if string(rawCfg) != "" && containsString(string(rawCfg), "sk-secret-123456") {
		t.Fatalf("config.json leaked API key")
	}

	reloaded := Load(Overrides{DataDir: tmp, Cwd: tmp})
	if reloaded.Provider != "deepseek" || reloaded.ContextLength != 200000 || reloaded.ThinkingEffort != ThinkingHigh || reloaded.APIKey != "sk-secret-123456" {
		t.Fatalf("reloaded config mismatch: %+v", reloaded)
	}
	if NeedsOnboarding(reloaded) {
		t.Fatalf("expected NeedsOnboarding=false after saving config")
	}
}

func TestModelCatalogPricingAndPresets(t *testing.T) {
	if _, ok := Presets["openrouter"]; !ok {
		t.Fatal("expected openrouter preset")
	}
	if _, ok := Presets["siliconflow"]; !ok {
		t.Fatal("expected siliconflow preset")
	}
	spec, ok := LookupModel("claude-sonnet-4-5-20250929")
	if !ok || spec.Provider != "anthropic" || spec.ContextWindow < 200000 {
		t.Fatalf("expected prefix lookup for claude-sonnet-4-5, got %+v ok=%v", spec, ok)
	}
	cost := EstimateCostUSD("gpt-4o", 1_000_000, 1_000_000, 500_000)
	if cost < 11.87 || cost > 11.88 {
		t.Fatalf("unexpected cached cost estimate: %f", cost)
	}
	if m := SynthPricingMap(); len(m) < 15 || m["gpt-4o"].PromptPricePer1M != 2.50 {
		t.Fatalf("unexpected SynthPricingMap: len=%d", len(m))
	}
	if cat := FormatModelCatalog("anthropic"); !strings.Contains(cat, "claude-sonnet-4-5") {
		t.Fatalf("unexpected FormatModelCatalog: %s", cat)
	}
}

func TestResolveProviderAPIKeyIsolation(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("OPENAI_API_KEY", "sk-oai-env")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("DEEPSEEK_API_KEY", "sk-ds-env")

	if err := SaveCredential(tmp, "anthropic", "sk-ant-saved"); err != nil {
		t.Fatal(err)
	}
	if got := ResolveProviderAPIKey(tmp, "openai"); got != "sk-oai-env" {
		t.Fatalf("expected openai env key, got %q", got)
	}
	if got := ResolveProviderAPIKey(tmp, "anthropic"); got != "sk-ant-saved" {
		t.Fatalf("expected anthropic saved credential, got %q", got)
	}
	if got := ResolveProviderAPIKey(tmp, "deepseek"); got != "sk-ds-env" {
		t.Fatalf("expected deepseek env key, got %q", got)
	}
	if got := ResolveProviderAPIKey(tmp, "gemini"); got != "" {
		t.Fatalf("expected empty key for unconfigured gemini, got %q", got)
	}
	for _, local := range []string{"demo", "mock", "ollama", ""} {
		if got := ResolveProviderAPIKey(tmp, local); got != "" {
			t.Fatalf("expected empty key for %q, got %q", local, got)
		}
	}
}

func containsString(s, sub string) bool {
	return len(sub) > 0 && len(s) >= len(sub) && (s == sub || indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
