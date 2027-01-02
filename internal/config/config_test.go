package config

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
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

func TestAnthropicNativeProviderToolCallingAndBaseURL(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("FORGE_BASE_URL", "")
	t.Setenv("SYNTH_LLM_BASE_URL", "")
	t.Setenv("OPENAI_BASE_URL", "https://openai-only.example/v1")
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:3425")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-env")

	antCfg := Load(Overrides{Provider: "anthropic", DataDir: tmp, Cwd: tmp})
	if antCfg.BaseURL != "http://127.0.0.1:3425" {
		t.Fatalf("expected ANTHROPIC_BASE_URL, got %q", antCfg.BaseURL)
	}
	oaiCfg := Load(Overrides{Provider: "openai", DataDir: tmp, Cwd: tmp})
	if oaiCfg.BaseURL != "https://openai-only.example/v1" {
		t.Fatalf("expected OPENAI_BASE_URL for openai, got %q", oaiCfg.BaseURL)
	}

	var sawToolResult bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Fatalf("unexpected anthropic path: %s", r.URL.Path)
		}
		if r.Header.Get("x-api-key") != "sk-ant-test" || r.Header.Get("anthropic-version") == "" {
			t.Fatalf("missing anthropic auth/version headers: %v", r.Header)
		}
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Stream   bool            `json:"stream"`
			System   json.RawMessage `json:"system"`
			Messages []struct {
				Role    string `json:"role"`
				Content []struct {
					Type      string `json:"type"`
					Text      string `json:"text"`
					ToolUseID string `json:"tool_use_id"`
				} `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatalf("invalid anthropic request JSON: %v\nbody=%s", err, string(raw))
		}
		for _, m := range req.Messages {
			for _, b := range m.Content {
				if b.Type == "tool_result" && b.ToolUseID == "toolu_1" {
					sawToolResult = true
				}
			}
		}
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10}}}\n\n")
			_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"stream-ok\"}}\n\n")
			_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":4}}\n\n")
			_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if !sawToolResult {
			_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"reading"},{"type":"tool_use","id":"toolu_1","name":"read_file","input":{"path":"main.go"}}],"model":"test","usage":{"input_tokens":12,"output_tokens":8}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"msg_2","type":"message","role":"assistant","content":[{"type":"text","text":"all done"}],"model":"test","usage":{"input_tokens":20,"output_tokens":5}}`)
	}))
	defer srv.Close()

	cfg := Load(configForTestAnthropic(tmp, srv.URL))
	p, err := BuildProvider(cfg)
	if err != nil {
		t.Fatalf("BuildProvider(anthropic): %v", err)
	}
	ctx := context.Background()
	res1, err := p.CallTools(ctx, &synth.ToolCallRequest{
		Messages: []synth.ChatMessage{
			{Role: "system", Content: "be helpful"},
			{Role: "user", Content: "check main.go"},
		},
		Tools: []synth.ToolDefinition{{
			Type:     "function",
			Function: synth.FunctionDefinition{Name: "read_file", Description: "read", Parameters: map[string]any{"type": "object"}},
		}},
	})
	if err != nil {
		t.Fatalf("CallTools round 1 failed: %v", err)
	}
	if len(res1.ToolCalls) != 1 || res1.ToolCalls[0].Name != "read_file" || !strings.Contains(res1.ToolCalls[0].Arguments, `"main.go"`) {
		t.Fatalf("unexpected tool call parsed: %+v", res1)
	}

	res2, err := p.CallTools(ctx, &synth.ToolCallRequest{
		Messages: []synth.ChatMessage{
			{Role: "system", Content: "be helpful"},
			{Role: "user", Content: "check main.go"},
			{Role: "assistant", Content: res1.Content, ToolCalls: res1.ToolCalls},
			{Role: "tool", ToolCallID: "toolu_1", Content: "package main"},
		},
	})
	if err != nil || !sawToolResult || res2.Content != "all done" {
		t.Fatalf("CallTools round 2 failed: res=%+v sawToolResult=%v err=%v", res2, sawToolResult, err)
	}

	ch, err := p.Stream(ctx, &synth.CompletionRequest{
		Messages: []synth.ChatMessage{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Stream failed: %v", err)
	}
	var streamed strings.Builder
	for ck := range ch {
		if ck.Error != "" {
			t.Fatalf("stream chunk error: %s", ck.Error)
		}
		streamed.WriteString(ck.Content)
	}
	if streamed.String() != "stream-ok" {
		t.Fatalf("unexpected stream output: %q", streamed.String())
	}
}

func configForTestAnthropic(tmp, baseURL string) Overrides {
	return Overrides{
		Provider: "anthropic",
		BaseURL:  baseURL,
		APIKey:   "sk-ant-test",
		Model:    "claude-sonnet-4-5",
		DataDir:  tmp,
		Cwd:      tmp,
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

func TestWebSearchOptionsFromConfigAndEnv(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("FORGE_HOME", tmp)
	for _, key := range []string{
		"FORGE_WEB_SEARCH_BACKEND",
		"SEARXNG_URL",
		"SEARXNG_API_KEY",
		"FORGE_SEARXNG_ALLOW_PRIVATE",
		"TAVILY_API_KEY",
		"BRAVE_API_KEY",
		"BING_API_KEY",
	} {
		t.Setenv(key, "")
	}
	fileCfg := `{
		"webSearchBackend": "tavily",
		"searxngURL": "https://searxng.example",
		"searxngAllowPrivate": true,
		"searxngAPIKey": "file-sx-key",
		"tavilyAPIKey": "file-tv-key"
	}`
	if err := os.WriteFile(filepath.Join(tmp, "config.json"), []byte(fileCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	opts := ResolveWebSearchOptions("")
	if opts.Backend != WebSearchTavily || opts.SearXNGURL != "https://searxng.example" ||
		!opts.SearXNGAllowPrivate || opts.SearXNGAPIKey != "file-sx-key" || opts.TavilyAPIKey != "file-tv-key" {
		t.Fatalf("unexpected file-based options: %+v", opts)
	}
	cfg := Load(Overrides{DataDir: tmp, Cwd: tmp})
	if cfg.WebSearchBackend != WebSearchTavily || cfg.SearXNGURL != "https://searxng.example" ||
		!cfg.SearXNGAllowPrivate || cfg.SearXNGAPIKey != "file-sx-key" || cfg.TavilyAPIKey != "file-tv-key" {
		t.Fatalf("Config not populated from web search file settings: %+v", cfg)
	}

	t.Setenv("FORGE_WEB_SEARCH_BACKEND", "searxng")
	t.Setenv("SEARXNG_URL", "https://env.example")
	t.Setenv("TAVILY_API_KEY", "env-tv-key")
	opts = ResolveWebSearchOptions(tmp)
	if opts.Backend != WebSearchSearXNG || opts.SearXNGURL != "https://env.example" || opts.TavilyAPIKey != "env-tv-key" {
		t.Fatalf("environment must override config: %+v", opts)
	}
	if opts.SearXNGAPIKey != "file-sx-key" {
		t.Fatalf("file key should remain when the env var is unset: %+v", opts)
	}
	t.Setenv("FORGE_SEARXNG_ALLOW_PRIVATE", "0")
	if ResolveWebSearchOptions(tmp).SearXNGAllowPrivate {
		t.Fatal("FORGE_SEARXNG_ALLOW_PRIVATE=0 must override the file opt-in")
	}
	t.Setenv("FORGE_SEARXNG_ALLOW_PRIVATE", "1")
	if !ResolveWebSearchOptions(tmp).SearXNGAllowPrivate {
		t.Fatal("FORGE_SEARXNG_ALLOW_PRIVATE=1 must enable the opt-in")
	}

	t.Setenv("FORGE_WEB_SEARCH_BACKEND", "not-a-backend")
	if got := ResolveWebSearchOptions(tmp).Backend; got != WebSearchAuto {
		t.Fatalf("unknown backend should normalize to auto, got %q", got)
	}
	if NormalizeWebSearchBackend("DDG") != WebSearchDuckDuckGo || NormalizeWebSearchBackend("searx") != WebSearchSearXNG {
		t.Fatal("backend aliases must normalize")
	}
}

func TestSaveNonSensitiveKeepsSearchSecretsOutOfConfig(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("FORGE_HOME", tmp)
	for _, key := range []string{"FORGE_WEB_SEARCH_BACKEND", "SEARXNG_URL", "SEARXNG_API_KEY", "TAVILY_API_KEY"} {
		t.Setenv(key, "")
	}
	if err := os.WriteFile(filepath.Join(tmp, "config.json"), []byte(`{"searxngAPIKey":"file-sx-key","tavilyAPIKey":"file-tv-key"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("SEARXNG_API_KEY", "env-sx-secret")
	t.Setenv("TAVILY_API_KEY", "env-tv-secret")
	cfg := Load(Overrides{DataDir: tmp, Cwd: tmp})
	cfg.WebSearchBackend = WebSearchSearXNG
	cfg.SearXNGURL = "https://saved.example"
	cfg.SearXNGAllowPrivate = true
	if err := SaveNonSensitive(cfg); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(tmp, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, secret := range []string{"env-sx-secret", "env-tv-secret"} {
		if strings.Contains(text, secret) {
			t.Fatalf("SaveNonSensitive leaked environment secret %q: %s", secret, text)
		}
	}
	for _, want := range []string{`"webSearchBackend": "searxng"`, `"searxngURL": "https://saved.example"`, `"searxngAllowPrivate": true`, `"searxngAPIKey": "file-sx-key"`, `"tavilyAPIKey": "file-tv-key"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("config.json missing %s: %s", want, text)
		}
	}
}

func TestAgentPresetNormalizationAndMode(t *testing.T) {
	dir := t.TempDir()
	cfg := Load(Overrides{DataDir: dir, Cwd: dir, PromptAgent: "explore", Mode: ModeBuild})
	if cfg.PromptAgent != AgentExplore {
		t.Fatalf("PromptAgent = %q, want explore", cfg.PromptAgent)
	}
	if cfg.Mode != ModePlan {
		t.Fatalf("explore preset must force Plan mode, got %q", cfg.Mode)
	}

	cfg = Load(Overrides{DataDir: dir, Cwd: dir, PromptAgent: "worker", Mode: ModeBuild})
	if cfg.PromptAgent != AgentWorker || cfg.Mode != ModeBuild {
		t.Fatalf("worker preset = %q/%q, want worker/build", cfg.PromptAgent, cfg.Mode)
	}

	cfg = Load(Overrides{DataDir: dir, Cwd: dir, PromptAgent: "not-a-preset"})
	if cfg.PromptAgent != AgentDefault {
		t.Fatalf("unknown preset should fall back to default, got %q", cfg.PromptAgent)
	}
	if NormalizeAgentPreset("VERIFIER") != AgentVerifier {
		t.Fatal("NormalizeAgentPreset should be case-insensitive")
	}
}

func TestSaveNonSensitiveAndLoadPreserveThemeAndStatusline(t *testing.T) {
	dir := t.TempDir()
	cfg := Load(Overrides{
		Provider:          "demo",
		DataDir:           dir,
		Cwd:               dir,
		Theme:             "mono",
		StatuslineCompact: true,
	})
	if cfg.Theme != "mono" || !cfg.StatuslineCompact {
		t.Fatalf("overrides lost on Load: theme=%q compact=%v", cfg.Theme, cfg.StatuslineCompact)
	}
	if err := SaveNonSensitive(cfg); err != nil {
		t.Fatalf("SaveNonSensitive: %v", err)
	}
	reloaded := Load(Overrides{Provider: "demo", DataDir: dir, Cwd: dir})
	if reloaded.Theme != "mono" || !reloaded.StatuslineCompact {
		t.Fatalf("SaveNonSensitive dropped theme/statuslineCompact: theme=%q compact=%v", reloaded.Theme, reloaded.StatuslineCompact)
	}
}

func TestSandboxCanBeDisabledByEnvAndOverride(t *testing.T) {
	useManagedRoot(t, nil)
	dir := t.TempDir()
	base := Overrides{Provider: "demo", Cwd: dir, DataDir: dir}

	t.Setenv("FORGE_SANDBOX", "")
	if cfg := Load(base); !cfg.Sandbox {
		t.Fatal("sandbox must default to enabled")
	}
	for _, v := range []string{"0", "off", "false", "no", "OFF", " False "} {
		t.Setenv("FORGE_SANDBOX", v)
		if cfg := Load(base); cfg.Sandbox {
			t.Fatalf("FORGE_SANDBOX=%q should disable sandbox", v)
		}
	}

	t.Setenv("FORGE_SANDBOX", "0")
	ov := base
	ov.NoSandbox = true
	if cfg := Load(ov); cfg.Sandbox {
		t.Fatal("Overrides.NoSandbox should disable sandbox")
	}
	t.Setenv("FORGE_SANDBOX", "1")
	if cfg := Load(ov); cfg.Sandbox {
		t.Fatal("Overrides.NoSandbox should win over FORGE_SANDBOX=1")
	}
	if cfg := Load(base); !cfg.Sandbox {
		t.Fatal("FORGE_SANDBOX=1 should keep sandbox enabled")
	}

	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"sandbox":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FORGE_SANDBOX", "1")
	if cfg := Load(base); !cfg.Sandbox {
		t.Fatal("FORGE_SANDBOX=1 should override config.json sandbox=false")
	}
}

func TestManagedPolicyStillForcesSandboxWithNoSandbox(t *testing.T) {
	root := t.TempDir()
	useManagedRoot(t, map[string]string{
		managedPolicyFile: `{"forceSandbox": true}`,
	})
	t.Setenv("FORGE_SANDBOX", "0")
	cfg := Load(Overrides{Provider: "demo", Cwd: root, DataDir: root, NoSandbox: true})
	if !cfg.Sandbox {
		t.Fatal("forceSandbox managed policy must override FORGE_SANDBOX=0 and --no-sandbox")
	}
	useManagedRoot(t, map[string]string{managedPolicyFile: `not json`})
	cfg = Load(Overrides{Provider: "demo", Cwd: root, DataDir: root, NoSandbox: true})
	if !cfg.Sandbox {
		t.Fatal("fail-closed managed policy must keep sandbox enabled")
	}
}

func TestToolProfileDefaultsAndPrecedence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FORGE_TOOL_PROFILE", "")
	t.Setenv("FORGE_DEFER_TOOLS", "")
	base := Overrides{Provider: "demo", Cwd: dir, DataDir: dir, Yes: true}

	if got := NormalizeToolProfile(" Desktop "); got != ToolProfileDesktop {
		t.Fatalf("NormalizeToolProfile(Desktop) = %q", got)
	}
	if got := NormalizeToolProfile(" Minimal "); got != ToolProfileMinimal {
		t.Fatalf("NormalizeToolProfile(Minimal) = %q", got)
	}
	if got := NormalizeToolProfile("bogus"); got != "" {
		t.Fatalf("NormalizeToolProfile(bogus) = %q, want empty", got)
	}

	interactive := Load(base)
	if interactive.ToolProfile != ToolProfileFull || !interactive.DeferTools {
		t.Fatalf("interactive defaults: profile=%q defer=%v, want full/true", interactive.ToolProfile, interactive.DeferTools)
	}

	printCfg := Load(Overrides{Provider: "demo", Cwd: dir, DataDir: dir, Yes: true, PrintMode: true})
	if printCfg.ToolProfile != ToolProfileHeadless {
		t.Fatalf("print mode profile = %q, want headless", printCfg.ToolProfile)
	}
	if !printCfg.DeferTools {
		t.Fatal("headless profile must default DeferTools to true")
	}

	explicit := Load(Overrides{Provider: "demo", Cwd: dir, DataDir: dir, Yes: true, PrintMode: true, ToolProfile: ToolProfileFull})
	if explicit.ToolProfile != ToolProfileFull || !explicit.DeferTools {
		t.Fatalf("explicit full override: profile=%q defer=%v, want full/true", explicit.ToolProfile, explicit.DeferTools)
	}
	explicitNoDefer := Load(Overrides{Provider: "demo", Cwd: dir, DataDir: dir, Yes: true, NoDeferTools: true})
	if explicitNoDefer.DeferTools {
		t.Fatal("NoDeferTools override must disable DeferTools")
	}
	minCfg := Load(Overrides{Provider: "demo", Cwd: dir, DataDir: dir, Yes: true, ToolProfile: ToolProfileMinimal})
	if minCfg.DeferTools {
		t.Fatal("minimal profile must default DeferTools to false")
	}
	t.Setenv("FORGE_DEFER_TOOLS", "0")
	if Load(base).DeferTools {
		t.Fatal("FORGE_DEFER_TOOLS=0 must disable DeferTools")
	}
	t.Setenv("FORGE_DEFER_TOOLS", "")
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"deferTools":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if Load(base).DeferTools {
		t.Fatal(`config.json {"deferTools":false} must disable DeferTools`)
	}
	_ = os.Remove(filepath.Join(dir, "config.json"))

	t.Setenv("FORGE_TOOL_PROFILE", "coding")
	envCfg := Load(Overrides{Provider: "demo", Cwd: dir, DataDir: dir, Yes: true, PrintMode: true})
	if envCfg.ToolProfile != ToolProfileCoding {
		t.Fatalf("FORGE_TOOL_PROFILE profile = %q, want coding", envCfg.ToolProfile)
	}
	flagCfg := Load(Overrides{Provider: "demo", Cwd: dir, DataDir: dir, Yes: true, ToolProfile: ToolProfileDesktop})
	if flagCfg.ToolProfile != ToolProfileDesktop {
		t.Fatalf("flag should beat env, got %q", flagCfg.ToolProfile)
	}

	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"toolProfile":"desktop"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FORGE_TOOL_PROFILE", "")
	fileCfg := Load(base)
	if fileCfg.ToolProfile != ToolProfileDesktop {
		t.Fatalf("config.json toolProfile = %q, want desktop", fileCfg.ToolProfile)
	}

	saveCfg := fileCfg
	saveCfg.ToolProfile = ToolProfileCoding
	if err := SaveNonSensitive(saveCfg); err != nil {
		t.Fatalf("SaveNonSensitive: %v", err)
	}
	reloaded := Load(base)
	if reloaded.ToolProfile != ToolProfileCoding {
		t.Fatalf("reloaded toolProfile = %q, want coding", reloaded.ToolProfile)
	}
}

func TestSaveNonSensitiveDoesNotPinDefaultProfile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FORGE_TOOL_PROFILE", "")
	t.Setenv("FORGE_DEFER_TOOLS", "")
	base := Overrides{Provider: "demo", Cwd: dir, DataDir: dir, Yes: true}

	interactive := Load(base)
	if err := SaveNonSensitive(interactive); err != nil {
		t.Fatalf("SaveNonSensitive: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"toolProfile"`) {
		t.Fatalf("resolved default profile must not be persisted: %s", raw)
	}
	if strings.Contains(string(raw), `"deferTools"`) {
		t.Fatalf("deferTools must not be persisted by default: %s", raw)
	}

	printCfg := Load(Overrides{Provider: "demo", Cwd: dir, DataDir: dir, Yes: true, PrintMode: true})
	if printCfg.ToolProfile != ToolProfileHeadless || !printCfg.DeferTools {
		t.Fatalf("after saving defaults, print mode resolved profile=%q defer=%v, want headless/true", printCfg.ToolProfile, printCfg.DeferTools)
	}

	if err := SaveNonSensitive(printCfg); err != nil {
		t.Fatalf("SaveNonSensitive(print): %v", err)
	}
	raw, err = os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"toolProfile"`) {
		t.Fatalf("PrintMode-derived headless profile must not be persisted: %s", raw)
	}
	if strings.Contains(string(raw), `"deferTools"`) {
		t.Fatalf("headless-derived deferTools must not be persisted: %s", raw)
	}
	reloaded := Load(base)
	if reloaded.ToolProfile != ToolProfileFull || !reloaded.DeferTools {
		t.Fatalf("interactive reload after headless save: profile=%q defer=%v, want full/true", reloaded.ToolProfile, reloaded.DeferTools)
	}

	explicit := Load(Overrides{Provider: "demo", Cwd: dir, DataDir: dir, Yes: true, ToolProfile: ToolProfileCoding})
	if err := SaveNonSensitive(explicit); err != nil {
		t.Fatalf("SaveNonSensitive(explicit): %v", err)
	}
	if got := Load(base).ToolProfile; got != ToolProfileCoding {
		t.Fatalf("explicit profile should round-trip, got %q", got)
	}
}

func TestAutoVerifyConfigResolutionAndPersistence(t *testing.T) {
	t.Setenv("FORGE_VERIFY", "")
	t.Setenv("FORGE_AUTO_VERIFY", "")
	dir := t.TempDir()

	if got := NormalizeVerifyMode("OFF"); got != VerifyOff {
		t.Fatalf("NormalizeVerifyMode(OFF) = %q", got)
	}
	if got := NormalizeVerifyMode("always"); got != VerifyAlways {
		t.Fatalf("NormalizeVerifyMode(always) = %q", got)
	}
	if got := NormalizeVerifyMode("bogus"); got != "" {
		t.Fatalf("NormalizeVerifyMode(bogus) = %q, want empty", got)
	}

	// Default is the conservative "auto" mode.
	cfg := Load(Overrides{Provider: "demo", DataDir: dir, Cwd: dir})
	if cfg.AutoVerify != VerifyAuto {
		t.Fatalf("default AutoVerify = %q, want %q", cfg.AutoVerify, VerifyAuto)
	}

	// config.json autoVerify is honored (snake_case alias also accepted).
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"autoVerify":"always"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg = Load(Overrides{Provider: "demo", DataDir: dir, Cwd: dir})
	if cfg.AutoVerify != VerifyAlways {
		t.Fatalf("file AutoVerify = %q, want always", cfg.AutoVerify)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"auto_verify":"off"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg = Load(Overrides{Provider: "demo", DataDir: dir, Cwd: dir})
	if cfg.AutoVerify != VerifyOff {
		t.Fatalf("snake_case file AutoVerify = %q, want off", cfg.AutoVerify)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"autoVerify":"always"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Environment overrides config.json, and CLI override wins over env.
	t.Setenv("FORGE_VERIFY", "off")
	cfg = Load(Overrides{Provider: "demo", DataDir: dir, Cwd: dir})
	if cfg.AutoVerify != VerifyOff {
		t.Fatalf("env AutoVerify = %q, want off", cfg.AutoVerify)
	}
	cfg = Load(Overrides{Provider: "demo", DataDir: dir, Cwd: dir, AutoVerify: "always"})
	if cfg.AutoVerify != VerifyAlways {
		t.Fatalf("override AutoVerify = %q, want always", cfg.AutoVerify)
	}
	// Invalid overrides are ignored rather than clearing the mode.
	cfg = Load(Overrides{Provider: "demo", DataDir: dir, Cwd: dir, AutoVerify: "bogus"})
	if cfg.AutoVerify != VerifyOff {
		t.Fatalf("invalid override AutoVerify = %q, want env value off", cfg.AutoVerify)
	}

	// SaveNonSensitive persists normalized autoVerify.
	if err := SaveNonSensitive(cfg); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"autoVerify": "off"`) {
		t.Fatalf("config.json missing autoVerify:\n%s", raw)
	}
	t.Setenv("FORGE_VERIFY", "")
	cfg = Load(Overrides{Provider: "demo", DataDir: dir, Cwd: dir})
	if cfg.AutoVerify != VerifyOff {
		t.Fatalf("reloaded AutoVerify = %q, want off", cfg.AutoVerify)
	}
}

func TestBrowserAllowLoopbackConfigLoadSaveEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FORGE_BROWSER_ALLOW_LOOPBACK", "")
	base := Overrides{Provider: "demo", Cwd: dir, DataDir: dir}
	if cfg := Load(base); cfg.BrowserAllowLoopback {
		t.Fatal("BrowserAllowLoopback should default to false")
	}
	cfg := Load(Overrides{Provider: "demo", Cwd: dir, DataDir: dir, BrowserAllowLoopback: true})
	if !cfg.BrowserAllowLoopback {
		t.Fatal("override should enable BrowserAllowLoopback")
	}
	if err := SaveNonSensitive(cfg); err != nil {
		t.Fatalf("SaveNonSensitive: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("read config.json: %v", err)
	}
	if !strings.Contains(string(raw), `"browserAllowLoopback": true`) {
		t.Fatalf("saved config missing browserAllowLoopback: %s", raw)
	}
	if reloaded := Load(base); !reloaded.BrowserAllowLoopback {
		t.Fatal("saved browserAllowLoopback should survive reload")
	}
	t.Setenv("FORGE_BROWSER_ALLOW_LOOPBACK", "0")
	if disabled := Load(base); disabled.BrowserAllowLoopback {
		t.Fatal("FORGE_BROWSER_ALLOW_LOOPBACK=0 should override saved true")
	}
	t.Setenv("FORGE_BROWSER_ALLOW_LOOPBACK", "1")
	if enabled := Load(base); !enabled.BrowserAllowLoopback {
		t.Fatal("FORGE_BROWSER_ALLOW_LOOPBACK=1 should enable loopback")
	}
}

func TestAutoAndAskModesLoadAndHelpers(t *testing.T) {
	tmp := t.TempDir()
	ask := Load(Overrides{Provider: "demo", DataDir: tmp, Cwd: tmp, Mode: ModeAsk})
	if ask.Mode != ModeAsk || !ask.Mode.IsReadOnly() || ask.Approval != ApprovalWrites {
		t.Fatalf("unexpected ask config: mode=%s ro=%v approval=%s", ask.Mode, ask.Mode.IsReadOnly(), ask.Approval)
	}
	auto := Load(Overrides{Provider: "demo", DataDir: tmp, Cwd: tmp, Mode: ModeAuto})
	if auto.Mode != ModeAuto || auto.Mode.IsReadOnly() || auto.Approval != ApprovalNever {
		t.Fatalf("unexpected auto config: mode=%s ro=%v approval=%s", auto.Mode, auto.Mode.IsReadOnly(), auto.Approval)
	}
	if !ModeBuild.IsValid() || !ModePlan.IsValid() || !ModeAsk.IsValid() || !ModeAuto.IsValid() || Mode("bogus").IsValid() {
		t.Fatal("Mode.IsValid mismatch")
	}
	if !ModePlan.IsReadOnly() || !ModeAsk.IsReadOnly() || ModeBuild.IsReadOnly() || ModeAuto.IsReadOnly() {
		t.Fatal("Mode.IsReadOnly mismatch")
	}
}

func TestToolSearchModeResolutionAndPersistence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FORGE_TOOL_SEARCH_MODE", "")
	t.Setenv("FORGE_TOOL_PROFILE", "")
	t.Setenv("FORGE_DEFER_TOOLS", "")
	base := Overrides{Provider: "demo", Cwd: dir, DataDir: dir, Yes: true}

	if got := NormalizeToolSearchMode(" Proxy "); got != ToolSearchModeProxy {
		t.Fatalf("NormalizeToolSearchMode(Proxy) = %q", got)
	}
	if got := NormalizeToolSearchMode("native"); got != ToolSearchModeNative {
		t.Fatalf("NormalizeToolSearchMode(native) = %q", got)
	}
	if got := NormalizeToolSearchMode("bogus"); got != "" {
		t.Fatalf("NormalizeToolSearchMode(bogus) = %q, want empty", got)
	}

	if cfg := Load(base); cfg.ToolSearchMode != ToolSearchModeNative {
		t.Fatalf("default ToolSearchMode = %q, want native", cfg.ToolSearchMode)
	}
	t.Setenv("FORGE_TOOL_SEARCH_MODE", "proxy")
	envCfg := Load(base)
	if envCfg.ToolSearchMode != ToolSearchModeProxy {
		t.Fatalf("FORGE_TOOL_SEARCH_MODE=proxy -> %q", envCfg.ToolSearchMode)
	}
	if !envCfg.DeferTools {
		t.Fatal("proxy mode must imply deferred tool loading by default")
	}
	flagCfg := Load(Overrides{Provider: "demo", Cwd: dir, DataDir: dir, Yes: true, ToolSearchMode: ToolSearchModeNative})
	if flagCfg.ToolSearchMode != ToolSearchModeNative {
		t.Fatalf("explicit flag should beat env, got %q", flagCfg.ToolSearchMode)
	}
	if !flagCfg.DeferTools {
		t.Fatal("interactive default should keep deferred tool loading")
	}

	t.Setenv("FORGE_TOOL_SEARCH_MODE", "")
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"toolSearchMode":"proxy"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fileCfg := Load(base)
	if fileCfg.ToolSearchMode != ToolSearchModeProxy {
		t.Fatalf("config.json toolSearchMode = %q, want proxy", fileCfg.ToolSearchMode)
	}
	if err := SaveNonSensitive(fileCfg); err != nil {
		t.Fatalf("SaveNonSensitive(proxy): %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"toolSearchMode": "proxy"`) {
		t.Fatalf("SaveNonSensitive should persist proxy mode: %s", raw)
	}

	_ = os.Remove(filepath.Join(dir, "config.json"))
	nativeCfg := Load(base)
	if err := SaveNonSensitive(nativeCfg); err != nil {
		t.Fatalf("SaveNonSensitive(native): %v", err)
	}
	raw, err = os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"toolSearchMode"`) {
		t.Fatalf("default native mode must not be persisted: %s", raw)
	}
}

func TestToolDefinitionWithDeferLoadingReservedField(t *testing.T) {
	def := synth.ToolDefinition{
		Type: "function",
		Function: synth.FunctionDefinition{
			Name:        "web_search",
			Description: "search",
			Parameters:  map[string]any{"type": "object"},
		},
	}
	raw, err := json.Marshal(WithDeferLoading(def, true))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{`"defer_loading":true`, `"name":"web_search"`, `"type":"function"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("reserved defer-loading definition missing %s: %s", want, text)
		}
	}
	raw, err = json.Marshal(WithDeferLoading(def, false))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "defer_loading") {
		t.Fatalf("defer_loading should be omitted when false: %s", raw)
	}
}

func TestWorkspaceProgressMirrorConfigMapping(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("FORGE_PROGRESS_MIRROR", "")
	cfg := Load(Overrides{Provider: "demo", DataDir: tmp, Cwd: tmp})
	if cfg.WorkspaceProgressMirror {
		t.Fatal("workspaceProgressMirror should default to false")
	}
	if err := os.WriteFile(filepath.Join(tmp, "config.json"), []byte(`{"workspaceProgressMirror":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded := Load(Overrides{Provider: "demo", DataDir: tmp, Cwd: tmp})
	if !loaded.WorkspaceProgressMirror {
		t.Fatal("config.json workspaceProgressMirror was not mapped onto Config")
	}
	loaded.ToolSearchMode = ToolSearchModeProxy
	if err := SaveNonSensitive(loaded); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(tmp, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"workspaceProgressMirror": true`) {
		t.Fatalf("SaveNonSensitive dropped workspaceProgressMirror: %s", raw)
	}
	if !strings.Contains(string(raw), `"toolSearchMode": "proxy"`) {
		t.Fatalf("SaveNonSensitive dropped toolSearchMode alongside progress mirror: %s", raw)
	}
	reloaded := Load(Overrides{Provider: "demo", DataDir: tmp, Cwd: tmp})
	if !reloaded.WorkspaceProgressMirror || reloaded.ToolSearchMode != ToolSearchModeProxy {
		t.Fatalf("round-trip lost fields: mirror=%v toolSearchMode=%q", reloaded.WorkspaceProgressMirror, reloaded.ToolSearchMode)
	}
	t.Setenv("FORGE_PROGRESS_MIRROR", "0")
	if Load(Overrides{Provider: "demo", DataDir: tmp, Cwd: tmp}).WorkspaceProgressMirror {
		t.Fatal("FORGE_PROGRESS_MIRROR=0 should disable mirror")
	}
	t.Setenv("FORGE_PROGRESS_MIRROR", "1")
	if !Load(Overrides{Provider: "demo", DataDir: tmp, Cwd: tmp}).WorkspaceProgressMirror {
		t.Fatal("FORGE_PROGRESS_MIRROR=1 should enable mirror")
	}
}

func TestConfigInteractiveModes(t *testing.T) {
	tmp := t.TempDir()
	if !Load(Overrides{Provider: "demo", DataDir: tmp, Cwd: tmp}).Interactive {
		t.Fatal("default interactive run should set Config.Interactive")
	}
	if Load(Overrides{Provider: "demo", DataDir: tmp, Cwd: tmp, PrintMode: true}).Interactive {
		t.Fatal("print mode must not be interactive")
	}
	if Load(Overrides{Provider: "demo", DataDir: tmp, Cwd: tmp, NonInteractive: true}).Interactive {
		t.Fatal("eval/rpc/acp/agui modes must not be interactive")
	}
	cfg := Load(Overrides{Provider: "demo", DataDir: tmp, Cwd: tmp})
	if err := SaveNonSensitive(cfg); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(tmp, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "interactive") {
		t.Fatalf("runtime-only Interactive flag must not persist: %s", raw)
	}
}

func TestTurnTimeBudgetConfigResolutionAndActiveValue(t *testing.T) {
	t.Setenv("FORGE_TURN_TIME_BUDGET_SEC", "")
	base := t.TempDir()
	ov := Overrides{DataDir: base, Cwd: base}

	if got := Load(ov).TurnTimeBudgetSec; got != 0 {
		t.Fatalf("default TurnTimeBudgetSec = %d, want 0", got)
	}
	if got := ActiveTurnTimeBudgetSec(); got != 0 {
		t.Fatalf("default ActiveTurnTimeBudgetSec = %d, want 0", got)
	}

	if err := os.WriteFile(filepath.Join(base, "config.json"), []byte(`{"turnTimeBudgetSec": 300}`), 0o600); err != nil {
		t.Fatalf("write config.json: %v", err)
	}
	if got := Load(ov).TurnTimeBudgetSec; got != 300 {
		t.Fatalf("file TurnTimeBudgetSec = %d, want 300", got)
	}
	if got := ActiveTurnTimeBudgetSec(); got != 300 {
		t.Fatalf("ActiveTurnTimeBudgetSec after file load = %d, want 300", got)
	}

	t.Setenv("FORGE_TURN_TIME_BUDGET_SEC", "480")
	if got := Load(ov).TurnTimeBudgetSec; got != 480 {
		t.Fatalf("env TurnTimeBudgetSec = %d, want 480", got)
	}
	if got := ActiveTurnTimeBudgetSec(); got != 480 {
		t.Fatalf("ActiveTurnTimeBudgetSec after env load = %d, want 480", got)
	}

	t.Setenv("FORGE_TURN_TIME_BUDGET_SEC", "0")
	if got := Load(ov).TurnTimeBudgetSec; got != 0 {
		t.Fatalf("env disabled TurnTimeBudgetSec = %d, want 0", got)
	}

	t.Setenv("FORGE_TURN_TIME_BUDGET_SEC", "bogus")
	if got := Load(ov).TurnTimeBudgetSec; got != 300 {
		t.Fatalf("invalid env TurnTimeBudgetSec = %d, want file value 300", got)
	}

	t.Setenv("FORGE_TURN_TIME_BUDGET_SEC", "480")
	if got := Load(Overrides{DataDir: base, Cwd: base, TurnTimeBudgetSec: 120}).TurnTimeBudgetSec; got != 120 {
		t.Fatalf("override TurnTimeBudgetSec = %d, want 120", got)
	}
	if got := Load(Overrides{DataDir: base, Cwd: base, TurnTimeBudgetSec: 0, TurnTimeBudgetSet: true}).TurnTimeBudgetSec; got != 0 {
		t.Fatalf("explicit zero TurnTimeBudgetSec = %d, want 0", got)
	}
	if got := Load(Overrides{DataDir: base, Cwd: base, TurnTimeBudgetSec: -5, TurnTimeBudgetSet: true}).TurnTimeBudgetSec; got != 0 {
		t.Fatalf("negative TurnTimeBudgetSec = %d, want 0", got)
	}

	t.Setenv("FORGE_TURN_TIME_BUDGET_SEC", "")
	cfg := Load(Overrides{DataDir: base, Cwd: base, TurnTimeBudgetSec: 240})
	if cfg.TurnTimeBudgetSec != 240 {
		t.Fatalf("override TurnTimeBudgetSec = %d, want 240", cfg.TurnTimeBudgetSec)
	}
	if err := SaveNonSensitive(cfg); err != nil {
		t.Fatalf("SaveNonSensitive: %v", err)
	}
	if got := Load(ov).TurnTimeBudgetSec; got != 240 {
		t.Fatalf("persisted TurnTimeBudgetSec = %d, want 240", got)
	}
}
