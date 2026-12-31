package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

type Mode string

const (
	ModeBuild Mode = "build"
	ModePlan  Mode = "plan"
	ModeAuto  Mode = "auto"
	ModeAsk   Mode = "ask"
)

func (m Mode) IsValid() bool {
	switch m {
	case ModeBuild, ModePlan, ModeAuto, ModeAsk:
		return true
	default:
		return false
	}
}

func (m Mode) IsReadOnly() bool {
	return m == ModePlan || m == ModeAsk
}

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

// Independent verifier pass modes. "auto" is the conservative default: it runs
// only after file modifications and enough tool activity to indicate a
// non-trivial change. "always" verifies every file-modifying turn.
const (
	VerifyOff    = "off"
	VerifyAuto   = "auto"
	VerifyAlways = "always"
)

// NormalizeVerifyMode returns a valid verify mode, or "" when unknown.
func NormalizeVerifyMode(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case VerifyOff, "false", "no", "0", "none":
		return VerifyOff
	case VerifyAuto:
		return VerifyAuto
	case VerifyAlways, "true", "yes", "on", "1":
		return VerifyAlways
	default:
		return ""
	}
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

// DefaultMaxTurns is the default per-turn model-iteration budget. Non-interactive
// and evaluation runs rely on this default; config.json, FORGE_MAX_TURNS and
// Overrides.MaxTurns still take precedence.
const DefaultMaxTurns = 128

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
	// TurnTimeBudgetSec bounds the wall-clock time of a turn in seconds and
	// drives the 75%/90% <time-budget-reminder> watermarks. 0 disables it.
	TurnTimeBudgetSec int `json:"turnTimeBudgetSec,omitempty"`
	MaxTokens         int `json:"maxTokens,omitempty"`
	// MaxCostUSD hard-caps cumulative model spend for a process; 0 disables the
	// budget fuse. The runtime checks it before every native-loop round.
	MaxCostUSD float64 `json:"maxCostUSD,omitempty"`
	// AgentModels routes role/stage names (main, verifier, compaction,
	// memory_extraction, explorer, worker, reviewer) to different providers/models.
	AgentModels map[string]ModelRoute `json:"agentModels,omitempty"`
	// EscalationModel / EscalationProvider / FallbackChain drive automatic
	// model escalation on doom loops, verifier rework failures, 429/5xx storms
	// and context overflow.
	EscalationModel    string       `json:"escalationModel,omitempty"`
	EscalationProvider string       `json:"escalationProvider,omitempty"`
	FallbackChain      []ModelRoute `json:"fallbackChain,omitempty"`
	// PreSendRedact scrubs API keys/tokens from outbound model messages before
	// they leave the process (optional, FORGE_PRE_SEND_REDACT=1).
	PreSendRedact bool `json:"preSendRedact,omitempty"`
	// PreSendBlock refuses to send outbound cloud requests containing detected
	// secrets (optional, FORGE_PRE_SEND_BLOCK=1).
	PreSendBlock bool `json:"preSendBlock,omitempty"`
	// ZDREndpoint routes sensitive/tainted context to a zero-data-retention
	// OpenAI-compatible endpoint. SensitiveRoute overrides it with a full route.
	ZDREndpoint    string       `json:"zdrEndpoint,omitempty"`
	SensitiveRoute ModelRoute   `json:"sensitiveRoute,omitempty"`
	Temperature    float64      `json:"temperature"`
	Mode           Mode         `json:"mode"`
	Approval       ApprovalMode `json:"approval"`
	Cwd            string       `json:"-"`
	DataDir        string       `json:"-"`
	Sandbox        bool         `json:"sandbox"`
	SandboxNetwork bool         `json:"sandboxNetwork"`
	ComputerUse    bool         `json:"computerUse"`
	// BrowserUse enables the headless-Chrome browser_* tools (opt-in).
	BrowserUse bool `json:"browserUse"`
	// BrowserAllowLoopback explicitly authorizes browser navigation to loopback
	// hosts (localhost / 127.0.0.0/8 / ::1) for local web development
	// self-verification. Cloud metadata, link-local and private ranges stay
	// permanently blocked regardless.
	BrowserAllowLoopback bool   `json:"browserAllowLoopback,omitempty"`
	ComputerUseScope     string `json:"computerUseScope"`
	ComputerUseConfirm   string `json:"computerUseConfirm"`
	MemoryPath           string `json:"memoryPath,omitempty"`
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
	// ToolProfile scopes the advertised tool surface: full, coding, headless,
	// desktop or minimal. Empty behaves as full.
	ToolProfile string `json:"toolProfile,omitempty"`
	// ToolSearchMode selects the tool_search reveal strategy: native (default,
	// reveal through guard.RevealTool) or proxy (static core + invoke_tool).
	ToolSearchMode string `json:"toolSearchMode,omitempty"`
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
	// WorkspaceProgressMirror mirrors the workspace progress ledger to
	// <cwd>/.forge/progress.md when true (subject to workspace trust).
	WorkspaceProgressMirror bool `json:"workspaceProgressMirror,omitempty"`
	// Interactive marks an interactive session. Automatic workspace progress
	// ledger behaviors (resume injection, goal/todo/compact sync) stay disabled
	// in headless/eval/non-interactive runs.
	Interactive bool `json:"-"`
	// AutoVerify controls the independent verifier pass: off, auto (default)
	// or always.
	AutoVerify string `json:"autoVerify,omitempty"`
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
	// toolProfileExplicit and deferToolsExplicit remember whether the profile
	// or defer switch came from CLI/env/file config, so SaveNonSensitive can
	// avoid pinning resolved defaults (notably PrintMode -> headless).
	toolProfileExplicit bool
	deferToolsExplicit  bool
}

type Overrides struct {
	Provider             string
	BaseURL              string
	Model                string
	APIKey               string
	ContextLength        int
	ThinkingEffort       ThinkingEffort
	MaxTurns             int
	MaxTokens            int
	MaxCostUSD           float64
	Mode                 Mode
	Approval             ApprovalMode
	Cwd                  string
	DataDir              string
	MemoryPath           string
	Yes                  bool
	NoSandbox            bool
	ComputerUse          bool
	BrowserUse           bool
	BrowserAllowLoopback bool
	ComputerUseScope     string
	ComputerUseConfirm   string
	ResumeSession        string
	PromptAgent          string
	DeferTools           bool
	NoDeferTools         bool
	ToolProfile          string
	ToolSearchMode       string
	// PrintMode marks non-interactive -p/run invocations so an unset tool
	// profile defaults to headless.
	PrintMode bool
	// NonInteractive marks non-interactive server/eval modes (rpc/acp/agui/eval)
	// so automatic workspace progress behavior stays disabled.
	NonInteractive          bool
	WorkspaceProgressMirror bool
	RunCode                 bool
	GoalContinuations       int
	// TurnTimeBudgetSec overrides the wall-clock turn budget in seconds when
	// positive; TurnTimeBudgetSet=true lets an explicit 0 disable env/file values.
	TurnTimeBudgetSec int
	TurnTimeBudgetSet bool
	AutoVerify        string
	Theme             string
	StatuslineCompact bool
	ExtraSkillDirs    []string
	DisabledSkills    []string
}

type fileConfig struct {
	Provider                string                `json:"provider"`
	BaseURL                 string                `json:"baseURL"`
	Model                   string                `json:"model"`
	ContextLength           int                   `json:"contextLength,omitempty"`
	Compaction              *compactionFile       `json:"compaction,omitempty"`
	ThinkingEffort          ThinkingEffort        `json:"thinkingEffort,omitempty"`
	MaxTurns                int                   `json:"maxTurns"`
	MaxTokens               int                   `json:"maxTokens"`
	MaxCostUSD              float64               `json:"maxCostUSD,omitempty"`
	AgentModels             map[string]ModelRoute `json:"agentModels,omitempty"`
	EscalationModel         string                `json:"escalationModel,omitempty"`
	EscalationProvider      string                `json:"escalationProvider,omitempty"`
	FallbackChain           []ModelRoute          `json:"fallbackChain,omitempty"`
	PreSendRedact           bool                  `json:"preSendRedact,omitempty"`
	PreSendBlock            bool                  `json:"preSendBlock,omitempty"`
	ZDREndpoint             string                `json:"zdrEndpoint,omitempty"`
	SensitiveRoute          ModelRoute            `json:"sensitiveRoute,omitempty"`
	Temperature             *float64              `json:"temperature"`
	Mode                    Mode                  `json:"mode"`
	Approval                ApprovalMode          `json:"approval"`
	Sandbox                 *bool                 `json:"sandbox"`
	SandboxNetwork          *bool                 `json:"sandboxNetwork"`
	ComputerUse             *bool                 `json:"computerUse,omitempty"`
	BrowserUse              *bool                 `json:"browserUse,omitempty"`
	BrowserAllowLoopback    *bool                 `json:"browserAllowLoopback,omitempty"`
	ComputerUseScope        string                `json:"computerUseScope,omitempty"`
	ComputerUseConfirm      string                `json:"computerUseConfirm,omitempty"`
	MemoryPath              string                `json:"memoryPath"`
	AutoMemory              *bool                 `json:"autoMemory,omitempty"`
	MemoryExtraction        string                `json:"memoryExtraction,omitempty"`
	DeferTools              *bool                 `json:"deferTools,omitempty"`
	ToolProfile             string                `json:"toolProfile,omitempty"`
	ToolSearchMode          string                `json:"toolSearchMode,omitempty"`
	RunCode                 bool                  `json:"runCode,omitempty"`
	ShellTimeout            int                   `json:"shellTimeout,omitempty"`
	CronMaxTasks            int                   `json:"cronMaxTasks,omitempty"`
	CronTTLDays             int                   `json:"cronTTLDays,omitempty"`
	WebSearchBackend        string                `json:"webSearchBackend,omitempty"`
	SearXNGURL              string                `json:"searxngURL,omitempty"`
	SearXNGAllowPrivate     bool                  `json:"searxngAllowPrivate,omitempty"`
	SearXNGAPIKey           string                `json:"searxngAPIKey,omitempty"`
	TavilyAPIKey            string                `json:"tavilyAPIKey,omitempty"`
	GoalContinuations       int                   `json:"goalContinuations,omitempty"`
	TurnTimeBudgetSec       int                   `json:"turnTimeBudgetSec,omitempty"`
	WorkspaceProgressMirror bool                  `json:"workspaceProgressMirror,omitempty"`
	AutoVerify              string                `json:"autoVerify,omitempty"`
	AutoVerifySnake         string                `json:"auto_verify,omitempty"`
	Theme                   string                `json:"theme,omitempty"`
	StatuslineCompact       bool                  `json:"statuslineCompact,omitempty"`
	Agent                   string                `json:"agent,omitempty"`
	SystemPrompt            string                `json:"systemPrompt"`
	ExtraSkillDirs          []string              `json:"extra_skill_dirs,omitempty"`
	DisabledSkills          []string              `json:"disabled_skills,omitempty"`
	MCPLazySchemas          *bool                 `json:"mcpLazySchemas,omitempty"`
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

// ToolProfile selects which built-in tool families are advertised for a run.
const (
	ToolProfileFull     = "full"
	ToolProfileCoding   = "coding"
	ToolProfileHeadless = "headless"
	ToolProfileDesktop  = "desktop"
	ToolProfileMinimal  = "minimal"
)

// NormalizeToolProfile returns a valid tool profile name, or "" when unknown.
func NormalizeToolProfile(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case ToolProfileFull:
		return ToolProfileFull
	case ToolProfileCoding:
		return ToolProfileCoding
	case ToolProfileHeadless:
		return ToolProfileHeadless
	case ToolProfileDesktop:
		return ToolProfileDesktop
	case ToolProfileMinimal:
		return ToolProfileMinimal
	default:
		return ""
	}
}

// ToolSearchMode selects how tool_search exposes discovered optional tools:
// native reveals them through guard.RevealTool (stable on later turns), while
// proxy keeps the top-level tool list static and routes calls through
// invoke_tool.
const (
	ToolSearchModeNative = "native"
	ToolSearchModeProxy  = "proxy"
)

// NormalizeToolSearchMode returns a valid tool search mode, or "" when unknown.
func NormalizeToolSearchMode(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case ToolSearchModeNative:
		return ToolSearchModeNative
	case ToolSearchModeProxy:
		return ToolSearchModeProxy
	default:
		return ""
	}
}

// ToolDefinitionWithDefer reserves the native deferred-loading marker for
// providers that support it (for example Anthropic's `defer_loading`). Upstream
// Synth's ToolDefinition does not model the field yet; embedding it here keeps
// the JSON shape flat so a supporting endpoint can pass the flag straight
// through once the upstream type gains it (ToolDefinition.DeferLoading).
type ToolDefinitionWithDefer struct {
	synth.ToolDefinition
	DeferLoading bool `json:"defer_loading,omitempty"`
}

// WithDeferLoading marks an upstream tool definition as deferred for endpoints
// that natively understand deferred tool loading.
func WithDeferLoading(def synth.ToolDefinition, deferLoading bool) ToolDefinitionWithDefer {
	return ToolDefinitionWithDefer{ToolDefinition: def, DeferLoading: deferLoading}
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

// detectEnvProvider selects a provider automatically when the user has not
// chosen one explicitly and exactly one well-known provider API key env var
// is set. Returning "" keeps the historical default ("openai").
func detectEnvProvider() string {
	candidates := []struct {
		provider string
		env      string
	}{
		{"anthropic", "ANTHROPIC_API_KEY"},
		{"deepseek", "DEEPSEEK_API_KEY"},
		{"gemini", "GEMINI_API_KEY"},
		{"qwen", "DASHSCOPE_API_KEY"},
		{"glm", "ZHIPU_API_KEY"},
		{"openrouter", "OPENROUTER_API_KEY"},
		{"mistral", "MISTRAL_API_KEY"},
		{"cohere", "COHERE_API_KEY"},
		{"azure", "AZURE_OPENAI_API_KEY"},
	}
	found := ""
	for _, c := range candidates {
		if strings.TrimSpace(os.Getenv(c.env)) != "" {
			if found != "" {
				// Multiple provider keys present: avoid guessing.
				return ""
			}
			found = c.provider
		}
	}
	return found
}

// DetectProviderSuggestion maps common aliases or typos (e.g. "claude" ->
// "anthropic") onto the closest known built-in provider preset.
func DetectProviderSuggestion(raw string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	if low == "" {
		return ""
	}
	aliases := map[string]string{
		"claude":    "anthropic",
		"gpt":       "openai",
		"chatgpt":   "openai",
		"google":    "gemini",
		"zhipu":     "glm",
		"dashscope": "qwen",
		"ali":       "qwen",
		"azureai":   "azure",
		"aws":       "bedrock",
		"local":     "ollama",
	}
	if s, ok := aliases[low]; ok {
		return s
	}
	best, bestDist := "", 3
	for _, p := range ProviderOrder {
		if d := levenshteinDist(low, strings.ToLower(p)); d > 0 && d < bestDist {
			best, bestDist = p, d
		}
	}
	return best
}

func levenshteinDist(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i, ca := range ra {
		cur := make([]int, len(rb)+1)
		cur[0] = i + 1
		for j, cb := range rb {
			cost := 0
			if ca != cb {
				cost = 1
			}
			m := prev[j] + cost
			if prev[j+1]+1 < m {
				m = prev[j+1] + 1
			}
			if cur[j]+1 < m {
				m = cur[j] + 1
			}
			cur[j+1] = m
		}
		prev = cur
	}
	return prev[len(rb)]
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

	explicitProvider := firstNonEmpty(ov.Provider, os.Getenv("FORGE_PROVIDER"), fc.Provider)
	detectedProvider := ""
	if explicitProvider == "" &&
		firstNonEmpty(ov.BaseURL, os.Getenv("FORGE_BASE_URL"), os.Getenv("SYNTH_LLM_BASE_URL"), fc.BaseURL) == "" &&
		firstNonEmpty(ov.APIKey, os.Getenv("FORGE_API_KEY"), os.Getenv("SYNTH_LLM_API_KEY"), os.Getenv("OPENAI_API_KEY")) == "" {
		detectedProvider = detectEnvProvider()
	}
	provider := strings.ToLower(firstNonEmpty(explicitProvider, detectedProvider, "openai"))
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

	maxTurns := DefaultMaxTurns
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
	if fc.Mode.IsValid() {
		mode = fc.Mode
	}
	if ov.Mode.IsValid() {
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
	if ov.Yes || mode == ModeAuto {
		approval = ApprovalNever
	}

	sandbox := true
	if fc.Sandbox != nil {
		sandbox = *fc.Sandbox
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_SANDBOX"))) {
	case "0", "off", "false", "no":
		sandbox = false
	case "1", "on", "true", "yes":
		sandbox = true
	}
	if ov.NoSandbox {
		sandbox = false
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
	browserAllowLoopback := false
	if fc.BrowserAllowLoopback != nil {
		browserAllowLoopback = *fc.BrowserAllowLoopback
	}
	if ov.BrowserAllowLoopback {
		browserAllowLoopback = true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_BROWSER_ALLOW_LOOPBACK"))) {
	case "1", "on", "true", "yes":
		browserAllowLoopback = true
	case "0", "off", "false", "no":
		browserAllowLoopback = false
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

	deferTools := true
	deferToolsExplicit := false
	if fc.DeferTools != nil {
		deferTools = *fc.DeferTools
		deferToolsExplicit = true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_DEFER_TOOLS"))) {
	case "1", "on", "true", "yes":
		deferTools = true
		deferToolsExplicit = true
	case "0", "off", "false", "no":
		deferTools = false
		deferToolsExplicit = true
	}
	if ov.DeferTools {
		deferTools = true
		deferToolsExplicit = true
	}
	if ov.NoDeferTools {
		deferTools = false
		deferToolsExplicit = true
	}
	toolProfile := ""
	toolProfileExplicit := false
	for _, cand := range []string{ov.ToolProfile, os.Getenv("FORGE_TOOL_PROFILE"), fc.ToolProfile} {
		if p := NormalizeToolProfile(cand); p != "" {
			toolProfile = p
			toolProfileExplicit = true
			break
		}
	}
	if toolProfile == "" {
		if ov.PrintMode {
			toolProfile = ToolProfileHeadless
		} else {
			toolProfile = ToolProfileFull
		}
	}
	if toolProfile == ToolProfileHeadless && !deferToolsExplicit {
		deferTools = true
	}
	if toolProfile == ToolProfileMinimal && !deferToolsExplicit {
		deferTools = false
	}
	toolSearchMode := ToolSearchModeNative
	for _, cand := range []string{ov.ToolSearchMode, os.Getenv("FORGE_TOOL_SEARCH_MODE"), fc.ToolSearchMode} {
		if m := NormalizeToolSearchMode(cand); m != "" {
			toolSearchMode = m
			break
		}
	}
	if toolSearchMode == ToolSearchModeProxy && !deferToolsExplicit {
		// proxy mode ships a fixed top-level schema (core tools + invoke_tool),
		// so deferred loading is implied unless explicitly switched off.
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
	turnTimeBudgetSec := NormalizeTurnTimeBudgetSec(fc.TurnTimeBudgetSec)
	if v := strings.TrimSpace(os.Getenv("FORGE_TURN_TIME_BUDGET_SEC")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			turnTimeBudgetSec = NormalizeTurnTimeBudgetSec(n)
		}
	}
	if ov.TurnTimeBudgetSet || ov.TurnTimeBudgetSec > 0 {
		turnTimeBudgetSec = NormalizeTurnTimeBudgetSec(ov.TurnTimeBudgetSec)
	}
	setActiveTurnTimeBudgetSec(turnTimeBudgetSec)
	maxCostUSD := fc.MaxCostUSD
	if v := strings.TrimSpace(os.Getenv("FORGE_MAX_COST_USD")); v != "" {
		if n, err := strconv.ParseFloat(v, 64); err == nil && n >= 0 {
			maxCostUSD = n
		}
	}
	if ov.MaxCostUSD > 0 {
		maxCostUSD = ov.MaxCostUSD
	}
	if maxCostUSD < 0 {
		maxCostUSD = 0
	}
	agentModels, escalationModel, escalationProvider, fallbackChain := resolveAgentModelRoutes(fc)
	preSendRedact := fc.PreSendRedact
	if raw := strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_PRE_SEND_REDACT"))); raw == "1" || raw == "true" || raw == "on" || raw == "yes" {
		preSendRedact = true
	}
	preSendBlock := fc.PreSendBlock
	if raw := strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_PRE_SEND_BLOCK"))); raw == "1" || raw == "true" || raw == "on" || raw == "yes" {
		preSendBlock = true
	}
	zdrEndpoint := strings.TrimSpace(fc.ZDREndpoint)
	if v := strings.TrimSpace(os.Getenv("FORGE_ZDR_ENDPOINT")); v != "" {
		zdrEndpoint = v
	}
	sensitiveRoute := fc.SensitiveRoute
	if v := strings.TrimSpace(os.Getenv("FORGE_SENSITIVE_ROUTE")); v != "" {
		sensitiveRoute = ParseModelRouteSpec(v)
	}
	workspaceProgressMirror := fc.WorkspaceProgressMirror
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_PROGRESS_MIRROR"))) {
	case "1", "on", "true", "yes":
		workspaceProgressMirror = true
	case "0", "off", "false", "no":
		workspaceProgressMirror = false
	}
	if ov.WorkspaceProgressMirror {
		workspaceProgressMirror = true
	}
	interactive := !ov.PrintMode && !ov.NonInteractive
	autoVerify := VerifyAuto
	if m := NormalizeVerifyMode(firstNonEmpty(fc.AutoVerify, fc.AutoVerifySnake)); m != "" {
		autoVerify = m
	}
	for _, envKey := range []string{"FORGE_VERIFY", "FORGE_AUTO_VERIFY"} {
		if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
			if m := NormalizeVerifyMode(v); m != "" {
				autoVerify = m
			}
		}
	}
	if m := NormalizeVerifyMode(ov.AutoVerify); m != "" {
		autoVerify = m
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

	theme := fc.Theme
	if t := strings.TrimSpace(ov.Theme); t != "" {
		theme = t
	}
	return Config{
		Provider:                provider,
		BaseURL:                 baseURL,
		APIKey:                  apiKey,
		Model:                   model,
		ContextLength:           contextLength,
		Compaction:              compaction,
		ThinkingEffort:          thinking,
		MaxTurns:                maxTurns,
		MaxCostUSD:              maxCostUSD,
		AgentModels:             agentModels,
		EscalationModel:         escalationModel,
		EscalationProvider:      escalationProvider,
		FallbackChain:           fallbackChain,
		PreSendRedact:           preSendRedact,
		PreSendBlock:            preSendBlock,
		ZDREndpoint:             zdrEndpoint,
		SensitiveRoute:          sensitiveRoute,
		MaxTokens:               maxTokens,
		Temperature:             temp,
		Mode:                    mode,
		Approval:                approval,
		Cwd:                     cwd,
		DataDir:                 dataDir,
		Sandbox:                 sandbox,
		SandboxNetwork:          sandboxNet,
		ComputerUse:             computerUse,
		BrowserUse:              browserUse,
		BrowserAllowLoopback:    browserAllowLoopback,
		ComputerUseScope:        computerScope,
		ComputerUseConfirm:      computerConfirm,
		MemoryPath:              memPath,
		AutoMemory:              autoMemory,
		MemoryExtraction:        memoryExtraction,
		DeferTools:              deferTools,
		ToolProfile:             toolProfile,
		ToolSearchMode:          toolSearchMode,
		RunCode:                 runCode,
		ShellTimeout:            shellTimeout,
		CronMaxTasks:            cronMaxTasks,
		CronTTLDays:             cronTTLDays,
		WebSearchBackend:        webSearch.Backend,
		SearXNGURL:              webSearch.SearXNGURL,
		SearXNGAllowPrivate:     webSearch.SearXNGAllowPrivate,
		SearXNGAPIKey:           webSearch.SearXNGAPIKey,
		TavilyAPIKey:            webSearch.TavilyAPIKey,
		BraveAPIKey:             webSearch.BraveAPIKey,
		BingAPIKey:              webSearch.BingAPIKey,
		GoalContinuations:       goalContinuations,
		TurnTimeBudgetSec:       turnTimeBudgetSec,
		WorkspaceProgressMirror: workspaceProgressMirror,
		Interactive:             interactive,
		AutoVerify:              autoVerify,
		Theme:                   theme,
		StatuslineCompact:       fc.StatuslineCompact || ov.StatuslineCompact,
		SystemPromptExtra:       fc.SystemPrompt,
		ExtraSkillDirs:          skillSettings.ExtraDirs,
		DisabledSkills:          skillSettings.Disabled,
		MCPLazySchemas:          mcpLazySchemas,
		PromptAgent:             agent,
		ResumeSession:           ov.ResumeSession,
		Managed:                 managed,
		ManagedViolation:        managedViolation,
		toolProfileExplicit:     toolProfileExplicit,
		deferToolsExplicit:      deferToolsExplicit,
	}
}

// NormalizeTurnTimeBudgetSec treats negative wall-clock budgets as disabled.
func NormalizeTurnTimeBudgetSec(sec int) int {
	if sec < 0 {
		return 0
	}
	return sec
}

// activeTurnTimeBudgetSec mirrors the resolved TurnTimeBudgetSec of the most
// recent Load so the runtime turn guard can read it without threading the
// value through every entry point.
var activeTurnTimeBudgetSec atomic.Int64

func setActiveTurnTimeBudgetSec(sec int) {
	activeTurnTimeBudgetSec.Store(int64(NormalizeTurnTimeBudgetSec(sec)))
}

// ActiveTurnTimeBudgetSec returns the wall-clock turn budget (seconds)
// resolved by the most recent Load; 0 disables time-budget reminders.
func ActiveTurnTimeBudgetSec() int {
	if n := activeTurnTimeBudgetSec.Load(); n > 0 {
		return int(n)
	}
	return 0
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
	savedToolProfile := ""
	if cfg.toolProfileExplicit {
		savedToolProfile = NormalizeToolProfile(cfg.ToolProfile)
	}
	var savedDeferTools *bool
	if cfg.deferToolsExplicit {
		v := cfg.DeferTools
		savedDeferTools = &v
	}
	savedToolSearchMode := ""
	if mode := NormalizeToolSearchMode(cfg.ToolSearchMode); mode == ToolSearchModeProxy {
		savedToolSearchMode = mode
	}
	fc := fileConfig{
		Provider:                cfg.Provider,
		BaseURL:                 cfg.BaseURL,
		Model:                   cfg.Model,
		ContextLength:           cfg.ContextLength,
		Compaction:              &compactionFile{TriggerRatio: &triggerRatio, ReservedTokens: compaction.ReservedTokens, KeepRecentTokens: compaction.KeepRecentTokens, Model: compaction.Model},
		ThinkingEffort:          cfg.ThinkingEffort,
		MaxTurns:                cfg.MaxTurns,
		MaxCostUSD:              cfg.MaxCostUSD,
		AgentModels:             cfg.AgentModels,
		EscalationModel:         cfg.EscalationModel,
		EscalationProvider:      cfg.EscalationProvider,
		FallbackChain:           cfg.FallbackChain,
		PreSendRedact:           cfg.PreSendRedact,
		PreSendBlock:            cfg.PreSendBlock,
		ZDREndpoint:             cfg.ZDREndpoint,
		SensitiveRoute:          cfg.SensitiveRoute,
		MaxTokens:               cfg.MaxTokens,
		Temperature:             &cfg.Temperature,
		Mode:                    cfg.Mode,
		Approval:                cfg.Approval,
		Sandbox:                 &cfg.Sandbox,
		SandboxNetwork:          &cfg.SandboxNetwork,
		ComputerUse:             &cfg.ComputerUse,
		BrowserUse:              &cfg.BrowserUse,
		BrowserAllowLoopback:    &cfg.BrowserAllowLoopback,
		ComputerUseScope:        cfg.ComputerUseScope,
		ComputerUseConfirm:      cfg.ComputerUseConfirm,
		MemoryPath:              cfg.MemoryPath,
		AutoMemory:              &cfg.AutoMemory,
		MemoryExtraction:        cfg.MemoryExtraction,
		DeferTools:              savedDeferTools,
		ToolProfile:             savedToolProfile,
		ToolSearchMode:          savedToolSearchMode,
		RunCode:                 cfg.RunCode,
		ShellTimeout:            cfg.ShellTimeout,
		CronMaxTasks:            cfg.CronMaxTasks,
		CronTTLDays:             cfg.CronTTLDays,
		WebSearchBackend:        searchBackend,
		SearXNGURL:              cfg.SearXNGURL,
		SearXNGAllowPrivate:     cfg.SearXNGAllowPrivate,
		SearXNGAPIKey:           existing.SearXNGAPIKey,
		TavilyAPIKey:            existing.TavilyAPIKey,
		GoalContinuations:       cfg.GoalContinuations,
		TurnTimeBudgetSec:       cfg.TurnTimeBudgetSec,
		WorkspaceProgressMirror: cfg.WorkspaceProgressMirror,
		AutoVerify:              NormalizeVerifyMode(cfg.AutoVerify),
		Theme:                   cfg.Theme,
		StatuslineCompact:       cfg.StatuslineCompact,
		Agent:                   cfg.PromptAgent,
		SystemPrompt:            cfg.SystemPromptExtra,
		ExtraSkillDirs:          cfg.ExtraSkillDirs,
		DisabledSkills:          cfg.DisabledSkills,
		MCPLazySchemas:          &cfg.MCPLazySchemas,
	}
	raw, err := json.MarshalIndent(fc, "", "  ")
	if err != nil {
		return err
	}
	target := filepath.Join(cfg.DataDir, "config.json")
	return os.WriteFile(target, append(raw, '\n'), 0o600)
}
