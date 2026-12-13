package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

type Mode string

const (
	ModeBuild Mode = "build"
	ModePlan  Mode = "plan"
)

// Agent presets map directly to the embedded prompt packs in
// internal/runtime/prompts/agents. "explore" is paired with Plan mode so the
// read-only promise is enforced by the tool guard, not just the prompt.
const (
	AgentDefault  = "default"
	AgentExplore  = "explore"
	AgentWorker   = "worker"
	AgentVerifier = "verifier"
)

// AgentPresets lists the supported top-level agent presets.
var AgentPresets = []string{AgentDefault, AgentExplore, AgentWorker, AgentVerifier}

// NormalizeAgentPreset returns a valid preset name, or "" when unknown.
func NormalizeAgentPreset(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	for _, p := range AgentPresets {
		if v == p {
			return v
		}
	}
	return ""
}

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

// Compaction defaults. TriggerRatio is the fraction of the context window at
// which a turn proactively compacts; KeepRecentTokens is the verbatim tail
// budget that replaces the old fixed "keep the last 2 messages" rule.
const (
	DefaultCompactionTriggerRatio     = 0.85
	DefaultCompactionKeepRecentTokens = 20000
)

// CompactionOptions tunes automatic context compaction.
type CompactionOptions struct {
	// TriggerRatio compacts once estimated context usage reaches this fraction
	// of the configured window (0.5-0.99, default 0.85).
	TriggerRatio float64
	// ReservedTokens keeps headroom free for the next model response. Zero
	// derives a 2% window margin (at least 2048 tokens).
	ReservedTokens int
	// KeepRecentTokens is the estimated-token budget of the verbatim tail kept
	// after compaction (default 20,000).
	KeepRecentTokens int
	// Model optionally routes the handoff summary to a separate model. Empty
	// keeps the active session model.
	Model string
}

// NormalizeCompactionOptions applies defaults and clamps out-of-range values.
func NormalizeCompactionOptions(in CompactionOptions) CompactionOptions {
	if in.TriggerRatio <= 0 {
		in.TriggerRatio = DefaultCompactionTriggerRatio
	}
	if in.TriggerRatio < 0.5 {
		in.TriggerRatio = 0.5
	}
	if in.TriggerRatio > 0.99 {
		in.TriggerRatio = 0.99
	}
	if in.KeepRecentTokens <= 0 {
		in.KeepRecentTokens = DefaultCompactionKeepRecentTokens
	}
	if in.KeepRecentTokens > 2000000 {
		in.KeepRecentTokens = 2000000
	}
	if in.ReservedTokens < 0 {
		in.ReservedTokens = 0
	}
	in.Model = strings.TrimSpace(in.Model)
	return in
}

// EffectiveReservedTokens returns the configured response headroom, or a 2%
// window margin (at least 2048 tokens) when the option is unset.
func (o CompactionOptions) EffectiveReservedTokens(contextLength int) int {
	if o.ReservedTokens > 0 {
		return o.ReservedTokens
	}
	if contextLength <= 0 {
		contextLength = 128000
	}
	reserved := contextLength / 50
	if reserved < 2048 {
		reserved = 2048
	}
	return reserved
}

// Web search backends supported by the web_search tool. Auto keeps the
// zero-config behavior: only DuckDuckGo, plus any backend credentials present.
const (
	WebSearchAuto       = "auto"
	WebSearchSearXNG    = "searxng"
	WebSearchTavily     = "tavily"
	WebSearchBrave      = "brave"
	WebSearchBing       = "bing"
	WebSearchDuckDuckGo = "duckduckgo"
)

// WebSearchBackends lists the values accepted by webSearchBackend.
var WebSearchBackends = []string{
	WebSearchAuto,
	WebSearchSearXNG,
	WebSearchTavily,
	WebSearchBrave,
	WebSearchBing,
	WebSearchDuckDuckGo,
}

// Memory extraction modes. autoMemory remains the master on/off switch;
// memoryExtraction chooses how memories are extracted when it is on.
const (
	MemoryExtractionLLM       = "llm"
	MemoryExtractionHeuristic = "heuristic"
	MemoryExtractionOff       = "off"
)

// NormalizeMemoryExtraction returns a canonical extraction mode, or "" when the
// value is not recognized.
func NormalizeMemoryExtraction(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case MemoryExtractionLLM, "structured", "json":
		return MemoryExtractionLLM
	case MemoryExtractionHeuristic, "keywords", "rules":
		return MemoryExtractionHeuristic
	case MemoryExtractionOff, "none", "disabled", "false":
		return MemoryExtractionOff
	default:
		return ""
	}
}

// NormalizeWebSearchBackend returns a canonical backend name, or "" when the
// value is not recognized. Empty input means auto.
func NormalizeWebSearchBackend(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", WebSearchAuto:
		return WebSearchAuto
	case "searx", WebSearchSearXNG:
		return WebSearchSearXNG
	case WebSearchTavily:
		return WebSearchTavily
	case WebSearchBrave:
		return WebSearchBrave
	case WebSearchBing:
		return WebSearchBing
	case "ddg", WebSearchDuckDuckGo:
		return WebSearchDuckDuckGo
	default:
		return ""
	}
}

// WebSearchOptions is the resolved web_search configuration. Every field is
// optional; an empty options value keeps the DuckDuckGo-only fallback.
type WebSearchOptions struct {
	// Backend is the preferred backend (auto when unset).
	Backend       string
	SearXNGURL    string
	SearXNGAPIKey string
	// SearXNGAllowPrivate permits the exact scheme+host+port of SearXNGURL to
	// resolve to a private or loopback address. Other backends, redirects and
	// result URLs are still fully checked.
	SearXNGAllowPrivate bool
	TavilyAPIKey        string
	BraveAPIKey         string
	BingAPIKey          string
}

// SkillSettings is the resolved Agent Skills add-on configuration.
type SkillSettings struct {
	// ExtraDirs are absolute skill roots from extra_skill_dirs plus
	// FORGE_EXTRA_SKILL_DIRS, in declaration order.
	ExtraDirs []string
	// Disabled are lower-case skill names hidden after all roots merge.
	Disabled []string
}

// ResolveSkillSettings reads extra_skill_dirs / disabled_skills from config.json
// and the environment. Relative extra directories resolve against cwd.
func ResolveSkillSettings(cwd, dataDir string) SkillSettings {
	fc := readFileConfig(dataDir)
	extra := append([]string{}, fc.ExtraSkillDirs...)
	if env := strings.TrimSpace(os.Getenv("FORGE_EXTRA_SKILL_DIRS")); env != "" {
		extra = append(extra, filepath.SplitList(env)...)
	}
	disabled := append([]string{}, fc.DisabledSkills...)
	if env := strings.TrimSpace(os.Getenv("FORGE_DISABLED_SKILLS")); env != "" {
		disabled = append(disabled, strings.FieldsFunc(env, func(r rune) bool {
			return r == ',' || r == ';'
		})...)
	}
	return SkillSettings{
		ExtraDirs: ExpandSkillDirs(cwd, extra),
		Disabled:  normalizeSkillNames(disabled),
	}
}

// ExpandSkillDirs expands "~" and environment variables, resolves relative
// paths against cwd, and removes duplicates while preserving order.
func ExpandSkillDirs(cwd string, raw []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		p := strings.TrimSpace(os.ExpandEnv(entry))
		if p == "" {
			continue
		}
		if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				rel := strings.TrimLeft(strings.TrimPrefix(p, "~"), `/\`)
				p = filepath.Join(home, rel)
			}
		}
		if !filepath.IsAbs(p) && cwd != "" {
			p = filepath.Join(cwd, p)
		}
		p = filepath.Clean(p)
		key := strings.ToLower(p)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, p)
	}
	return out
}

func normalizeSkillNames(raw []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, name := range raw {
		n := strings.ToLower(strings.TrimSpace(name))
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

// WebSearchOptionsFromConfig extracts the already-resolved web_search settings
// from a loaded Config, so tools do not re-read config.json at call time.
func WebSearchOptionsFromConfig(cfg Config) WebSearchOptions {
	backend := NormalizeWebSearchBackend(cfg.WebSearchBackend)
	if backend == "" {
		backend = WebSearchAuto
	}
	return WebSearchOptions{
		Backend:             backend,
		SearXNGURL:          strings.TrimSpace(cfg.SearXNGURL),
		SearXNGAPIKey:       cfg.SearXNGAPIKey,
		SearXNGAllowPrivate: cfg.SearXNGAllowPrivate,
		TavilyAPIKey:        cfg.TavilyAPIKey,
		BraveAPIKey:         cfg.BraveAPIKey,
		BingAPIKey:          cfg.BingAPIKey,
	}
}

type Preset struct {
	BaseURL string
	Model   string
	KeyEnv  string
}

var Presets = map[string]Preset{
	"openai":       {BaseURL: "https://api.openai.com/v1", Model: "gpt-4o-mini", KeyEnv: "OPENAI_API_KEY"},
	"anthropic":    {BaseURL: "https://api.anthropic.com", Model: "claude-sonnet-4-5", KeyEnv: "ANTHROPIC_API_KEY"},
	"gemini":       {BaseURL: "https://generativelanguage.googleapis.com/v1beta", Model: "gemini-2.5-pro", KeyEnv: "GEMINI_API_KEY"},
	"deepseek":     {BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-chat", KeyEnv: "DEEPSEEK_API_KEY"},
	"qwen":         {BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", Model: "qwen-plus", KeyEnv: "DASHSCOPE_API_KEY"},
	"glm":          {BaseURL: "https://open.bigmodel.cn/api/paas/v4", Model: "glm-4", KeyEnv: "ZHIPU_API_KEY"},
	"ollama":       {BaseURL: "http://localhost:11434", Model: "qwen2.5-coder:7b", KeyEnv: ""},
	"mistral":      {BaseURL: "https://api.mistral.ai/v1", Model: "mistral-large-latest", KeyEnv: "MISTRAL_API_KEY"},
	"cohere":       {BaseURL: "https://api.cohere.ai/v2", Model: "command-r-plus", KeyEnv: "COHERE_API_KEY"},
	"openrouter":   {BaseURL: "https://openrouter.ai/api/v1", Model: "anthropic/claude-sonnet-4", KeyEnv: "OPENROUTER_API_KEY"},
	"siliconflow":  {BaseURL: "https://api.siliconflow.cn/v1", Model: "deepseek-ai/DeepSeek-V3", KeyEnv: "SILICONFLOW_API_KEY"},
	"azure":        {BaseURL: "", Model: "", KeyEnv: "AZURE_OPENAI_API_KEY"},
	"azure-openai": {BaseURL: "", Model: "", KeyEnv: "AZURE_OPENAI_API_KEY"},
	"vertex":       {BaseURL: "", Model: "gemini-2.5-pro", KeyEnv: "GOOGLE_API_KEY"},
	"bedrock":      {BaseURL: "", Model: "anthropic.claude-3-5-sonnet-20241022-v2:0", KeyEnv: ""},
	"demo":         {BaseURL: "", Model: "synth-demo", KeyEnv: ""},
	"mock":         {BaseURL: "", Model: "synth-demo", KeyEnv: ""},
}

type Config struct {
	Provider      string `json:"provider"`
	BaseURL       string `json:"baseURL"`
	APIKey        string `json:"-"`
	Model         string `json:"model"`
	ContextLength int    `json:"contextLength"`
	// Compaction tunes automatic context compaction (trigger ratio, reserved
	// response headroom, verbatim tail budget, optional summary model).
	Compaction     CompactionOptions `json:"compaction"`
	ThinkingEffort ThinkingEffort    `json:"thinkingEffort"`
	MaxTurns       int               `json:"maxTurns"`
	MaxTokens      int               `json:"maxTokens,omitempty"`
	Temperature    float64           `json:"temperature"`
	Mode           Mode              `json:"mode"`
	Approval       ApprovalMode      `json:"approval"`
	Cwd            string            `json:"-"`
	DataDir        string            `json:"-"`
	Sandbox        bool              `json:"sandbox"`
	SandboxNetwork bool              `json:"sandboxNetwork"`
	ComputerUse    bool              `json:"computerUse"`
	// BrowserUse enables the headless-Chrome browser_* tools (opt-in).
	BrowserUse         bool   `json:"browserUse"`
	ComputerUseScope   string `json:"computerUseScope"`
	ComputerUseConfirm string `json:"computerUseConfirm"`
	MemoryPath         string `json:"memoryPath,omitempty"`
	// AutoMemory is the master switch for automatic memory extraction and
	// recall. When true, MemoryExtraction selects the extraction mechanism.
	AutoMemory bool `json:"autoMemory"`
	// MemoryExtraction selects how memories are extracted after a turn:
	// "llm" (default, structured JSON), "heuristic" (keyword fallback), or
	// "off". Empty behaves as "llm"; AutoMemory=false always disables it.
	MemoryExtraction string `json:"memoryExtraction,omitempty"`
	// DeferTools advertises only core tools plus discovered optional tools,
	// keeping large tool families out of every request's schema.
	DeferTools bool `json:"deferTools"`
	// RunCode enables the run_code tool (programmatic multi-step execution).
	RunCode bool `json:"runCode"`
	// ShellTimeout is the default foreground `bash` deadline in seconds
	// (1-600). A per-call timeout argument still overrides it.
	ShellTimeout int `json:"shellTimeout,omitempty"`
	// CronMaxTasks caps session-scheduled cron tasks (hard cap 50).
	CronMaxTasks int `json:"cronMaxTasks,omitempty"`
	// CronTTLDays expires scheduled cron tasks after N days (default 7).
	CronTTLDays int `json:"cronTTLDays,omitempty"`
	// WebSearchBackend pins the preferred web_search backend (auto/searxng/
	// tavily/brave/bing/duckduckgo). Empty and "auto" behave the same.
	WebSearchBackend string `json:"webSearchBackend,omitempty"`
	// SearXNGURL is the base URL of a SearXNG instance, e.g.
	// https://searxng.example.com.
	SearXNGURL string `json:"searxngURL,omitempty"`
	// SearXNGAllowPrivate permits SearXNGURL to resolve to a private or
	// loopback address (self-hosted instances). It does not relax checks for
	// any other request or redirect.
	SearXNGAllowPrivate bool `json:"searxngAllowPrivate,omitempty"`
	// Search API credentials are resolved from the environment or config.json
	// but never written back by Forge.
	SearXNGAPIKey string `json:"-"`
	TavilyAPIKey  string `json:"-"`
	BraveAPIKey   string `json:"-"`
	BingAPIKey    string `json:"-"`
	// GoalContinuations is how many times a goal-checked turn may auto-continue
	// when the independent evaluator says the goal is not met (0 disables).
	GoalContinuations int `json:"goalContinuations,omitempty"`
	// Theme selects the terminal presentation: "mono" strips colors, otherwise
	// the automatic detection is used.
	Theme string `json:"theme,omitempty"`
	// StatuslineCompact hides cost and thinking detail in the status bar.
	StatuslineCompact bool   `json:"statuslineCompact,omitempty"`
	SystemPromptExtra string `json:"systemPrompt,omitempty"`
	// ExtraSkillDirs adds Agent Skill roots on top of ~/.agents/skills, the
	// git-root .agents/skills chain, and the project .forge/skills library.
	ExtraSkillDirs []string `json:"extra_skill_dirs,omitempty"`
	// DisabledSkills hides skills by name after every root is merged.
	DisabledSkills []string `json:"disabled_skills,omitempty"`
	// MCPLazySchemas advertises compact MCP tool schemas and exposes the full
	// input schema on demand (default true).
	MCPLazySchemas bool   `json:"mcpLazySchemas,omitempty"`
	ResumeSession  string `json:"-"`
	// PromptSurface selects the surface prompt pack: tui (default), acp, agui.
	PromptSurface string `json:"-"`
	// PromptAgent selects the agent prompt pack: default, explore, worker, verifier.
	PromptAgent string `json:"-"`
	// Managed is the system-level managed policy loaded from the fixed OS
	// policy root. It is nil when no managed policy is installed. Runtime
	// layers must treat it as read-only.
	Managed *ManagedPolicy `json:"-"`
	// ManagedViolation records why a managed policy rejected the selected
	// provider/model. Non-empty forces the most restrictive approval mode and
	// drops the model so a denied model can never be used.
	ManagedViolation string `json:"-"`
}

type Overrides struct {
	Provider           string
	BaseURL            string
	Model              string
	APIKey             string
	ContextLength      int
	ThinkingEffort     ThinkingEffort
	MaxTurns           int
	MaxTokens          int
	Mode               Mode
	Approval           ApprovalMode
	Cwd                string
	DataDir            string
	MemoryPath         string
	Yes                bool
	ComputerUse        bool
	BrowserUse         bool
	ComputerUseScope   string
	ComputerUseConfirm string
	ResumeSession      string
	PromptAgent        string
	DeferTools         bool
	RunCode            bool
	GoalContinuations  int
	Theme              string
	StatuslineCompact  bool
	ExtraSkillDirs     []string
	DisabledSkills     []string
}

type fileConfig struct {
	Provider            string          `json:"provider"`
	BaseURL             string          `json:"baseURL"`
	Model               string          `json:"model"`
	ContextLength       int             `json:"contextLength,omitempty"`
	Compaction          *compactionFile `json:"compaction,omitempty"`
	ThinkingEffort      ThinkingEffort  `json:"thinkingEffort,omitempty"`
	MaxTurns            int             `json:"maxTurns"`
	MaxTokens           int             `json:"maxTokens"`
	Temperature         *float64        `json:"temperature"`
	Mode                Mode            `json:"mode"`
	Approval            ApprovalMode    `json:"approval"`
	Sandbox             *bool           `json:"sandbox"`
	SandboxNetwork      *bool           `json:"sandboxNetwork"`
	ComputerUse         *bool           `json:"computerUse,omitempty"`
	BrowserUse          *bool           `json:"browserUse,omitempty"`
	ComputerUseScope    string          `json:"computerUseScope,omitempty"`
	ComputerUseConfirm  string          `json:"computerUseConfirm,omitempty"`
	MemoryPath          string          `json:"memoryPath"`
	AutoMemory          *bool           `json:"autoMemory,omitempty"`
	MemoryExtraction    string          `json:"memoryExtraction,omitempty"`
	DeferTools          bool            `json:"deferTools,omitempty"`
	RunCode             bool            `json:"runCode,omitempty"`
	ShellTimeout        int             `json:"shellTimeout,omitempty"`
	CronMaxTasks        int             `json:"cronMaxTasks,omitempty"`
	CronTTLDays         int             `json:"cronTTLDays,omitempty"`
	WebSearchBackend    string          `json:"webSearchBackend,omitempty"`
	SearXNGURL          string          `json:"searxngURL,omitempty"`
	SearXNGAllowPrivate bool            `json:"searxngAllowPrivate,omitempty"`
	SearXNGAPIKey       string          `json:"searxngAPIKey,omitempty"`
	TavilyAPIKey        string          `json:"tavilyAPIKey,omitempty"`
	GoalContinuations   int             `json:"goalContinuations,omitempty"`
	Theme               string          `json:"theme,omitempty"`
	StatuslineCompact   bool            `json:"statuslineCompact,omitempty"`
	Agent               string          `json:"agent,omitempty"`
	SystemPrompt        string          `json:"systemPrompt"`
	ExtraSkillDirs      []string        `json:"extra_skill_dirs,omitempty"`
	DisabledSkills      []string        `json:"disabled_skills,omitempty"`
	MCPLazySchemas      *bool           `json:"mcpLazySchemas,omitempty"`
}

type credentialsFile struct {
	Keys map[string]string `json:"keys"`
}

// compactionFile is the on-disk shape of the nested `compaction` block.
// Pointer fields keep "unset" distinguishable from explicit zero.
type compactionFile struct {
	TriggerRatio     *float64 `json:"triggerRatio,omitempty"`
	ReservedTokens   int      `json:"reservedTokens,omitempty"`
	KeepRecentTokens int      `json:"keepRecentTokens,omitempty"`
	Model            string   `json:"model,omitempty"`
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

// DefaultDataDir returns FORGE_HOME, or ~/.forge when it is unset.
func DefaultDataDir() string {
	home, _ := os.UserHomeDir()
	return firstNonEmpty(os.Getenv("FORGE_HOME"), filepath.Join(home, ".forge"))
}

// ResolveWebSearchOptions reads web_search settings from the config file in
// dataDir (DefaultDataDir when empty) and the process environment. Environment
// variables win over config.json.
func ResolveWebSearchOptions(dataDir string) WebSearchOptions {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = DefaultDataDir()
	}
	return webSearchOptionsFrom(readFileConfig(dataDir))
}

func webSearchOptionsFrom(fc fileConfig) WebSearchOptions {
	backend := NormalizeWebSearchBackend(firstNonEmpty(os.Getenv("FORGE_WEB_SEARCH_BACKEND"), fc.WebSearchBackend))
	if backend == "" {
		backend = WebSearchAuto
	}
	allowPrivate := fc.SearXNGAllowPrivate
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_SEARXNG_ALLOW_PRIVATE"))) {
	case "1", "on", "true", "yes":
		allowPrivate = true
	case "0", "off", "false", "no":
		allowPrivate = false
	}
	return WebSearchOptions{
		Backend:             backend,
		SearXNGURL:          firstNonEmpty(os.Getenv("SEARXNG_URL"), fc.SearXNGURL),
		SearXNGAPIKey:       firstNonEmpty(os.Getenv("SEARXNG_API_KEY"), fc.SearXNGAPIKey),
		SearXNGAllowPrivate: allowPrivate,
		TavilyAPIKey:        firstNonEmpty(os.Getenv("TAVILY_API_KEY"), fc.TavilyAPIKey),
		BraveAPIKey:         strings.TrimSpace(os.Getenv("BRAVE_API_KEY")),
		BingAPIKey:          strings.TrimSpace(os.Getenv("BING_API_KEY")),
	}
}

// Computer-use scope controls which desktop tools are registered:
// capture (screenshot/monitors/windows), control (+ mouse), or full (+ keyboard).
const (
	ComputerScopeCapture = "capture"
	ComputerScopeControl = "control"
	ComputerScopeFull    = "full"

	ComputerConfirmSession = "session"
	ComputerConfirmAlways  = "always"
)

// NormalizeComputerScope returns a valid scope, defaulting to full.
func NormalizeComputerScope(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case ComputerScopeCapture:
		return ComputerScopeCapture
	case ComputerScopeControl:
		return ComputerScopeControl
	case ComputerScopeFull, "":
		return ComputerScopeFull
	default:
		return ""
	}
}

// NormalizeComputerConfirm returns a valid confirmation mode, defaulting to session.
func NormalizeComputerConfirm(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case ComputerConfirmAlways:
		return ComputerConfirmAlways
	case ComputerConfirmSession, "":
		return ComputerConfirmSession
	default:
		return ""
	}
}

func Load(ov Overrides) Config {
	dataDir := firstNonEmpty(ov.DataDir, DefaultDataDir())

	cwd := ov.Cwd
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}

	fc := readFileConfig(dataDir)
	webSearch := webSearchOptionsFrom(fc)
	skillSettings := ResolveSkillSettings(cwd, dataDir)
	if len(ov.ExtraSkillDirs) > 0 {
		skillSettings.ExtraDirs = ExpandSkillDirs(cwd, ov.ExtraSkillDirs)
	}
	if len(ov.DisabledSkills) > 0 {
		skillSettings.Disabled = normalizeSkillNames(ov.DisabledSkills)
	}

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
	if v := os.Getenv("FORGE_MAX_TURNS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			maxTurns = n
		}
	}
	if ov.MaxTurns > 0 {
		maxTurns = ov.MaxTurns
	}
	if maxTurns < 1 {
		maxTurns = 1
	}
	if maxTurns > 500 {
		maxTurns = 500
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
	agent := NormalizeAgentPreset(firstNonEmpty(ov.PromptAgent, fc.Agent, AgentDefault))
	if agent == "" {
		agent = AgentDefault
	}
	if agent == AgentExplore {
		// The explore preset is read-only by contract; enforce it even when
		// the saved config says build.
		mode = ModePlan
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

	computerUse := false
	if fc.ComputerUse != nil {
		computerUse = *fc.ComputerUse
	}
	if ov.ComputerUse {
		computerUse = true
	}
	browserUse := false
	if fc.BrowserUse != nil {
		browserUse = *fc.BrowserUse
	}
	if ov.BrowserUse {
		browserUse = true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_BROWSER"))) {
	case "1", "on", "true", "yes":
		browserUse = true
	case "0", "off", "false", "no":
		browserUse = false
	}
	computerScope := NormalizeComputerScope(fc.ComputerUseScope)
	if computerScope == "" {
		computerScope = ComputerScopeFull
	}
	if ov.ComputerUseScope != "" {
		if v := NormalizeComputerScope(ov.ComputerUseScope); v != "" {
			computerScope = v
		}
	}
	computerConfirm := NormalizeComputerConfirm(fc.ComputerUseConfirm)
	if computerConfirm == "" {
		computerConfirm = ComputerConfirmSession
	}
	if ov.ComputerUseConfirm != "" {
		if v := NormalizeComputerConfirm(ov.ComputerUseConfirm); v != "" {
			computerConfirm = v
		}
	}

	memPath := firstNonEmpty(ov.MemoryPath, fc.MemoryPath, filepath.Join(dataDir, "memory.db"))

	autoMemory := true
	if fc.AutoMemory != nil {
		autoMemory = *fc.AutoMemory
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_AUTO_MEMORY"))) {
	case "0", "off", "false", "no":
		autoMemory = false
	case "1", "on", "true", "yes":
		autoMemory = true
	}

	memoryExtraction := NormalizeMemoryExtraction(fc.MemoryExtraction)
	if v := os.Getenv("FORGE_MEMORY_EXTRACTION"); v != "" {
		if n := NormalizeMemoryExtraction(v); n != "" {
			memoryExtraction = n
		}
	}
	if memoryExtraction == "" {
		memoryExtraction = MemoryExtractionLLM
	}
	// autoMemory stays the master switch so /memory auto off keeps working.
	if !autoMemory {
		memoryExtraction = MemoryExtractionOff
	}

	deferTools := fc.DeferTools
	if ov.DeferTools {
		deferTools = true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_DEFER_TOOLS"))) {
	case "1", "on", "true", "yes":
		deferTools = true
	}
	runCode := fc.RunCode
	if ov.RunCode {
		runCode = true
	}
	mcpLazySchemas := true
	if fc.MCPLazySchemas != nil {
		mcpLazySchemas = *fc.MCPLazySchemas
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_MCP_LAZY"))) {
	case "0", "off", "false", "no":
		mcpLazySchemas = false
	case "1", "on", "true", "yes":
		mcpLazySchemas = true
	}
	goalContinuations := fc.GoalContinuations
	if ov.GoalContinuations > 0 {
		goalContinuations = ov.GoalContinuations
	}
	if v := strings.TrimSpace(os.Getenv("FORGE_GOAL_CONTINUATIONS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			goalContinuations = n
		}
	}
	if goalContinuations < 0 {
		goalContinuations = 0
	} else if goalContinuations > 5 {
		goalContinuations = 5
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_RUN_CODE"))) {
	case "1", "on", "true", "yes":
		runCode = true
	}

	shellTimeout := NormalizeShellTimeout(fc.ShellTimeout)
	if v := strings.TrimSpace(os.Getenv("FORGE_SHELL_TIMEOUT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			shellTimeout = NormalizeShellTimeout(n)
		}
	}
	cronMaxTasks := NormalizeCronMaxTasks(fc.CronMaxTasks)
	if v := strings.TrimSpace(os.Getenv("FORGE_CRON_MAX_TASKS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cronMaxTasks = NormalizeCronMaxTasks(n)
		}
	}
	cronTTLDays := NormalizeCronTTLDays(fc.CronTTLDays)
	if v := strings.TrimSpace(os.Getenv("FORGE_CRON_TTL_DAYS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cronTTLDays = NormalizeCronTTLDays(n)
		}
	}

	compaction := CompactionOptions{}
	if fc.Compaction != nil {
		if fc.Compaction.TriggerRatio != nil {
			compaction.TriggerRatio = *fc.Compaction.TriggerRatio
		}
		compaction.ReservedTokens = fc.Compaction.ReservedTokens
		compaction.KeepRecentTokens = fc.Compaction.KeepRecentTokens
		compaction.Model = fc.Compaction.Model
	}
	if v := strings.TrimSpace(os.Getenv("FORGE_COMPACTION_TRIGGER_RATIO")); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 && f < 1 {
			compaction.TriggerRatio = f
		}
	}
	if v := strings.TrimSpace(os.Getenv("FORGE_COMPACTION_RESERVED_TOKENS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			compaction.ReservedTokens = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("FORGE_COMPACTION_KEEP_RECENT_TOKENS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			compaction.KeepRecentTokens = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("FORGE_COMPACTION_MODEL")); v != "" {
		compaction.Model = v
	}
	compaction = NormalizeCompactionOptions(compaction)

	// System-level managed policy is applied last: neither config.json, nor
	// environment variables, nor CLI overrides may loosen it.
	managed := LoadManagedPolicy()
	managedViolation := ""
	if managed != nil && (managed.Present || managed.FailClosed) {
		approval = StricterApproval(approval, managed.ApprovalFloor)
		if managed.ForceSandbox {
			sandbox = true
		}
		if !managed.ModelAllowed(model) {
			managedViolation = fmt.Sprintf("managed policy 禁止使用模型 %q", model)
			// Fail closed: never hand a policy-denied model to the provider.
			model = ""
			approval = ApprovalAll
			sandbox = true
		}
		if managed.FailClosed {
			approval = ApprovalAll
			sandbox = true
		}
	}

	return Config{
		Provider:            provider,
		BaseURL:             baseURL,
		APIKey:              apiKey,
		Model:               model,
		ContextLength:       contextLength,
		Compaction:          compaction,
		ThinkingEffort:      thinking,
		MaxTurns:            maxTurns,
		MaxTokens:           maxTokens,
		Temperature:         temp,
		Mode:                mode,
		Approval:            approval,
		Cwd:                 cwd,
		DataDir:             dataDir,
		Sandbox:             sandbox,
		SandboxNetwork:      sandboxNet,
		ComputerUse:         computerUse,
		BrowserUse:          browserUse,
		ComputerUseScope:    computerScope,
		ComputerUseConfirm:  computerConfirm,
		MemoryPath:          memPath,
		AutoMemory:          autoMemory,
		MemoryExtraction:    memoryExtraction,
		DeferTools:          deferTools,
		RunCode:             runCode,
		ShellTimeout:        shellTimeout,
		CronMaxTasks:        cronMaxTasks,
		CronTTLDays:         cronTTLDays,
		WebSearchBackend:    webSearch.Backend,
		SearXNGURL:          webSearch.SearXNGURL,
		SearXNGAllowPrivate: webSearch.SearXNGAllowPrivate,
		SearXNGAPIKey:       webSearch.SearXNGAPIKey,
		TavilyAPIKey:        webSearch.TavilyAPIKey,
		BraveAPIKey:         webSearch.BraveAPIKey,
		BingAPIKey:          webSearch.BingAPIKey,
		GoalContinuations:   goalContinuations,
		Theme:               fc.Theme,
		StatuslineCompact:   fc.StatuslineCompact,
		SystemPromptExtra:   fc.SystemPrompt,
		ExtraSkillDirs:      skillSettings.ExtraDirs,
		DisabledSkills:      skillSettings.Disabled,
		MCPLazySchemas:      mcpLazySchemas,
		PromptAgent:         agent,
		ResumeSession:       ov.ResumeSession,
		Managed:             managed,
		ManagedViolation:    managedViolation,
	}
}

// NormalizeShellTimeout clamps the default foreground bash deadline to 1-600s.
func NormalizeShellTimeout(sec int) int {
	if sec <= 0 {
		return 120
	}
	if sec > 600 {
		return 600
	}
	return sec
}

// NormalizeCronMaxTasks clamps the per-session scheduled task cap to 1-50.
func NormalizeCronMaxTasks(n int) int {
	if n <= 0 {
		return 50
	}
	if n > 50 {
		return 50
	}
	return n
}

// NormalizeCronTTLDays clamps scheduled task expiry to 1-90 days.
func NormalizeCronTTLDays(days int) int {
	if days <= 0 {
		return 7
	}
	if days > 90 {
		return 90
	}
	return days
}

// MemoryExtractionMode is the effective extraction mechanism for this config.
// It returns "off" whenever AutoMemory is disabled, so the legacy switch keeps
// overriding the newer mode field.
func (c Config) MemoryExtractionMode() string {
	if !c.AutoMemory {
		return MemoryExtractionOff
	}
	if m := NormalizeMemoryExtraction(c.MemoryExtraction); m != "" {
		return m
	}
	return MemoryExtractionLLM
}

// SaveNonSensitive persists non-secret configuration fields to <dataDir>/config.json.
func SaveNonSensitive(cfg Config) error {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}
	// Search keys may live in config.json. Values already in the file are
	// carried over verbatim; environment-derived keys are never written.
	existing := readFileConfig(cfg.DataDir)
	searchBackend := NormalizeWebSearchBackend(cfg.WebSearchBackend)
	if searchBackend == WebSearchAuto {
		searchBackend = ""
	}
	compaction := NormalizeCompactionOptions(cfg.Compaction)
	triggerRatio := compaction.TriggerRatio
	fc := fileConfig{
		Provider:            cfg.Provider,
		BaseURL:             cfg.BaseURL,
		Model:               cfg.Model,
		ContextLength:       cfg.ContextLength,
		Compaction:          &compactionFile{TriggerRatio: &triggerRatio, ReservedTokens: compaction.ReservedTokens, KeepRecentTokens: compaction.KeepRecentTokens, Model: compaction.Model},
		ThinkingEffort:      cfg.ThinkingEffort,
		MaxTurns:            cfg.MaxTurns,
		MaxTokens:           cfg.MaxTokens,
		Temperature:         &cfg.Temperature,
		Mode:                cfg.Mode,
		Approval:            cfg.Approval,
		Sandbox:             &cfg.Sandbox,
		SandboxNetwork:      &cfg.SandboxNetwork,
		ComputerUse:         &cfg.ComputerUse,
		BrowserUse:          &cfg.BrowserUse,
		ComputerUseScope:    cfg.ComputerUseScope,
		ComputerUseConfirm:  cfg.ComputerUseConfirm,
		MemoryPath:          cfg.MemoryPath,
		AutoMemory:          &cfg.AutoMemory,
		MemoryExtraction:    cfg.MemoryExtraction,
		DeferTools:          cfg.DeferTools,
		RunCode:             cfg.RunCode,
		ShellTimeout:        cfg.ShellTimeout,
		CronMaxTasks:        cfg.CronMaxTasks,
		CronTTLDays:         cfg.CronTTLDays,
		WebSearchBackend:    searchBackend,
		SearXNGURL:          cfg.SearXNGURL,
		SearXNGAllowPrivate: cfg.SearXNGAllowPrivate,
		SearXNGAPIKey:       existing.SearXNGAPIKey,
		TavilyAPIKey:        existing.TavilyAPIKey,
		GoalContinuations:   cfg.GoalContinuations,
		Agent:               cfg.PromptAgent,
		SystemPrompt:        cfg.SystemPromptExtra,
		ExtraSkillDirs:      cfg.ExtraSkillDirs,
		DisabledSkills:      cfg.DisabledSkills,
		MCPLazySchemas:      &cfg.MCPLazySchemas,
	}
	raw, err := json.MarshalIndent(fc, "", "  ")
	if err != nil {
		return err
	}
	target := filepath.Join(cfg.DataDir, "config.json")
	return os.WriteFile(target, append(raw, '\n'), 0o600)
}

type providerFactory func(synth.Config) (synth.Provider, error)

// providerFactories is the single place that maps a provider name to its
// constructor. OpenAI-compatible providers (including openrouter and
// siliconflow) share the OpenAI constructor; unknown names also fall back to
// it so a custom endpoint only needs a --base-url and a model name.
var providerFactories = map[string]providerFactory{
	"ollama": func(c synth.Config) (synth.Provider, error) {
		return synth.NewOllamaProvider(c)
	},
	"anthropic":    newAnthropicProvider,
	"azure":        newAzureProvider,
	"vertex":       newVertexProvider,
	"bedrock":      newBedrockProvider,
	"azure-openai": newAzureProvider,
	"gemini": func(c synth.Config) (synth.Provider, error) {
		return synth.NewGeminiProvider(c)
	},
	"deepseek": func(c synth.Config) (synth.Provider, error) {
		return synth.NewDeepSeekProvider(c)
	},
	"qwen": func(c synth.Config) (synth.Provider, error) {
		return synth.NewQwenProvider(c)
	},
	"glm": func(c synth.Config) (synth.Provider, error) {
		return synth.NewGLMProvider(c)
	},
	"mistral": func(c synth.Config) (synth.Provider, error) {
		return synth.NewMistralProvider(c)
	},
	"cohere": func(c synth.Config) (synth.Provider, error) {
		return synth.NewCohereProvider(c)
	},
	"openai": func(c synth.Config) (synth.Provider, error) {
		return synth.NewOpenAIProvider(c)
	},
	"openrouter": func(c synth.Config) (synth.Provider, error) {
		return synth.NewOpenAIProvider(c)
	},
	"siliconflow": func(c synth.Config) (synth.Provider, error) {
		return synth.NewOpenAIProvider(c)
	},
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

	if cfg.Provider == "" {
		cfg.Provider = "openai"
	}
	if cfg.Provider == "demo" || cfg.Provider == "mock" {
		return synth.NewDemoProvider(), nil
	}
	factory := providerFactories[cfg.Provider]
	if factory == nil {
		// Unknown custom provider names are OpenAI-compatible endpoints.
		factory = func(c synth.Config) (synth.Provider, error) {
			return synth.NewOpenAIProvider(c)
		}
	}
	p, err := factory(llmCfg)
	if err != nil {
		return nil, err
	}
	direct, hasCacheStats := p.(CacheStatsProvider)
	if rp, rerr := synth.NewResilientProvider(p, synth.DefaultResilientConfig()); rerr == nil {
		p = rp
	}
	if hasCacheStats {
		// Keep the original provider as the cache-stats source: the resilient
		// wrapper does not forward optional interfaces.
		p = &cacheAwareProvider{Provider: p, cache: direct}
	}
	// Single-request tool calls: stream with tool schemas and answer the
	// following CallTools from the captured result (see streamtools.go).
	return newToolStreamProvider(p, cfg), nil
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
	// A model explicitly catalogued without vision must not receive image
	// payloads; the engine falls back to text and warns instead.
	if !ModelSupports(cfg.Model, "vision") {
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

// ---- System-level managed policy ----
//
// Managed policy is loaded exclusively from a fixed, OS-specific root. It is
// deliberately not configurable through environment variables, config.json,
// CLI flags, or the working directory: those are exactly the layers an
// enterprise policy must be able to overrule.
//
//	Linux:   /etc/forge/
//	macOS:   /Library/Application Support/Forge/
//	Windows: %ProgramData%\Forge\
//
// Both policy.json and managed.json use the same schema and are merged when
// present. policy.json is the primary document; managed.json is intended for
// settings pinned by a separate administrator workflow. When both define
// whitelists, the intersection wins; deny lists are unioned.

const (
	managedPolicyFile  = "policy.json"
	managedPolicyFile2 = "managed.json"
)

// managedPolicyRootOverride is set only from tests in this package.
var managedPolicyRootOverride string

// managedProgramDataResolver resolves the machine-wide ProgramData known
// folder. It deliberately does not read the process environment: a caller that
// can set ProgramData could otherwise replace or hide enterprise policy.
// It is a variable so tests can exercise resolver failure and non-C: drives.
var managedProgramDataResolver = platformProgramDataDir

// ManagedToolList is a glob-based allow/deny list. A deny match always wins;
// a non-empty allow list restricts the subject to matching entries.
type ManagedToolList struct {
	Allow []string `json:"allow,omitempty"`
	Deny  []string `json:"deny,omitempty"`
}

// ManagedRule is an enterprise approval rule prepended to the local policy.
// Managed rules can never be forgotten or overridden by user configuration.
type ManagedRule struct {
	Tool    string `json:"tool"`
	Pattern string `json:"pattern"`
	Effect  string `json:"effect,omitempty"`
	Label   string `json:"label,omitempty"`
}

// ManagedHook is an enterprise hook. Managed hooks run before global/project
// hooks, are not subject to the project SHA-256 trust flow, and fail closed.
type ManagedHook struct {
	Matcher   string `json:"matcher,omitempty"`
	Command   string `json:"command"`
	TimeoutMs int    `json:"timeoutMs,omitempty"`
}

// ManagedPolicy is the resolved system-level policy. Present is false when no
// managed policy files exist. FailClosed is set when the policy root or files
// exist but cannot be trusted (bad permissions, symlink, invalid JSON);
// callers must then degrade to the most restrictive approval mode and keep the
// sandbox enforced.
type ManagedPolicy struct {
	Present       bool
	FailClosed    bool
	Root          string
	Sources       []string
	Errors        []string
	ApprovalFloor ApprovalMode
	ForceSandbox  bool
	Tools         ManagedToolList
	Models        ManagedToolList
	MCP           ManagedToolList
	Plugins       ManagedToolList
	Rules         []ManagedRule
	Hooks         map[string][]ManagedHook
}

type managedPolicyDocument struct {
	Version       int                      `json:"version,omitempty"`
	ApprovalFloor ApprovalMode             `json:"approvalFloor,omitempty"`
	ForceSandbox  *bool                    `json:"forceSandbox,omitempty"`
	Tools         *ManagedToolList         `json:"tools,omitempty"`
	Models        *ManagedToolList         `json:"models,omitempty"`
	MCP           *ManagedToolList         `json:"mcp,omitempty"`
	Plugins       *ManagedToolList         `json:"plugins,omitempty"`
	Rules         []ManagedRule            `json:"rules,omitempty"`
	Hooks         map[string][]ManagedHook `json:"hooks,omitempty"`
}

func approvalStrictness(m ApprovalMode) int {
	switch m {
	case ApprovalAll:
		return 2
	case ApprovalWrites:
		return 1
	case ApprovalNever:
		return 0
	default:
		return -1
	}
}

// StricterApproval returns the stricter of two approval modes. An unknown
// mode is ignored; when both are unknown it returns "".
func StricterApproval(a, b ApprovalMode) ApprovalMode {
	if approvalStrictness(a) < approvalStrictness(b) {
		return b
	}
	if approvalStrictness(a) < 0 {
		return ""
	}
	return a
}

// managedFixedRoot returns the OS-level policy root. Windows resolves
// ProgramData through the Known Folder API (never the environment); a failed
// or untrustworthy resolution is an error so the caller can fail closed.
func managedFixedRoot() (string, error) {
	switch runtime.GOOS {
	case "windows":
		base, err := managedProgramDataResolver()
		if err != nil {
			return "", fmt.Errorf("无法通过 Windows Known Folder 解析 ProgramData：%w", err)
		}
		base = strings.TrimSpace(base)
		if base == "" || !filepath.IsAbs(base) || filepath.VolumeName(base) == "" {
			return "", fmt.Errorf("Windows Known Folder 返回无效的 ProgramData 路径 %q", base)
		}
		base = filepath.Clean(base)
		// A machine-wide known folder must not live inside a user profile or
		// the workspace, regardless of what the resolver returned.
		for _, unsafe := range []string{userHomeDir(), currentWorkDir()} {
			if unsafe != "" && withinPath(unsafe, base) {
				return "", fmt.Errorf("ProgramData Known Folder 位于用户目录/工作区内：%s", base)
			}
		}
		return filepath.Join(base, "Forge"), nil
	case "darwin":
		return filepath.Join("/Library", "Application Support", "Forge"), nil
	default:
		return filepath.Join("/etc", "forge"), nil
	}
}

func userHomeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Clean(home)
}

func currentWorkDir() string {
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return filepath.Clean(cwd)
}

// withinPath reports whether child is equal to or below parent.
func withinPath(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel))
}

func failClosedManaged(root, reason string) *ManagedPolicy {
	return &ManagedPolicy{
		Present:       true,
		FailClosed:    true,
		Root:          root,
		Errors:        []string{reason},
		ApprovalFloor: ApprovalAll,
		ForceSandbox:  true,
	}
}

func managedRootSecure(root string, skipPlatform bool) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("managed policy root 不允许是符号链接：%s", root)
	}
	if !info.IsDir() {
		return fmt.Errorf("managed policy root 不是目录：%s", root)
	}
	if skipPlatform {
		return nil
	}
	return platformManagedRootSecure(root, info)
}

func managedFileSecure(path string, skipPlatform bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("managed policy 文件不允许是符号链接：%s", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("managed policy 文件不是普通文件：%s", path)
	}
	if skipPlatform {
		return nil
	}
	return platformManagedFileSecure(path, info)
}

// LoadManagedPolicy loads the fixed system policy root. A nil result means no
// managed policy is installed. Existence with any unreadable, malformed, or
// insecurely permissioned artifact returns a FailClosed policy instead of
// silently ignoring the failure.
func LoadManagedPolicy() *ManagedPolicy {
	root, err := managedFixedRoot()
	if err != nil {
		return failClosedManaged("", "无法确定安全的系统级 managed policy 路径："+err.Error())
	}
	override := managedPolicyRootOverride != ""
	if override {
		root = filepath.Clean(managedPolicyRootOverride)
		if !filepath.IsAbs(root) {
			return failClosedManaged(root, "managed policy 测试根不是绝对路径")
		}
	}
	if _, err := os.Lstat(root); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return failClosedManaged(root, "无法读取 managed policy 目录："+err.Error())
	}
	// Windows test roots live in user temp dirs whose ACL grants the current
	// user full control; the explicit platform check is exercised directly by
	// windows-specific tests. POSIX mode checks still run for test roots.
	skipPlatform := override && runtime.GOOS == "windows"
	if err := managedRootSecure(root, skipPlatform); err != nil {
		return failClosedManaged(root, err.Error())
	}

	out := &ManagedPolicy{Root: root, Hooks: map[string][]ManagedHook{}}
	allowLists := map[string]bool{}
	for _, name := range []string{managedPolicyFile, managedPolicyFile2} {
		path := filepath.Join(root, name)
		if _, err := os.Lstat(path); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return failClosedManaged(root, "无法读取 "+path+"："+err.Error())
		}
		if err := managedFileSecure(path, skipPlatform); err != nil {
			return failClosedManaged(root, err.Error())
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return failClosedManaged(root, "无法读取 "+path+"："+err.Error())
		}
		var pf managedPolicyDocument
		if err := json.Unmarshal(raw, &pf); err != nil {
			return failClosedManaged(root, name+" 不是合法 JSON："+err.Error())
		}
		if err := mergeManagedPolicy(out, pf, allowLists); err != nil {
			return failClosedManaged(root, name+"："+err.Error())
		}
		out.Present = true
		out.Sources = append(out.Sources, name)
	}
	if !out.Present {
		return nil
	}
	return out
}

func mergeManagedPolicy(dst *ManagedPolicy, src managedPolicyDocument, allowSeen map[string]bool) error {
	if src.ApprovalFloor != "" {
		if approvalStrictness(src.ApprovalFloor) < 0 {
			return fmt.Errorf("无效 approvalFloor %q", src.ApprovalFloor)
		}
		dst.ApprovalFloor = StricterApproval(dst.ApprovalFloor, src.ApprovalFloor)
	}
	if src.ForceSandbox != nil && *src.ForceSandbox {
		dst.ForceSandbox = true
	}
	for kind, list := range map[string]*ManagedToolList{
		"tools": src.Tools, "models": src.Models, "mcp": src.MCP, "plugins": src.Plugins,
	} {
		if list == nil {
			continue
		}
		for _, pat := range append(append([]string(nil), list.Allow...), list.Deny...) {
			if _, err := managedGlobToRegExp(pat); err != nil {
				return fmt.Errorf("%s 列表模式 %q 无效：%v", kind, pat, err)
			}
		}
	}
	mergeList := func(dstList *ManagedToolList, srcList *ManagedToolList, kind string) {
		if srcList == nil {
			return
		}
		combinedAllow := append([]string(nil), dstList.Allow...)
		if allowSeen[kind] {
			combinedAllow = intersectStrings(combinedAllow, srcList.Allow)
		} else if len(srcList.Allow) > 0 {
			combinedAllow = append([]string(nil), srcList.Allow...)
		}
		dstList.Allow = combinedAllow
		dstList.Deny = append(dstList.Deny, srcList.Deny...)
		allowSeen[kind] = true
	}
	mergeList(&dst.Tools, src.Tools, "tools")
	mergeList(&dst.Models, src.Models, "models")
	mergeList(&dst.MCP, src.MCP, "mcp")
	mergeList(&dst.Plugins, src.Plugins, "plugins")

	for _, r := range src.Rules {
		tool := strings.TrimSpace(r.Tool)
		pat := strings.TrimSpace(r.Pattern)
		if tool == "" || pat == "" {
			return fmt.Errorf("managed rule 缺少 tool/pattern")
		}
		effect := strings.ToLower(strings.TrimSpace(r.Effect))
		switch effect {
		case "", "allow", "ask", "deny":
		default:
			return fmt.Errorf("managed rule effect %q 无效", r.Effect)
		}
		if _, err := managedGlobToRegExp(pat); err != nil {
			return fmt.Errorf("managed rule pattern %q 无效：%v", pat, err)
		}
		r.Tool, r.Pattern, r.Effect = tool, pat, effect
		if r.Label == "" {
			r.Label = tool + ":" + pat
		}
		dst.Rules = append(dst.Rules, r)
	}
	for event, hooks := range src.Hooks {
		canonical, ok := normalizeManagedHookEvent(event)
		if !ok {
			return fmt.Errorf("未知 managed hook 事件 %q", event)
		}
		for _, h := range hooks {
			if strings.TrimSpace(h.Command) == "" {
				return fmt.Errorf("managed hook %s 缺少 command", canonical)
			}
			if h.Matcher != "" {
				if _, err := regexp.Compile(h.Matcher); err != nil {
					return fmt.Errorf("managed hook matcher %q 无效：%v", h.Matcher, err)
				}
			}
			if h.TimeoutMs < 0 || h.TimeoutMs > 60_000 {
				return fmt.Errorf("managed hook timeoutMs %d 超出范围", h.TimeoutMs)
			}
			dst.Hooks[canonical] = append(dst.Hooks[canonical], h)
		}
	}
	return nil
}

func normalizeManagedHookEvent(event string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(event)) {
	case "pretooluse":
		return "PreToolUse", true
	case "posttooluse":
		return "PostToolUse", true
	case "sessionstart":
		return "SessionStart", true
	case "userpromptsubmit":
		return "UserPromptSubmit", true
	case "stop":
		return "Stop", true
	case "notification":
		return "Notification", true
	default:
		return "", false
	}
}

func intersectStrings(a, b []string) []string {
	if len(b) == 0 {
		return append([]string(nil), a...)
	}
	if len(a) == 0 {
		return append([]string(nil), b...)
	}
	inB := make(map[string]bool, len(b))
	for _, s := range b {
		inB[s] = true
	}
	var out []string
	for _, s := range a {
		if inB[s] {
			out = append(out, s)
		}
	}
	return out
}

// managedGlobToRegExp mirrors security.GlobMatch without importing security
// (security imports config). "**" spans separators, "*" and "?" do not.
func managedGlobToRegExp(pattern string) (*regexp.Regexp, error) {
	var out strings.Builder
	out.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch c {
		case '*':
			if i+1 < len(pattern) && pattern[i+1] == '*' {
				out.WriteString(".*")
				i++
			} else {
				out.WriteString(`[^/]*`)
			}
		case '?':
			out.WriteString(`[^/]`)
		default:
			if strings.ContainsRune(`.+^${}()|[]\`, rune(c)) {
				out.WriteByte('\\')
			}
			out.WriteByte(c)
		}
	}
	out.WriteString("$")
	return regexp.Compile(out.String())
}

// managedListAllowed applies deny-wins / allowlist semantics to candidates.
func managedListAllowed(list ManagedToolList, candidates ...string) bool {
	if len(candidates) == 0 {
		return true
	}
	matchAny := func(patterns []string) bool {
		for _, pat := range patterns {
			re, err := managedGlobToRegExp(pat)
			if err != nil {
				continue
			}
			for _, c := range candidates {
				if re.MatchString(c) {
					return true
				}
			}
		}
		return false
	}
	if matchAny(list.Deny) {
		return false
	}
	if len(list.Allow) == 0 {
		return true
	}
	return matchAny(list.Allow)
}

// ToolAllowed reports whether a tool name satisfies the managed tool lists.
func (m *ManagedPolicy) ToolAllowed(name string) bool {
	if m == nil || (!m.Present && !m.FailClosed) {
		return true
	}
	return managedListAllowed(m.Tools, name)
}

// MCPAllowed reports whether an MCP tool/server satisfies the managed MCP
// lists. Both the full mcp__<server>__<tool> name and the bare server name are
// matched, so patterns may target either.
func (m *ManagedPolicy) MCPAllowed(name string) bool {
	if m == nil || (!m.Present && !m.FailClosed) {
		return true
	}
	candidates := []string{name}
	if rest, ok := strings.CutPrefix(name, "mcp__"); ok {
		server := rest
		if idx := strings.Index(server, "__"); idx >= 0 {
			server = server[:idx]
		}
		candidates = append(candidates, server, "mcp__"+server)
	}
	return managedListAllowed(m.MCP, candidates...)
}

// PluginAllowed reports whether a plugin/knowledge tool may be registered.
func (m *ManagedPolicy) PluginAllowed(name string) bool {
	if m == nil || (!m.Present && !m.FailClosed) {
		return true
	}
	return managedListAllowed(m.Plugins, name)
}

// ModelAllowed reports whether the selected model satisfies the managed model
// lists.
func (m *ManagedPolicy) ModelAllowed(model string) bool {
	if m == nil || (!m.Present && !m.FailClosed) || strings.TrimSpace(model) == "" {
		return true
	}
	return managedListAllowed(m.Models, model)
}

// HasHooks reports whether any managed hook is configured.
func (m *ManagedPolicy) HasHooks() bool {
	if m == nil {
		return false
	}
	for _, list := range m.Hooks {
		if len(list) > 0 {
			return true
		}
	}
	return false
}
