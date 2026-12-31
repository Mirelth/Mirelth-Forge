package tools

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Mirelth/Mirelth-Forge/internal/computeruse"
	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/diff"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
)

// MarkTainted flags the current session as having ingested untrusted external data.
func (g *Guard) MarkTainted(source string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.tainted = true
	if g.taintSource == "" {
		g.taintSource = source
	}
	g.mu.Unlock()
}

// IsTainted reports whether untrusted external data has been ingested.
func (g *Guard) IsTainted() (bool, string) {
	if g == nil {
		return false, ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.tainted, g.taintSource
}

// ResetTaint clears the session taint flag (e.g. on /clear or new session).
func (g *Guard) ResetTaint() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.tainted = false
	g.taintSource = ""
	g.mu.Unlock()
}

// duplicateGuardMode reads FORGE_DUP_GUARD: off | readonly (default) | all.
func duplicateGuardMode() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_DUP_GUARD"))) {
	case "off", "false", "0", "no":
		return "off"
	case "all", "block":
		return "all"
	default:
		return "readonly"
	}
}

const (
	readOnlySigPrefix = "ro\x00"
	mutatingSigPrefix = "rw\x00"
)

// noteCallSignature counts identical (tool, arguments) calls inside the current
// turn. Read-only signatures are tracked separately from mutating ones so a
// successful mutation can reset stale read-only counts without clearing
// repeated-call detection for mutating tools. Returns the new count so callers
// can warn or block.
func (g *Guard) noteCallSignature(sig string, readOnly bool) int {
	key := mutatingSigPrefix + sig
	if readOnly {
		key = readOnlySigPrefix + sig
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.turnCallSigs == nil {
		g.turnCallSigs = map[string]int{}
	}
	g.turnCallSigs[key]++
	return g.turnCallSigs[key]
}

// resetReadOnlyCallSignatures clears read-only signature counts after a
// successful mutating tool call so later reads are not blocked by stale repeats.
func (g *Guard) resetReadOnlyCallSignatures() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for key := range g.turnCallSigs {
		if strings.HasPrefix(key, readOnlySigPrefix) {
			delete(g.turnCallSigs, key)
		}
	}
}

func toolCallSignature(name string, args map[string]any) string {
	b, err := json.Marshal(args)
	if err != nil {
		return name + "\x00" + fmt.Sprint(args)
	}
	return name + "\x00" + string(b)
}

func (g *Guard) recordAudit(entry security.AuditEntry) {
	if g == nil || g.Audit == nil {
		return
	}
	if g.SessionMeta != nil {
		entry.SessionID, entry.Branch = g.SessionMeta()
	}
	_ = g.Audit.Record(entry)
}

// authorizeComputerUse performs the one-time per-session consent for desktop
// automation. Subsequent computer_* calls are covered by a session-scoped
// "computer:*" allow rule (unless --approval all keeps asking).
func (g *Guard) authorizeComputerUse(name string) bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	authorized, denied := g.computerAuthorized, g.computerDenied
	g.mu.Unlock()
	if authorized {
		return true
	}
	if denied {
		// A single "no" disables desktop control for the rest of the session so
		// a retrying agent cannot spam the consent dialog.
		return false
	}
	if g.Cfg != nil && g.Cfg.ComputerUseConfirm == config.ComputerConfirmAlways {
		// Per-action mode: skip the session dialog and let the normal approval
		// flow ask for every screen capture / input action. Pure enumeration
		// (displays/windows) stays allowed because it exposes no pixels.
		g.mu.Lock()
		g.computerAuthorized = true
		g.mu.Unlock()
		if g.Policy != nil {
			g.Policy.Remember(security.ApprovalRule{
				Tool:    "computer_action",
				Pattern: "*",
				Label:   "computer:ask",
				Scope:   security.ScopeSession,
				Effect:  security.EffectAsk,
			})
		}
		return true
	}
	if g.Policy != nil && g.Policy.Mode() == config.ApprovalNever {
		g.mu.Lock()
		g.computerAuthorized = true
		g.mu.Unlock()
		return true
	}
	if g.Confirm == nil {
		return false
	}
	op := computerToolOps[name]
	if op == "" {
		op = name
	}
	choice := g.confirm(ApprovalPrompt{
		ToolName: "computer_use",
		Detail:   op,
		Preview: "授予 Forge 本会话的桌面控制能力？\n\n" +
			"• 截屏会发送给当前模型服务商并进入模型上下文（含其他窗口、通知、敏感信息）\n" +
			"• 鼠标/键盘操作可能触发不可逆的外部动作\n\n" +
			"按 y 允许本会话；按 n 拒绝（本会话不再询问，重启后可重新授权）。",
	})
	if choice == ChoiceNo {
		g.mu.Lock()
		g.computerDenied = true
		g.mu.Unlock()
		return false
	}
	g.mu.Lock()
	g.computerAuthorized = true
	g.mu.Unlock()
	if g.Policy != nil {
		g.Policy.Remember(security.ApprovalRule{
			Tool:    "computer",
			Pattern: "*",
			Label:   "computer:*",
			Scope:   security.ScopeSession,
		})
	}
	return true
}

// auditTarget extracts a redacted, truncated target (path / command / URL / query)
// from tool arguments so audit.jsonl and downstream observers can attribute a
// tool call to the file, command, or resource it touched.
func auditTarget(name string, args map[string]any) string {
	var raw string
	switch name {
	case "bash":
		raw, _ = strArg(args, "command")
	case "read_file", "write_file", "edit_file", "multi_edit", "list_dir", "apply_patch", "diagnostics", "lsp_definition", "lsp_references", "lsp_hover", "lsp_symbols", "lsp_workspace_symbol", "lsp_call_hierarchy", "lsp_implementation", "lsp_type_definition", "lsp_prepare_rename", "lsp_rename", "lsp_code_action":
		raw, _ = strArg(args, "path")
	case "glob", "grep":
		pat, _ := strArg(args, "pattern")
		p, _ := strArg(args, "path")
		raw = strings.TrimSpace(pat + " " + p)
	case "web_fetch":
		raw, _ = strArg(args, "url")
	case "web_search":
		raw, _ = strArg(args, "query")
	case "memory_search":
		raw, _ = strArg(args, "query")
	case "memory_save":
		raw, _ = strArg(args, "content")
	case "spawn_agent":
		raw, _ = strArg(args, "task")
	case "computer_screenshot":
		if region, ok := args["region"].(map[string]any); ok && len(region) > 0 {
			raw = fmt.Sprintf("region %d,%d %dx%d", intArg(region, "x", 0), intArg(region, "y", 0), intArg(region, "width", 0), intArg(region, "height", 0))
		} else {
			raw = "full screen"
		}
	case "computer_move", "computer_click":
		button, _ := strArg(args, "button")
		raw = fmt.Sprintf("%d,%d %s", intArg(args, "x", 0), intArg(args, "y", 0), strings.TrimSpace(button))
	case "computer_drag":
		raw = fmt.Sprintf("%d,%d -> %d,%d", intArg(args, "from_x", 0), intArg(args, "from_y", 0), intArg(args, "to_x", 0), intArg(args, "to_y", 0))
	case "computer_type":
		// Never persist the typed content (it may be a password or secret).
		text, _ := strArg(args, "text")
		raw = fmt.Sprintf("[typed %d chars]", utf8.RuneCountInString(text))
	case "computer_displays":
		raw = "list displays"
	case "computer_windows":
		filter, _ := strArg(args, "filter")
		raw = "list windows " + strings.TrimSpace(filter)
	case "computer_ui_tree":
		raw = fmt.Sprintf("ui tree max=%d", intArg(args, "max", computeruse.DefaultUITreeMaxControls))
	case "computer_act":
		if steps, ok := args["steps"].([]any); ok {
			raw = fmt.Sprintf("composite %d steps", len(steps))
		} else {
			raw = "composite"
		}
	case "computer_program":
		code, _ := strArg(args, "code")
		raw = fmt.Sprintf("[program %d chars]", utf8.RuneCountInString(code))
	case "computer_focus":
		raw, _ = strArg(args, "window")
	case "computer_key":
		raw, _ = strArg(args, "key")
	case "computer_scroll":
		direction, _ := strArg(args, "direction")
		raw = fmt.Sprintf("%s x%d", strings.TrimSpace(direction), intArg(args, "amount", 3))
	default:
		if p, ok := strArg(args, "path"); ok {
			raw = p
		}
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if redacted, _ := security.RedactSecrets(raw); redacted != "" {
		raw = redacted
	}
	if trunc, cut := textutil.TruncateRunes(raw, 300); cut {
		return trunc + "…"
	}
	return raw
}

func (g *Guard) ensureConfirmMu() *sync.Mutex {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.confirmMu == nil {
		g.confirmMu = &sync.Mutex{}
	}
	return g.confirmMu
}

func (g *Guard) confirm(req ApprovalPrompt) ApprovalChoice {
	if g == nil || g.Confirm == nil {
		return ChoiceNo
	}
	mu := g.ensureConfirmMu()
	mu.Lock()
	defer mu.Unlock()
	return g.Confirm(req)
}

func BuildDiffPreview(cwd, toolName string, args map[string]any) (detail string, preview string) {
	switch toolName {
	case "bash":
		cmd, _ := strArg(args, "command")
		return cmd, "$ " + cmd
	case "write_file":
		target, _ := strArg(args, "path")
		content, _ := strArg(args, "content")
		oldText := ""
		if abs, err := security.ResolveWithin(cwd, target); err == nil {
			if raw, err := os.ReadFile(abs); err == nil {
				oldText = string(raw)
			}
		}
		u := diff.Unified(target, oldText, content, 2)
		if u == "" {
			return target, "(无内容变化)"
		}
		return target, diff.Colorize(u)
	case "edit_file":
		target, _ := strArg(args, "path")
		oldStr, _ := strArg(args, "old_str")
		newStr, _ := strArg(args, "new_str")
		startAnchor, _ := strArg(args, "start_anchor")
		endAnchor, _ := strArg(args, "end_anchor")
		if abs, err := security.ResolveWithin(cwd, target); err == nil {
			if raw, err := os.ReadFile(abs); err == nil {
				var upd, errMsg string
				if strings.TrimSpace(startAnchor) != "" {
					upd, _, errMsg = computeAnchorEditResult(string(raw), startAnchor, endAnchor, newStr)
				} else {
					upd, _, errMsg = computeEditResult(string(raw), oldStr, newStr, boolArg(args, "replace_all"))
				}
				if errMsg == "" {
					if u := diff.Unified(target, string(raw), upd, 2); u != "" {
						return target, diff.Colorize(u)
					}
				}
			}
		}
		if strings.TrimSpace(startAnchor) != "" {
			return target, diff.Colorize(fmt.Sprintf("--- a/%s\n+++ b/%s\n@@ %s..%s @@\n+%s", target, target, startAnchor, endAnchor, newStr))
		}
		return target, diff.Colorize(fmt.Sprintf("--- a/%s\n+++ b/%s\n-%s\n+%s", target, target, oldStr, newStr))
	case "multi_edit":
		target, _ := strArg(args, "path")
		edits, parseErr := parseMultiEditItems(args["edits"])
		if parseErr == "" {
			if abs, err := security.ResolveWithin(cwd, target); err == nil {
				if raw, err := os.ReadFile(abs); err == nil {
					if upd, _, errMsg := computeMultiEditResult(string(raw), edits); errMsg == "" {
						if u := diff.Unified(target, string(raw), upd, 2); u != "" {
							return target, diff.Colorize(u)
						}
					}
				}
			}
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "--- a/%s\n+++ b/%s\n", target, target)
		for _, item := range edits {
			fmt.Fprintf(&sb, "-%s\n+%s\n", item.OldStr, item.NewStr)
		}
		return target, diff.Colorize(sb.String())
	case "apply_patch":
		patch, _ := strArg(args, "patch")
		return "patch", diff.Colorize(patch)
	case "spawn_agent":
		if task, _ := strArg(args, "task"); strings.TrimSpace(task) != "" {
			role, _ := strArg(args, "role")
			if role == "" {
				role = "explorer"
			}
			return role, fmt.Sprintf("role=%s\n%s", role, task)
		}
		if list, ok := args["tasks"].([]any); ok {
			defaultRole, _ := strArg(args, "role")
			if defaultRole == "" {
				defaultRole = "explorer"
			}
			var lines []string
			for i, item := range list {
				switch v := item.(type) {
				case string:
					lines = append(lines, fmt.Sprintf("#%d [%s] %s", i+1, defaultRole, v))
				case map[string]any:
					r, _ := v["role"].(string)
					if r == "" {
						r = defaultRole
					}
					t, _ := v["task"].(string)
					lines = append(lines, fmt.Sprintf("#%d [%s] %s", i+1, r, t))
				}
			}
			return fmt.Sprintf("%d subagents", len(lines)), strings.Join(lines, "\n")
		}
		return "spawn_agent", ""
	case "computer_screenshot":
		region, _ := args["region"].(map[string]any)
		if len(region) > 0 {
			detail := fmt.Sprintf("区域截图 %d,%d %dx%d", intArg(region, "x", 0), intArg(region, "y", 0), intArg(region, "width", 0), intArg(region, "height", 0))
			return detail, detail
		}
		return "全屏截图", "截取主显示器当前画面"
	case "computer_move":
		return fmt.Sprintf("(%d,%d)", intArg(args, "x", 0), intArg(args, "y", 0)), fmt.Sprintf("移动鼠标到 (%d,%d)", intArg(args, "x", 0), intArg(args, "y", 0))
	case "computer_click":
		button, _ := strArg(args, "button")
		if button == "" {
			button = "left"
		}
		detail := fmt.Sprintf("(%d,%d) %s ×%d", intArg(args, "x", 0), intArg(args, "y", 0), button, intArg(args, "count", 1))
		return detail, "鼠标点击 " + detail
	case "computer_drag":
		detail := fmt.Sprintf("(%d,%d) → (%d,%d)", intArg(args, "from_x", 0), intArg(args, "from_y", 0), intArg(args, "to_x", 0), intArg(args, "to_y", 0))
		return detail, "鼠标拖拽 " + detail
	case "computer_type":
		text, _ := strArg(args, "text")
		preview := text
		if trunc, cut := textutil.TruncateRunes(preview, 400); cut {
			preview = trunc + "…"
		}
		return fmt.Sprintf("输入 %d 字符", utf8.RuneCountInString(text)), "将输入以下文本：\n" + preview
	case "computer_displays":
		return "显示器列表", "枚举所有显示器"
	case "computer_windows":
		filter, _ := strArg(args, "filter")
		return strings.TrimSpace(filter), "枚举可见窗口 " + strings.TrimSpace(filter)
	case "computer_focus":
		window, _ := strArg(args, "window")
		return window, "置前窗口 " + window
	case "computer_key":
		key, _ := strArg(args, "key")
		return key, "发送按键 " + key
	case "computer_scroll":
		direction, _ := strArg(args, "direction")
		detail := fmt.Sprintf("%s ×%d", direction, intArg(args, "amount", 3))
		return detail, "滚轮滚动 " + detail
	case "lsp_rename":
		p, _ := strArg(args, "path")
		newName, _ := strArg(args, "new_name")
		detail := fmt.Sprintf("%s:%d:%d → %s", p, intArg(args, "line", 1), intArg(args, "character", 1), newName)
		return detail, "LSP 重命名符号：" + detail
	case "lsp_code_action":
		p, _ := strArg(args, "path")
		idx := intArg(args, "apply_index", 0)
		if idx > 0 {
			detail := fmt.Sprintf("%s (apply_index=%d)", p, idx)
			return detail, "应用 LSP code action：" + detail
		}
		return p, ""
	default:
		p, _ := strArg(args, "path")
		if p == "" {
			p = toolName
		}
		return p, ""
	}
}
