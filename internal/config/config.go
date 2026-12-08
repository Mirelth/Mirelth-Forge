package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

type Mode string

const (
	ModeBuild Mode = "build"
	ModePlan  Mode = "plan"
)

type ApprovalMode string

const (
	ApprovalAll    ApprovalMode = "all"
	ApprovalWrites ApprovalMode = "writes"
	ApprovalNever  ApprovalMode = "never"
)

type ThinkingEffort string

const (
	ThinkingOff    ThinkingEffort = "off"
	ThinkingLow    ThinkingEffort = "low"
	ThinkingMedium ThinkingEffort = "medium"
	ThinkingHigh   ThinkingEffort = "high"
)

var ThinkingLevels = []ThinkingEffort{
	ThinkingOff,
	ThinkingLow,
	ThinkingMedium,
	ThinkingHigh,
}

var ContextPresets = []int{
	32000,
	64000,
	128000,
	200000,
	1000000,
}

var ProviderOrder = []string{
	"openai",
	"anthropic",
	"gemini",
	"deepseek",
	"qwen",
	"glm",
	"ollama",
	"mistral",
	"cohere",
	"openrouter",
	"siliconflow",
	"demo",
}

func ParseThinkingEffort(s string) (ThinkingEffort, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "off", "none", "0":
		return ThinkingOff, true
	case "low":
		return ThinkingLow, true
	case "medium", "med", "mid":
		return ThinkingMedium, true
	case "high", "max":
		return ThinkingHigh, true
	default:
		return "", false
	}
}

func ParseContextLength(s string) (int, bool) {
	raw := strings.ToLower(strings.TrimSpace(s))
	if raw == "" {
		return 0, false
	}
	mult := 1
	if strings.HasSuffix(raw, "m") {
		mult = 1000000
		raw = strings.TrimSuffix(raw, "m")
	} else if strings.HasSuffix(raw, "k") {
		mult = 1000
		raw = strings.TrimSuffix(raw, "k")
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || f <= 0 {
		return 0, false
	}
	n := int(f * float64(mult))
	if n < 4096 {
		n = 4096
	}
	if n > 2000000 {
		n = 2000000
	}
	return n, true
}

func FormatContextLength(n int) string {
	if n <= 0 {
		n = 128000
	}
	if n >= 1000000 && n%1000000 == 0 {
		return fmt.Sprintf("%dM", n/1000000)
	}
	if n >= 1000 {
		return fmt.Sprintf("%dk", n/1000)
	}
	return strconv.Itoa(n)
}

type Preset struct {
	BaseURL string
	Model   string
	KeyEnv  string
}

var Presets = map[string]Preset{
	"openai":    {BaseURL: "https://api.openai.com/v1", Model: "gpt-4o-mini", KeyEnv: "OPENAI_API_KEY"},
	"anthropic": {BaseURL: "https://api.anthropic.com", Model: "claude-sonnet-4-5", KeyEnv: "ANTHROPIC_API_KEY"},
	"gemini":    {BaseURL: "https://generativelanguage.googleapis.com/v1beta", Model: "gemini-2.5-pro", KeyEnv: "GEMINI_API_KEY"},
	"deepseek":  {BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-chat", KeyEnv: "DEEPSEEK_API_KEY"},
	"qwen":      {BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", Model: "qwen-plus", KeyEnv: "DASHSCOPE_API_KEY"},
	"glm":       {BaseURL: "https://open.bigmodel.cn/api/paas/v4", Model: "glm-4", KeyEnv: "ZHIPU_API_KEY"},
	"ollama":    {BaseURL: "http://localhost:11434", Model: "qwen2.5-coder:7b", KeyEnv: ""},
	"mistral":     {BaseURL: "https://api.mistral.ai/v1", Model: "mistral-large-latest", KeyEnv: "MISTRAL_API_KEY"},
	"cohere":      {BaseURL: "https://api.cohere.ai/v2", Model: "command-r-plus", KeyEnv: "COHERE_API_KEY"},
	"openrouter":  {BaseURL: "https://openrouter.ai/api/v1", Model: "anthropic/claude-sonnet-4", KeyEnv: "OPENROUTER_API_KEY"},
	"siliconflow": {BaseURL: "https://api.siliconflow.cn/v1", Model: "deepseek-ai/DeepSeek-V3", KeyEnv: "SILICONFLOW_API_KEY"},
	"demo":        {BaseURL: "", Model: "synth-demo", KeyEnv: ""},
	"mock":        {BaseURL: "", Model: "synth-demo", KeyEnv: ""},
}

type Config struct {
	Provider          string         `json:"provider"`
	BaseURL           string         `json:"baseURL"`
	APIKey            string         `json:"-"`
	Model             string         `json:"model"`
	ContextLength     int            `json:"contextLength"`
	ThinkingEffort    ThinkingEffort `json:"thinkingEffort"`
	MaxTurns          int            `json:"maxTurns"`
	MaxTokens         int            `json:"maxTokens,omitempty"`
	Temperature       float64        `json:"temperature"`
	Mode              Mode           `json:"mode"`
	Approval          ApprovalMode   `json:"approval"`
	Cwd               string         `json:"-"`
	DataDir           string         `json:"-"`
	Sandbox           bool           `json:"sandbox"`
	SandboxNetwork    bool           `json:"sandboxNetwork"`
	MemoryPath        string         `json:"memoryPath,omitempty"`
	SystemPromptExtra string         `json:"systemPrompt,omitempty"`
	ResumeSession     string         `json:"-"`
}

type Overrides struct {
	Provider       string
	BaseURL        string
	Model          string
	APIKey         string
	ContextLength  int
	ThinkingEffort ThinkingEffort
	MaxTurns       int
	MaxTokens      int
	Mode           Mode
	Approval       ApprovalMode
	Cwd            string
	DataDir        string
	MemoryPath     string
	Yes            bool
	ResumeSession  string
}

type fileConfig struct {
	Provider       string         `json:"provider"`
	BaseURL        string         `json:"baseURL"`
	Model          string         `json:"model"`
	ContextLength  int            `json:"contextLength,omitempty"`
	ThinkingEffort ThinkingEffort `json:"thinkingEffort,omitempty"`
	MaxTurns       int            `json:"maxTurns"`
	MaxTokens      int            `json:"maxTokens"`
	Temperature    *float64       `json:"temperature"`
	Mode           Mode           `json:"mode"`
	Approval       ApprovalMode   `json:"approval"`
	Sandbox        *bool          `json:"sandbox"`
	SandboxNetwork *bool          `json:"sandboxNetwork"`
	MemoryPath     string         `json:"memoryPath"`
	SystemPrompt   string         `json:"systemPrompt"`
}

type credentialsFile struct {
	Keys map[string]string `json:"keys"`
}

func LoadCredential(dataDir, provider string) string {
	raw, err := os.ReadFile(filepath.Join(dataDir, "credentials.json"))
	if err != nil {
		return ""
	}
	var cf credentialsFile
	if err := json.Unmarshal(raw, &cf); err != nil || cf.Keys == nil {
		return ""
	}
	return strings.TrimSpace(cf.Keys[strings.ToLower(provider)])
}

// ResolveProviderAPIKey resolves the API key strictly for the target provider from
// its dedicated environment variable or saved credentials.json, returning "" for
// local/demo providers or when no key is configured for that provider.
func ResolveProviderAPIKey(dataDir, provider string) string {
	p := strings.ToLower(strings.TrimSpace(provider))
	if p == "" || p == "demo" || p == "mock" || p == "ollama" {
		return ""
	}
	if preset, ok := Presets[p]; ok && preset.KeyEnv != "" {
		if v := strings.TrimSpace(os.Getenv(preset.KeyEnv)); v != "" {
			return v
		}
	}
	if dataDir != "" {
		if v := LoadCredential(dataDir, p); v != "" {
			return v
		}
	}
	return ""
}

// SaveCredential persists an API key for provider to <dataDir>/credentials.json
// with 0600 permissions, keeping config.json free of secrets.
func SaveCredential(dataDir, provider, apiKey string) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	target := filepath.Join(dataDir, "credentials.json")
	cf := credentialsFile{Keys: map[string]string{}}
	if raw, err := os.ReadFile(target); err == nil {
		_ = json.Unmarshal(raw, &cf)
		if cf.Keys == nil {
			cf.Keys = map[string]string{}
		}
	}
	key := strings.ToLower(strings.TrimSpace(provider))
	val := strings.TrimSpace(apiKey)
	if val == "" {
		delete(cf.Keys, key)
	} else {
		cf.Keys[key] = val
	}
	out, err := json.MarshalIndent(cf, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(target, append(out, '\n'), 0o600)
}

func HasSavedConfig(dataDir string) bool {
	_, err := os.Stat(filepath.Join(dataDir, "config.json"))
	return err == nil
}

// NeedsOnboarding reports whether the user has not yet configured a working
// environment (no config.json saved and no API key for a remote provider).
func NeedsOnboarding(cfg Config) bool {
	if HasSavedConfig(cfg.DataDir) {
		return false
	}
	return Warning(cfg) != ""
}

func readFileConfig(dataDir string) fileConfig {
	raw, err := os.ReadFile(filepath.Join(dataDir, "config.json"))
	if err != nil {
		return fileConfig{}
	}
	var fc fileConfig
	if err := json.Unmarshal(raw, &fc); err != nil {
		return fileConfig{}
	}
	return fc
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func Load(ov Overrides) Config {
	home, _ := os.UserHomeDir()
	defaultDataDir := filepath.Join(home, ".forge")
	dataDir := firstNonEmpty(ov.DataDir, os.Getenv("FORGE_HOME"), defaultDataDir)

	cwd := ov.Cwd
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}

	fc := readFileConfig(dataDir)

	provider := strings.ToLower(firstNonEmpty(ov.Provider, os.Getenv("FORGE_PROVIDER"), fc.Provider, "openai"))
	preset, ok := Presets[provider]
	if !ok {
		preset = Presets["openai"]
	}

	var providerBaseURL string
	switch provider {
	case "anthropic":
		providerBaseURL = os.Getenv("ANTHROPIC_BASE_URL")
	case "gemini":
		providerBaseURL = os.Getenv("GEMINI_BASE_URL")
	}
	var genericBaseURL string
	if provider != "anthropic" && provider != "gemini" && provider != "cohere" && provider != "mistral" {
		genericBaseURL = os.Getenv("OPENAI_BASE_URL")
	}
	baseURL := firstNonEmpty(
		ov.BaseURL,
		os.Getenv("FORGE_BASE_URL"),
		os.Getenv("SYNTH_LLM_BASE_URL"),
		providerBaseURL,
		genericBaseURL,
		fc.BaseURL,
		preset.BaseURL,
	)

	model := firstNonEmpty(
		ov.Model,
		os.Getenv("FORGE_MODEL"),
		os.Getenv("SYNTH_LLM_MODEL"),
		fc.Model,
		preset.Model,
	)

	var presetKey string
	if preset.KeyEnv != "" {
		presetKey = os.Getenv(preset.KeyEnv)
	}
	var genericFallback string
	if provider != "anthropic" && provider != "gemini" && provider != "cohere" && provider != "mistral" {
		genericFallback = os.Getenv("OPENAI_API_KEY")
	}
	apiKey := firstNonEmpty(
		ov.APIKey,
		os.Getenv("FORGE_API_KEY"),
		os.Getenv("SYNTH_LLM_API_KEY"),
		presetKey,
		genericFallback,
		LoadCredential(dataDir, provider),
	)

	contextLength := 128000
	if fc.ContextLength > 0 {
		contextLength = fc.ContextLength
	}
	if v := os.Getenv("FORGE_CONTEXT_LENGTH"); v != "" {
		if n, ok := ParseContextLength(v); ok {
			contextLength = n
		}
	}
	if ov.ContextLength > 0 {
		contextLength = ov.ContextLength
	}

	thinking := ThinkingMedium
	if t, ok := ParseThinkingEffort(string(fc.ThinkingEffort)); ok {
		thinking = t
	}
	if v := os.Getenv("FORGE_THINKING"); v != "" {
		if t, ok := ParseThinkingEffort(v); ok {
			thinking = t
		}
	}
	if t, ok := ParseThinkingEffort(string(ov.ThinkingEffort)); ok {
		thinking = t
	}

	maxTurns := 32
	if fc.MaxTurns > 0 {
		maxTurns = fc.MaxTurns
	}
	if ov.MaxTurns > 0 {
		maxTurns = ov.MaxTurns
	}

	maxTokens := fc.MaxTokens
	if v := os.Getenv("FORGE_MAX_TOKENS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			maxTokens = n
		}
	}
	if ov.MaxTokens > 0 {
		maxTokens = ov.MaxTokens
	}

	temp := 0.2
	if fc.Temperature != nil {
		temp = *fc.Temperature
	}

	mode := ModeBuild
	if fc.Mode == ModePlan || fc.Mode == ModeBuild {
		mode = fc.Mode
	}
	if ov.Mode == ModePlan || ov.Mode == ModeBuild {
		mode = ov.Mode
	}

	approval := ApprovalWrites
	if fc.Approval == ApprovalAll || fc.Approval == ApprovalWrites || fc.Approval == ApprovalNever {
		approval = fc.Approval
	}
	if ov.Approval == ApprovalAll || ov.Approval == ApprovalWrites || ov.Approval == ApprovalNever {
		approval = ov.Approval
	}
	if ov.Yes {
		approval = ApprovalNever
	}

	sandbox := true
	if fc.Sandbox != nil {
		sandbox = *fc.Sandbox
	}
	sandboxNet := false
	if fc.SandboxNetwork != nil {
		sandboxNet = *fc.SandboxNetwork
	}

	memPath := firstNonEmpty(ov.MemoryPath, fc.MemoryPath, filepath.Join(dataDir, "memory.db"))

	return Config{
		Provider:          provider,
		BaseURL:           baseURL,
		APIKey:            apiKey,
		Model:             model,
		ContextLength:     contextLength,
		ThinkingEffort:    thinking,
		MaxTurns:          maxTurns,
		MaxTokens:         maxTokens,
		Temperature:       temp,
		Mode:              mode,
		Approval:          approval,
		Cwd:               cwd,
		DataDir:           dataDir,
		Sandbox:           sandbox,
		SandboxNetwork:    sandboxNet,
		MemoryPath:        memPath,
		SystemPromptExtra: fc.SystemPrompt,
		ResumeSession:     ov.ResumeSession,
	}
}

// SaveNonSensitive persists non-secret configuration fields to <dataDir>/config.json.
func SaveNonSensitive(cfg Config) error {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	fc := fileConfig{
		Provider:       cfg.Provider,
		BaseURL:        cfg.BaseURL,
		Model:          cfg.Model,
		ContextLength:  cfg.ContextLength,
		ThinkingEffort: cfg.ThinkingEffort,
		MaxTurns:       cfg.MaxTurns,
		MaxTokens:      cfg.MaxTokens,
		Temperature:    &cfg.Temperature,
		Mode:           cfg.Mode,
		Approval:       cfg.Approval,
		Sandbox:        &cfg.Sandbox,
		SandboxNetwork: &cfg.SandboxNetwork,
		MemoryPath:     cfg.MemoryPath,
		SystemPrompt:   cfg.SystemPromptExtra,
	}
	raw, err := json.MarshalIndent(fc, "", "  ")
	if err != nil {
		return err
	}
	target := filepath.Join(cfg.DataDir, "config.json")
	return os.WriteFile(target, append(raw, '\n'), 0o600)
}

// BuildProvider constructs a Synth v8.0 LLM Provider wrapped in ResilientProvider for remote calls.
func BuildProvider(cfg Config) (synth.Provider, error) {
	extra := map[string]any{}
	if cfg.ContextLength > 0 {
		extra["context_length"] = cfg.ContextLength
	}
	if cfg.ThinkingEffort != "" {
		extra["reasoning_effort"] = string(cfg.ThinkingEffort)
		extra["thinking_effort"] = string(cfg.ThinkingEffort)
	}
	if cfg.Provider != "demo" && cfg.Provider != "mock" && cfg.Provider != "ollama" {
		extra["prompt_caching"] = true
		extra["cache_control"] = "ephemeral"
	}
	llmCfg := synth.Config{
		APIKey:      cfg.APIKey,
		BaseURL:     cfg.BaseURL,
		Model:       cfg.Model,
		Temperature: cfg.Temperature,
		MaxTokens:   cfg.MaxTokens,
		Extra:       extra,
	}

	var p synth.Provider
	var err error
	switch cfg.Provider {
	case "demo", "mock":
		return synth.NewDemoProvider(), nil
	case "ollama":
		p, err = synth.NewOllamaProvider(llmCfg)
		if err != nil {
			return nil, err
		}
		return p, nil
	case "anthropic":
		p, err = newAnthropicProvider(llmCfg)
	case "gemini":
		p, err = synth.NewGeminiProvider(llmCfg)
	case "deepseek":
		p, err = synth.NewDeepSeekProvider(llmCfg)
	case "qwen":
		p, err = synth.NewQwenProvider(llmCfg)
	case "glm":
		p, err = synth.NewGLMProvider(llmCfg)
	case "mistral":
		p, err = synth.NewMistralProvider(llmCfg)
	case "cohere":
		p, err = synth.NewCohereProvider(llmCfg)
	case "openai", "":
		p, err = synth.NewOpenAIProvider(llmCfg)
	default:
		// Treat unknown custom provider names as OpenAI-compatible endpoints
		p, err = synth.NewOpenAIProvider(llmCfg)
	}
	if err != nil {
		return nil, err
	}
	rp, rerr := synth.NewResilientProvider(p, synth.DefaultResilientConfig())
	if rerr != nil {
		return p, nil
	}
	if csp, ok := p.(CacheStatsProvider); ok {
		return &cacheAwareProvider{Provider: rp, cache: csp}, nil
	}
	return rp, nil
}

type cacheAwareProvider struct {
	synth.Provider
	cache CacheStatsProvider
}

func (c *cacheAwareProvider) CacheStats() CacheStats {
	return c.cache.CacheStats()
}

// BuildMultimodalProvider constructs a Synth v8.0 MultimodalProvider for turns
// that carry image attachments. Returns (nil, nil) for offline/local-only modes
// without vision routing.
func BuildMultimodalProvider(cfg Config) (synth.MultimodalProvider, error) {
	if cfg.Provider == "demo" || cfg.Provider == "mock" || cfg.Provider == "ollama" {
		return nil, nil
	}
	lower := strings.ToLower(cfg.BaseURL)
	isLocalhost := strings.HasPrefix(lower, "http://localhost") ||
		strings.HasPrefix(lower, "http://127.0.0.1") ||
		strings.HasPrefix(lower, "http://[::1]")
	if cfg.APIKey == "" && !isLocalhost {
		return nil, nil
	}
	llmCfg := synth.Config{
		APIKey:      cfg.APIKey,
		BaseURL:     cfg.BaseURL,
		Model:       cfg.Model,
		Temperature: cfg.Temperature,
		MaxTokens:   cfg.MaxTokens,
	}
	return synth.NewMultimodalProvider(llmCfg)
}

func Warning(cfg Config) string {
	if cfg.Provider == "demo" || cfg.Provider == "mock" || cfg.Provider == "ollama" || cfg.APIKey != "" {
		return ""
	}
	lower := strings.ToLower(cfg.BaseURL)
	if strings.HasPrefix(lower, "http://localhost") || strings.HasPrefix(lower, "http://127.0.0.1") || strings.HasPrefix(lower, "http://[::1]") {
		return ""
	}
	return fmt.Sprintf("未检测到 %s API Key，请设置 FORGE_API_KEY 或 SYNTH_LLM_API_KEY（离线体验可用 --provider demo）。", cfg.Provider)
}
