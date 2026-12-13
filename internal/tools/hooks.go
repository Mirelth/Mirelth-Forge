package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
)

type HookEvent string

const (
	HookPreToolUse       HookEvent = "PreToolUse"
	HookPostToolUse      HookEvent = "PostToolUse"
	HookSessionStart     HookEvent = "SessionStart"
	HookUserPromptSubmit HookEvent = "UserPromptSubmit"
	HookStop             HookEvent = "Stop"
	HookNotification     HookEvent = "Notification"
)

// HookSource identifies where a hook definition came from. Managed hooks are
// enterprise policy: they run first, ignore the project trust flow, and fail
// closed. The label is surfaced in prompts, tool output and audit records.
type HookSource string

const (
	HookSourceManaged HookSource = "managed"
	HookSourceGlobal  HookSource = "global"
	HookSourceProject HookSource = "project"
)

type HookSpec struct {
	Matcher   string     `json:"matcher,omitempty"`
	Command   string     `json:"command"`
	TimeoutMs int        `json:"timeoutMs,omitempty"`
	Source    HookSource `json:"source,omitempty"`
}

type hookFile struct {
	PreToolUse       []HookSpec `json:"PreToolUse,omitempty"`
	PostToolUse      []HookSpec `json:"PostToolUse,omitempty"`
	SessionStart     []HookSpec `json:"SessionStart,omitempty"`
	UserPromptSubmit []HookSpec `json:"UserPromptSubmit,omitempty"`
	Stop             []HookSpec `json:"Stop,omitempty"`
	Notification     []HookSpec `json:"Notification,omitempty"`
}

// HookContext is additional context injected by a hook, tagged with the source
// that produced it.
type HookContext struct {
	Source HookSource
	Text   string
}

// HookOutcome is the aggregated result of running one event's hooks.
// Decision is "" when no structured decision was emitted (legacy behavior).
// UpdatedInput contains the final tool arguments after every hook rewrite.
type HookOutcome struct {
	Blocked           bool
	Message           string
	Decision          string
	UpdatedInput      map[string]any
	InputUpdated      bool
	AdditionalContext []HookContext
	Sources           []HookSource
}

// ContextText renders injected context with explicit source labels.
func (o HookOutcome) ContextText() string {
	if len(o.AdditionalContext) == 0 {
		return ""
	}
	parts := make([]string, 0, len(o.AdditionalContext))
	for _, c := range o.AdditionalContext {
		src := c.Source
		if src == "" {
			src = HookSourceGlobal
		}
		parts = append(parts, fmt.Sprintf("[hook:%s] %s", src, c.Text))
	}
	return strings.Join(parts, "\n")
}

// SourceLabel renders the sources that participated, for audit records.
func (o HookOutcome) SourceLabel() string {
	if len(o.Sources) == 0 {
		return ""
	}
	seen := map[HookSource]bool{}
	var out []string
	for _, s := range o.Sources {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, string(s))
	}
	return strings.Join(out, "+")
}

func (hf *hookFile) setSource(source HookSource) {
	lists := [][]HookSpec{hf.PreToolUse, hf.PostToolUse, hf.SessionStart, hf.UserPromptSubmit, hf.Stop, hf.Notification}
	for _, list := range lists {
		for i := range list {
			list[i].Source = source
		}
	}
}

func projectHooksPath(cfg config.Config) string {
	return filepath.Join(cfg.Cwd, ".forge", "hooks.json")
}

func globalHooksPath(cfg config.Config) string {
	return filepath.Join(cfg.DataDir, "hooks.json")
}

func trustedHooksPath(cfg config.Config) string {
	return filepath.Join(cfg.DataDir, "trusted-hooks.json")
}

func hookTrustKey(cfg config.Config) string {
	p := projectHooksPath(cfg)
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	return p
}

// ProjectHooksHash returns the SHA-256 hex digest of <cwd>/.forge/hooks.json,
// or "" if the project defines no hooks file.
func ProjectHooksHash(cfg config.Config) string {
	raw, err := os.ReadFile(projectHooksPath(cfg))
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func readHookTrust(cfg config.Config) map[string]string {
	raw, err := os.ReadFile(trustedHooksPath(cfg))
	if err != nil {
		return map[string]string{}
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return map[string]string{}
	}
	return m
}

// ProjectHooksTrusted reports whether <cwd>/.forge/hooks.json is absent or its
// exact SHA-256 hash has been explicitly trusted by the user.
func ProjectHooksTrusted(cfg config.Config) bool {
	hash := ProjectHooksHash(cfg)
	if hash == "" {
		return true
	}
	return readHookTrust(cfg)[hookTrustKey(cfg)] == hash
}

// TrustProjectHooks records the SHA-256 hash of <cwd>/.forge/hooks.json in
// <dataDir>/trusted-hooks.json (0600). Any subsequent modification invalidates trust.
func TrustProjectHooks(cfg config.Config) bool {
	hash := ProjectHooksHash(cfg)
	if hash == "" {
		return false
	}
	trust := readHookTrust(cfg)
	trust[hookTrustKey(cfg)] = hash
	_ = os.MkdirAll(cfg.DataDir, 0o700)
	raw, err := json.MarshalIndent(trust, "", "  ")
	if err != nil {
		return false
	}
	return os.WriteFile(trustedHooksPath(cfg), append(raw, '\n'), 0o600) == nil
}

// PendingHooksNotice returns a warning string if an untrusted project hooks.json exists.
func PendingHooksNotice(cfg config.Config) string {
	if ProjectHooksHash(cfg) != "" && !ProjectHooksTrusted(cfg) {
		return "检测到未信任的项目钩子配置 .forge/hooks.json（已隔离不执行，输入 /hooks-trust 显式信任）"
	}
	return ""
}

func readHooksFile(path string, source HookSource) hookFile {
	raw, err := os.ReadFile(path)
	if err != nil {
		return hookFile{}
	}
	var hf hookFile
	if err := json.Unmarshal(raw, &hf); err != nil {
		return hookFile{}
	}
	hf.setSource(source)
	return hf
}

// managedHooks returns enterprise hooks for one event. They are always active:
// no trust file, environment variable, or project hook can disable them.
func managedHooks(cfg config.Config, event HookEvent) []HookSpec {
	if cfg.Managed == nil {
		return nil
	}
	list := cfg.Managed.Hooks[string(event)]
	out := make([]HookSpec, 0, len(list))
	for _, h := range list {
		out = append(out, HookSpec{
			Matcher:   h.Matcher,
			Command:   h.Command,
			TimeoutMs: h.TimeoutMs,
			Source:    HookSourceManaged,
		})
	}
	return out
}

// LoadAllActiveHooks loads managed + global + trusted project hooks across all
// lifecycle events. Managed hooks are prepended so they always run first.
func LoadAllActiveHooks(cfg config.Config) map[HookEvent][]HookSpec {
	out := map[HookEvent][]HookSpec{}
	merge := func(hf hookFile) {
		out[HookPreToolUse] = append(out[HookPreToolUse], hf.PreToolUse...)
		out[HookPostToolUse] = append(out[HookPostToolUse], hf.PostToolUse...)
		out[HookSessionStart] = append(out[HookSessionStart], hf.SessionStart...)
		out[HookUserPromptSubmit] = append(out[HookUserPromptSubmit], hf.UserPromptSubmit...)
		out[HookStop] = append(out[HookStop], hf.Stop...)
		out[HookNotification] = append(out[HookNotification], hf.Notification...)
	}
	for _, event := range []HookEvent{HookPreToolUse, HookPostToolUse, HookSessionStart, HookUserPromptSubmit, HookStop, HookNotification} {
		out[event] = append(out[event], managedHooks(cfg, event)...)
	}
	merge(readHooksFile(globalHooksPath(cfg), HookSourceGlobal))
	if ProjectHooksHash(cfg) != "" && ProjectHooksTrusted(cfg) {
		merge(readHooksFile(projectHooksPath(cfg), HookSourceProject))
	}
	return out
}

// ---- Structured hook output ----

// hookJSONOutput is the structured stdout schema. Plain text stdout and exit
// codes keep working exactly as before; JSON is additive.
type hookJSONOutput struct {
	Decision          string         `json:"decision,omitempty"`
	UpdatedInput      map[string]any `json:"updatedInput,omitempty"`
	AdditionalContext string         `json:"additionalContext,omitempty"`
	Message           string         `json:"message,omitempty"`
	Reason            string         `json:"reason,omitempty"`
}

type hookRun struct {
	stdout     string
	stderr     string
	err        error
	timedOut   bool
	parsed     *hookJSONOutput
	parsedOK   bool
	invalidMsg string
	message    string
}

func parseHookJSON(stdout string) (*hookJSONOutput, bool, string) {
	trimmed := strings.TrimSpace(stdout)
	if !strings.HasPrefix(trimmed, "{") {
		return nil, false, ""
	}
	var out hookJSONOutput
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		return nil, false, "结构化输出不是合法 JSON：" + err.Error()
	}
	if out.Decision == "" && out.UpdatedInput == nil && out.AdditionalContext == "" && out.Message == "" && out.Reason == "" {
		// A JSON object with no recognized fields is treated as plain text for
		// backward compatibility.
		return nil, false, ""
	}
	out.Decision = strings.ToLower(strings.TrimSpace(out.Decision))
	switch out.Decision {
	case "", "allow", "deny", "ask":
	default:
		return nil, false, fmt.Sprintf("未知 hook decision %q", out.Decision)
	}
	return &out, true, ""
}

func runHook(ctx context.Context, cfg config.Config, spec HookSpec, payload any) hookRun {
	out := hookRun{}
	cmdStr := strings.TrimSpace(spec.Command)
	if cmdStr == "" {
		out.err = fmt.Errorf("hook command 为空")
		return out
	}
	timeout := 10 * time.Second
	if spec.TimeoutMs > 0 && spec.TimeoutMs <= 60_000 {
		timeout = time.Duration(spec.TimeoutMs) * time.Millisecond
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(runCtx, "cmd.exe", "/d", "/v:off", "/c", cmdStr)
	} else {
		cmd = exec.CommandContext(runCtx, "/bin/sh", "-c", cmdStr)
	}
	stdinJSON, _ := json.Marshal(payload)
	cmd.Dir = cfg.Cwd
	cmd.Stdin = bytes.NewReader(stdinJSON)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	configureProcessTree(cmd)
	out.err = cmd.Run()
	out.timedOut = runCtx.Err() == context.DeadlineExceeded
	out.stdout = strings.TrimSpace(stdout.String())
	out.stderr = strings.TrimSpace(stderr.String())

	parsed, ok, invalid := parseHookJSON(out.stdout)
	out.parsed, out.parsedOK, out.invalidMsg = parsed, ok, invalid

	msg := ""
	if parsed != nil {
		msg = strings.TrimSpace(parsed.Message)
		if msg == "" {
			msg = strings.TrimSpace(parsed.Reason)
		}
	}
	if msg == "" {
		msg = out.stderr
	}
	if msg == "" && !ok {
		msg = out.stdout
	}
	if out.timedOut {
		msg = fmt.Sprintf("hook 超时（%dms）：%s", timeout.Milliseconds(), cmdStr)
	} else if out.err != nil && msg == "" {
		msg = fmt.Sprintf("hook 退出失败（%v）：%s", out.err, cmdStr)
	}
	if trunc, cut := textutil.TruncateRunes(msg, 800); cut {
		msg = trunc + "…"
	}
	out.message = msg
	return out
}

func hookSource(spec HookSpec) HookSource {
	if spec.Source == "" {
		return HookSourceGlobal
	}
	return spec.Source
}

func hookNote(event HookEvent, source HookSource, msg string) string {
	return fmt.Sprintf("[hook %s %s] %s", event, source, msg)
}

// RunLifecycleHooks executes all hooks registered for SessionStart, UserPromptSubmit,
// Stop, or Notification. Managed hooks run first. A non-zero exit or an
// explicit deny/ask decision from UserPromptSubmit blocks the prompt; structured
// additionalContext is surfaced with its source label.
func RunLifecycleHooks(ctx context.Context, cfg config.Config, event HookEvent, payload map[string]any) HookOutcome {
	list := LoadAllActiveHooks(cfg)[event]
	if len(list) == 0 {
		return HookOutcome{}
	}
	body := map[string]any{
		"event": string(event),
		"cwd":   cfg.Cwd,
	}
	for k, v := range payload {
		body[k] = v
	}

	out := HookOutcome{}
	var notes []string
	for _, h := range list {
		if strings.TrimSpace(h.Command) == "" {
			continue
		}
		source := hookSource(h)
		out.Sources = append(out.Sources, source)
		hr := runHook(ctx, cfg, h, body)
		if hr.invalidMsg != "" {
			if source == HookSourceManaged {
				out.Blocked = true
				out.Message = hookNote(event, source, hr.invalidMsg)
				return out
			}
			notes = append(notes, hookNote(event, source, hr.invalidMsg))
			continue
		}
		if hr.parsed != nil {
			if hr.parsed.AdditionalContext != "" {
				out.AdditionalContext = append(out.AdditionalContext, HookContext{Source: source, Text: hr.parsed.AdditionalContext})
			}
			switch hr.parsed.Decision {
			case "deny":
				msg := hr.message
				if msg == "" {
					msg = "hook 拒绝了本次事件"
				}
				if event == HookUserPromptSubmit {
					out.Blocked = true
					out.Message = hookNote(event, source, msg)
					return out
				}
				notes = append(notes, hookNote(event, source, "deny: "+msg))
			case "ask":
				msg := hr.message
				if msg == "" {
					msg = "hook 要求人工确认"
				}
				if event == HookUserPromptSubmit {
					// Lifecycle hooks have no approval UI; ask fails closed.
					out.Blocked = true
					out.Message = hookNote(event, source, "ask: "+msg)
					return out
				}
				notes = append(notes, hookNote(event, source, "ask: "+msg))
			}
		}
		if hr.err != nil {
			msg := hr.message
			if event == HookUserPromptSubmit {
				out.Blocked = true
				out.Message = hookNote(event, source, msg)
				return out
			}
			if msg != "" {
				notes = append(notes, hookNote(event, source, msg))
			}
			continue
		}
		if hr.message != "" && (hr.parsed == nil || hr.parsed.Decision == "") {
			notes = append(notes, hookNote(event, source, hr.message))
		}
	}
	if ctxText := out.ContextText(); ctxText != "" {
		notes = append(notes, ctxText)
	}
	out.Message = strings.Join(notes, "\n")
	return out
}

// LoadActiveHooks loads managed hooks, then global hooks, then project hooks
// (only if SHA-256 trusted) for PreToolUse/PostToolUse.
func LoadActiveHooks(cfg config.Config) (pre []HookSpec, post []HookSpec) {
	pre = append(pre, managedHooks(cfg, HookPreToolUse)...)
	post = append(post, managedHooks(cfg, HookPostToolUse)...)
	gf := readHooksFile(globalHooksPath(cfg), HookSourceGlobal)
	pre = append(pre, gf.PreToolUse...)
	post = append(post, gf.PostToolUse...)
	if ProjectHooksHash(cfg) != "" && ProjectHooksTrusted(cfg) {
		pf := readHooksFile(projectHooksPath(cfg), HookSourceProject)
		pre = append(pre, pf.PreToolUse...)
		post = append(post, pf.PostToolUse...)
	}
	return pre, post
}

func hookMatches(matcher, toolName string) bool {
	m := strings.TrimSpace(matcher)
	if m == "" || m == "*" {
		return true
	}
	re, err := regexp.Compile("^(?:" + m + ")$")
	if err != nil {
		return m == toolName
	}
	return re.MatchString(toolName)
}

func cloneArgs(args map[string]any) map[string]any {
	out := make(map[string]any, len(args))
	for k, v := range args {
		out[k] = v
	}
	return out
}

func mergeHookInput(dst, src map[string]any, locked map[string]bool) {
	for k, v := range src {
		if locked[k] {
			continue
		}
		dst[k] = v
	}
}

// RunToolHooks executes matching PreToolUse or PostToolUse hooks. Legacy
// behavior (non-zero exit blocks PreToolUse) is preserved. Structured stdout
// adds decision allow|deny|ask, updatedInput rewrites, and additionalContext.
// Managed hooks are first, their updatedInput keys cannot be overridden by
// lower-trust hooks, and their malformed JSON fails closed.
func RunToolHooks(ctx context.Context, cfg config.Config, event HookEvent, toolName string, args map[string]any, resultText string) HookOutcome {
	pre, post := LoadActiveHooks(cfg)
	list := pre
	if event == HookPostToolUse {
		list = post
	}
	out := HookOutcome{}
	if len(list) == 0 {
		return out
	}
	currentArgs := cloneArgs(args)
	managedKeys := map[string]bool{}
	out.UpdatedInput = cloneArgs(currentArgs)

	var notes []string
	for _, h := range list {
		if strings.TrimSpace(h.Command) == "" || !hookMatches(h.Matcher, toolName) {
			continue
		}
		source := hookSource(h)
		out.Sources = append(out.Sources, source)

		payloadMap := map[string]any{
			"event": string(event),
			"tool":  toolName,
			"args":  currentArgs,
			"cwd":   cfg.Cwd,
		}
		if event == HookPostToolUse {
			trimmed := resultText
			if trunc, ok := textutil.TruncateBytes(trimmed, 8000); ok {
				trimmed = trunc + "…"
			}
			payloadMap["result"] = trimmed
		}
		hr := runHook(ctx, cfg, h, payloadMap)
		if hr.invalidMsg != "" {
			if source == HookSourceManaged {
				out.Blocked = true
				out.Message = hookNote(event, source, hr.invalidMsg)
				return out
			}
			notes = append(notes, hookNote(event, source, hr.invalidMsg))
			if hr.err != nil {
				if event == HookPreToolUse {
					out.Blocked = true
					out.Message = strings.Join(notes, "\n")
					return out
				}
				continue
			}
		}

		structuredAllow := false
		if hr.parsed != nil {
			if hr.parsed.AdditionalContext != "" {
				out.AdditionalContext = append(out.AdditionalContext, HookContext{Source: source, Text: hr.parsed.AdditionalContext})
			}
			if hr.err == nil {
				if len(hr.parsed.UpdatedInput) > 0 {
					mergeHookInput(currentArgs, hr.parsed.UpdatedInput, managedKeys)
					mergeHookInput(out.UpdatedInput, hr.parsed.UpdatedInput, managedKeys)
					out.InputUpdated = true
					if source == HookSourceManaged {
						for k := range hr.parsed.UpdatedInput {
							managedKeys[k] = true
						}
					}
				}
				if hr.parsed.Decision == "allow" {
					structuredAllow = true
				}
			}
			switch hr.parsed.Decision {
			case "deny":
				msg := hr.message
				if msg == "" {
					msg = "hook 拒绝了本次工具调用"
				}
				if event == HookPreToolUse {
					out.Blocked = true
					out.Decision = "deny"
					out.Message = hookNote(event, source, msg)
					return out
				}
				notes = append(notes, hookNote(event, source, "deny: "+msg))
			case "ask":
				if event == HookPreToolUse {
					if out.Decision != "deny" {
						out.Decision = "ask"
					}
					if hr.message != "" {
						notes = append(notes, hookNote(event, source, hr.message))
					}
				} else if hr.message != "" {
					notes = append(notes, hookNote(event, source, hr.message))
				}
			}
		}

		if hr.err != nil {
			// A structured allow cannot mask a failing process.
			if event == HookPreToolUse {
				msg := hr.message
				if msg == "" {
					msg = fmt.Sprintf("hook 执行失败（%v）", hr.err)
				}
				out.Blocked = true
				if out.Decision != "ask" {
					out.Decision = "deny"
				}
				out.Message = hookNote(event, source, msg)
				return out
			}
			notes = append(notes, hookNote(event, source, hr.message))
			continue
		}
		if hr.message != "" && !structuredAllow && (hr.parsed == nil || (hr.parsed.Decision != "allow" && hr.parsed.Decision != "deny" && hr.parsed.Decision != "ask")) {
			notes = append(notes, hookNote(event, source, hr.message))
		}
	}
	if ctxText := out.ContextText(); ctxText != "" {
		notes = append(notes, ctxText)
	}
	out.Message = strings.Join(notes, "\n")
	return out
}
