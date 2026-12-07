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

type HookSpec struct {
	Matcher   string `json:"matcher,omitempty"`
	Command   string `json:"command"`
	TimeoutMs int    `json:"timeoutMs,omitempty"`
}

type hookFile struct {
	PreToolUse       []HookSpec `json:"PreToolUse,omitempty"`
	PostToolUse      []HookSpec `json:"PostToolUse,omitempty"`
	SessionStart     []HookSpec `json:"SessionStart,omitempty"`
	UserPromptSubmit []HookSpec `json:"UserPromptSubmit,omitempty"`
	Stop             []HookSpec `json:"Stop,omitempty"`
	Notification     []HookSpec `json:"Notification,omitempty"`
}

type HookOutcome struct {
	Blocked bool
	Message string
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

func readHooksFile(path string) hookFile {
	raw, err := os.ReadFile(path)
	if err != nil {
		return hookFile{}
	}
	var hf hookFile
	if err := json.Unmarshal(raw, &hf); err != nil {
		return hookFile{}
	}
	return hf
}

// LoadAllActiveHooks loads global + trusted project hooks across all lifecycle events.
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
	merge(readHooksFile(globalHooksPath(cfg)))
	if ProjectHooksHash(cfg) != "" && ProjectHooksTrusted(cfg) {
		merge(readHooksFile(projectHooksPath(cfg)))
	}
	return out
}

// RunLifecycleHooks executes all hooks registered for SessionStart, UserPromptSubmit,
// Stop, or Notification. A non-zero exit from UserPromptSubmit blocks the prompt.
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
	stdinJSON, _ := json.Marshal(body)

	var notes []string
	for _, h := range list {
		cmdStr := strings.TrimSpace(h.Command)
		if cmdStr == "" {
			continue
		}
		timeout := 10 * time.Second
		if h.TimeoutMs > 0 && h.TimeoutMs <= 60_000 {
			timeout = time.Duration(h.TimeoutMs) * time.Millisecond
		}
		runCtx, cancel := context.WithTimeout(ctx, timeout)
		var cmd *exec.Cmd
		if runtime.GOOS == "windows" {
			cmd = exec.CommandContext(runCtx, "cmd.exe", "/d", "/v:off", "/c", cmdStr)
		} else {
			cmd = exec.CommandContext(runCtx, "/bin/sh", "-c", cmdStr)
		}
		cmd.Dir = cfg.Cwd
		cmd.Stdin = bytes.NewReader(stdinJSON)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		configureProcessTree(cmd)
		err := cmd.Run()
		cancel()

		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if trunc, ok := textutil.TruncateRunes(msg, 400); ok {
			msg = trunc + "…"
		}
		if err != nil {
			if event == HookUserPromptSubmit {
				if msg == "" {
					msg = fmt.Sprintf("UserPromptSubmit hook 拒绝了本次输入（%v）", err)
				}
				return HookOutcome{Blocked: true, Message: msg}
			}
			if msg != "" {
				notes = append(notes, fmt.Sprintf("[hook %s] %s", event, msg))
			}
		} else if msg != "" {
			notes = append(notes, fmt.Sprintf("[hook %s] %s", event, msg))
		}
	}
	return HookOutcome{Message: strings.Join(notes, "\n")}
}

// LoadActiveHooks loads global hooks plus project hooks (only if SHA-256 trusted).
func LoadActiveHooks(cfg config.Config) (pre []HookSpec, post []HookSpec) {
	gf := readHooksFile(globalHooksPath(cfg))
	pre = append(pre, gf.PreToolUse...)
	post = append(post, gf.PostToolUse...)
	if ProjectHooksHash(cfg) != "" && ProjectHooksTrusted(cfg) {
		pf := readHooksFile(projectHooksPath(cfg))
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

// RunToolHooks executes all matching PreToolUse or PostToolUse hooks for toolName.
// A non-zero exit (or timeout) from PreToolUse blocks the tool call.
func RunToolHooks(ctx context.Context, cfg config.Config, event HookEvent, toolName string, args map[string]any, resultText string) HookOutcome {
	pre, post := LoadActiveHooks(cfg)
	list := pre
	if event == HookPostToolUse {
		list = post
	}
	if len(list) == 0 {
		return HookOutcome{}
	}
	payloadMap := map[string]any{
		"event": string(event),
		"tool":  toolName,
		"args":  args,
		"cwd":   cfg.Cwd,
	}
	if event == HookPostToolUse {
		if trunc, ok := textutil.TruncateBytes(resultText, 8000); ok {
			resultText = trunc + "…"
		}
		payloadMap["result"] = resultText
	}
	stdinJSON, _ := json.Marshal(payloadMap)

	var notes []string
	for _, h := range list {
		cmdStr := strings.TrimSpace(h.Command)
		if cmdStr == "" || !hookMatches(h.Matcher, toolName) {
			continue
		}
		timeout := 10 * time.Second
		if h.TimeoutMs > 0 && h.TimeoutMs <= 60_000 {
			timeout = time.Duration(h.TimeoutMs) * time.Millisecond
		}
		runCtx, cancel := context.WithTimeout(ctx, timeout)
		var cmd *exec.Cmd
		if runtime.GOOS == "windows" {
			cmd = exec.CommandContext(runCtx, "cmd.exe", "/d", "/v:off", "/c", cmdStr)
		} else {
			cmd = exec.CommandContext(runCtx, "/bin/sh", "-c", cmdStr)
		}
		cmd.Dir = cfg.Cwd
		cmd.Stdin = bytes.NewReader(stdinJSON)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		configureProcessTree(cmd)
		err := cmd.Run()
		cancel()

		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if trunc, ok := textutil.TruncateRunes(msg, 400); ok {
			msg = trunc + "…"
		}

		if err != nil {
			if runCtx.Err() == context.DeadlineExceeded {
				msg = fmt.Sprintf("hook 超时（%dms）：%s", timeout.Milliseconds(), cmdStr)
			} else if msg == "" {
				msg = fmt.Sprintf("hook 退出失败（%v）：%s", err, cmdStr)
			}
			if event == HookPreToolUse {
				return HookOutcome{Blocked: true, Message: msg}
			}
			notes = append(notes, "[PostToolUse hook warning] "+msg)
		} else if msg != "" && event == HookPostToolUse {
			notes = append(notes, "[hook] "+msg)
		}
	}
	return HookOutcome{Message: strings.Join(notes, "\n")}
}
