package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Mirelth/Mirelth-Forge/internal/browser"
	"github.com/Mirelth/Mirelth-Forge/internal/computeruse"
	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/diff"
	"github.com/Mirelth/Mirelth-Forge/internal/lsp"
	"github.com/Mirelth/Mirelth-Forge/internal/mcpext"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/snapshot"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

type ApprovalChoice string

const (
	ChoiceYes     ApprovalChoice = "yes"
	ChoiceNo      ApprovalChoice = "no"
	ChoiceAlways  ApprovalChoice = "always"  // session
	ChoicePersist ApprovalChoice = "persist" // save permanently to permissions.json
)

type ApprovalPrompt struct {
	ToolName string
	Detail   string
	Preview  string // colored unified diff or command
	Rule     *security.ApprovalRule
}

type ConfirmFunc func(req ApprovalPrompt) ApprovalChoice

// TurnTrajectoryMetrics captures fine-grained tool execution efficiency and
// security telemetry for the current turn (used by Eval and Observability).
type TurnTrajectoryMetrics struct {
	ToolCalls          int
	ToolErrors         int
	DuplicateReads     int
	TaintedEscalations int
	RedactedSecrets    int
}

type Guard struct {
	mu                  sync.Mutex
	Cfg                 *config.Config
	Policy              *security.Policy
	Audit               *security.AuditLogger
	SessionMeta         func() (sessionID, branch string)
	Snapshots           *snapshot.Store
	Locks               *synth.FileLockManager
	rwBarrier           sync.RWMutex
	confirmMu           *sync.Mutex
	Confirm             ConfirmFunc
	OnSnapshot          func(snap *snapshot.Snapshot)
	OnShellOutput       func(line string)
	Tasks               *TaskManager
	Todos               *TodoStore
	Outputs             *OutputStore
	Files               *FileReadTracker
	steerMu             sync.Mutex
	steerQueue          []string
	tainted             bool
	taintSource         string
	turnReadPaths       map[string]int
	turnCallSigs        map[string]int
	goal                string
	revealed            map[string]bool
	revealPending       bool
	turnMetrics         TurnTrajectoryMetrics
	consecutiveErrTool  string
	consecutiveErrCount int
	SubagentRunner      func(ctx context.Context, prompts []string) ([]string, error)
	JudgeGoal           func(ctx context.Context, goal string) (bool, string, error)
	AskUser             AskUserFunc
	SubagentDispatch    func(ctx context.Context, tasks []team.SubagentTask) ([]team.SubagentResult, error)
	AnalyzeImage        func(ctx context.Context, path, question string) (string, error)
	TeamBoard           *team.Board
	LastSnapshot        int
	Computer            *computeruse.Session
	Browser             *browser.Session
	computerAuthorized  bool
	computerDenied      bool
	goalBlocked         bool
	goalBlockReason     string
	cmdObs              []CommandObservation
	workspaceMutations  int
}

// CommandObservation records one executed shell/script command so the goal
// evaluator can audit real exit codes and output instead of trusting the model.
type CommandObservation struct {
	Tool       string    `json:"tool"`
	Command    string    `json:"command"`
	ExitCode   int       `json:"exitCode"`
	OutputTail string    `json:"outputTail,omitempty"`
	At         time.Time `json:"at"`
}

func (g *Guard) ResetLastSnapshot() {
	g.mu.Lock()
	g.LastSnapshot = 0
	g.turnReadPaths = map[string]int{}
	g.turnCallSigs = map[string]int{}
	g.turnMetrics = TurnTrajectoryMetrics{}
	g.consecutiveErrTool = ""
	g.consecutiveErrCount = 0
	g.mu.Unlock()
}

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

// TrajectorySnapshot returns the trajectory metrics collected during the current turn.
func (g *Guard) TrajectorySnapshot() TurnTrajectoryMetrics {
	if g == nil {
		return TurnTrajectoryMetrics{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.turnMetrics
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

// noteCallSignature counts identical (tool, arguments) calls inside the current
// turn. Returns the new count so callers can warn or block.
func (g *Guard) noteCallSignature(sig string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.turnCallSigs == nil {
		g.turnCallSigs = map[string]int{}
	}
	g.turnCallSigs[sig]++
	return g.turnCallSigs[sig]
}

func toolCallSignature(name string, args map[string]any) string {
	b, err := json.Marshal(args)
	if err != nil {
		return name + "\x00" + fmt.Sprint(args)
	}
	return name + "\x00" + string(b)
}

// SetGoal stores the session goal used by the goal tool. Setting a goal (even
// an empty one, via clear) also clears the blocked state.
func (g *Guard) SetGoal(goal string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.goal = strings.TrimSpace(goal)
	g.goalBlocked = false
	g.goalBlockReason = ""
	g.mu.Unlock()
}

// Goal returns the current session goal (empty when unset).
func (g *Guard) Goal() string {
	if g == nil {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.goal
}

// SetGoalBlocked marks the session goal as blocked and records why. Automatic
// continuation stops until the goal is set again or cleared.
func (g *Guard) SetGoalBlocked(reason string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.goalBlocked = true
	g.goalBlockReason = strings.TrimSpace(reason)
	g.mu.Unlock()
}

// GoalBlocked reports the blocked flag and its recorded reason.
func (g *Guard) GoalBlocked() (bool, string) {
	if g == nil {
		return false, ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.goalBlocked, g.goalBlockReason
}

// RecordCommandObservation stores the exit code and output tail of a shell or
// script tool call for the goal evaluator's evidence bundle.
func (g *Guard) RecordCommandObservation(obs CommandObservation) {
	if g == nil {
		return
	}
	obs.Command = strings.TrimSpace(obs.Command)
	if obs.Command == "" {
		return
	}
	if trunc, ok := textutil.TruncateBytes(strings.TrimSpace(obs.OutputTail), 700); ok {
		obs.OutputTail = trunc + "…"
	}
	if obs.At.IsZero() {
		obs.At = time.Now()
	}
	g.mu.Lock()
	g.cmdObs = append(g.cmdObs, obs)
	if len(g.cmdObs) > 8 {
		g.cmdObs = append([]CommandObservation(nil), g.cmdObs[len(g.cmdObs)-8:]...)
	}
	g.mu.Unlock()
}

// RecentCommandObservations returns up to n most recent observations, oldest
// first.
func (g *Guard) RecentCommandObservations(n int) []CommandObservation {
	if g == nil || n <= 0 {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	start := len(g.cmdObs) - n
	if start < 0 {
		start = 0
	}
	return append([]CommandObservation(nil), g.cmdObs[start:]...)
}

// WorkspaceMutations counts successful write/edit/patch operations; it is part
// of the goal loop's progress fingerprint.
func (g *Guard) WorkspaceMutations() int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.workspaceMutations
}

// recordCommandObservation parses the tool result's [exit N] header and keeps a
// bounded tail of the output.
func (g *Guard) recordCommandObservation(name string, args map[string]any, res *synth.ToolResult) {
	command, _ := strArg(args, "command")
	if name == "run_code" {
		lang, _ := strArg(args, "language")
		command = fmt.Sprintf("run_code(%s)", strings.TrimSpace(lang))
	}
	if strings.TrimSpace(command) == "" {
		return
	}
	content := res.Content
	exit := -1
	if strings.HasPrefix(content, "[exit ") {
		if idx := strings.IndexByte(content, ']'); idx > len("[exit ") {
			if n, err := strconv.Atoi(strings.TrimSpace(content[len("[exit "):idx])); err == nil {
				exit = n
			}
			if nl := strings.IndexByte(content, '\n'); nl >= 0 {
				content = content[nl+1:]
			} else {
				content = ""
			}
		}
	} else if !res.IsError {
		exit = 0
	}
	g.RecordCommandObservation(CommandObservation{
		Tool:       name,
		Command:    command,
		ExitCode:   exit,
		OutputTail: content,
	})
}

// RevealTool marks an optional tool as discovered; the engine advertises it
// from the next turn on.
func (g *Guard) RevealTool(name string) {
	if g == nil || name == "" {
		return
	}
	g.mu.Lock()
	if g.revealed == nil {
		g.revealed = map[string]bool{}
	}
	if !g.revealed[name] {
		g.revealed[name] = true
		g.revealPending = true
	}
	g.mu.Unlock()
}

// RevealedTools returns a snapshot of discovered optional tools.
func (g *Guard) RevealedTools() []string {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, 0, len(g.revealed))
	for name := range g.revealed {
		out = append(out, name)
	}
	return out
}

// TakeRevealPending reports whether new tools were discovered since the last
// agent rebuild.
func (g *Guard) TakeRevealPending() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	pending := g.revealPending
	g.revealPending = false
	return pending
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
	case "read_file", "write_file", "edit_file", "list_dir", "apply_patch", "diagnostics", "lsp_definition", "lsp_references", "lsp_hover", "lsp_symbols":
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

func (g *Guard) LastSnapshotID() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.LastSnapshot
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

// PushSteer enqueues a live mid-turn user steering instruction.
func (g *Guard) PushSteer(msg string) {
	if g == nil || strings.TrimSpace(msg) == "" {
		return
	}
	g.steerMu.Lock()
	g.steerQueue = append(g.steerQueue, strings.TrimSpace(msg))
	g.steerMu.Unlock()
}

// DrainSteer consumes and returns all pending mid-turn steering instructions.
func (g *Guard) DrainSteer() []string {
	if g == nil {
		return nil
	}
	g.steerMu.Lock()
	defer g.steerMu.Unlock()
	if len(g.steerQueue) == 0 {
		return nil
	}
	out := append([]string(nil), g.steerQueue...)
	g.steerQueue = nil
	return out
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
		if abs, err := security.ResolveWithin(cwd, target); err == nil {
			if raw, err := os.ReadFile(abs); err == nil {
				upd, _, errMsg := computeEditResult(string(raw), oldStr, newStr, boolArg(args, "replace_all"))
				if errMsg == "" {
					if u := diff.Unified(target, string(raw), upd, 2); u != "" {
						return target, diff.Colorize(u)
					}
				}
			}
		}
		return target, diff.Colorize(fmt.Sprintf("--- a/%s\n+++ b/%s\n-%s\n+%s", target, target, oldStr, newStr))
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
	default:
		p, _ := strArg(args, "path")
		if p == "" {
			p = toolName
		}
		return p, ""
	}
}

type guardedTool struct {
	inner    synth.Tool
	readOnly bool
	guard    *Guard
}

func (g *guardedTool) Name() string                { return g.inner.Name() }
func (g *guardedTool) Description() string         { return g.inner.Description() }
func (g *guardedTool) Parameters() json.RawMessage { return g.inner.Parameters() }

func spawnAgentIsReadOnly(guard *Guard, args map[string]any) bool {
	if guard == nil || guard.Cfg == nil {
		return false
	}
	cfg := guard.Cfg
	roles := team.LoadRoles(cfg.Cwd, cfg.DataDir)
	roleReadOnly := func(r, resumeID string) bool {
		key := strings.ToLower(strings.TrimSpace(r))
		if key == "" && strings.TrimSpace(resumeID) != "" {
			if guard.TeamBoard != nil {
				if pw, ok := guard.TeamBoard.WorkerByNameOrID(resumeID); ok && pw.Role != "" {
					key = strings.ToLower(strings.TrimSpace(pw.Role))
				}
			}
			if key == "" {
				return false
			}
		}
		if key == "" {
			key = "explorer"
		}
		spec, ok := roles[key]
		if !ok {
			spec = roles["explorer"]
		}
		return spec.ReadOnly
	}
	defaultRole, _ := strArg(args, "role")
	defaultResume, _ := strArg(args, "resume_id")
	hasAny := false
	if single, _ := strArg(args, "task"); strings.TrimSpace(single) != "" {
		hasAny = true
		if !roleReadOnly(defaultRole, defaultResume) {
			return false
		}
	}
	if list, ok := args["tasks"].([]any); ok {
		for _, item := range list {
			switch v := item.(type) {
			case string:
				if strings.TrimSpace(v) != "" {
					hasAny = true
					if !roleReadOnly(defaultRole, "") {
						return false
					}
				}
			case map[string]any:
				if t, _ := v["task"].(string); strings.TrimSpace(t) != "" {
					hasAny = true
					r, _ := v["role"].(string)
					if r == "" {
						r = defaultRole
					}
					resID, _ := v["resume_id"].(string)
					if !roleReadOnly(r, resID) {
						return false
					}
				}
			}
		}
	}
	if !hasAny {
		return roleReadOnly(defaultRole, defaultResume)
	}
	return true
}

func (g *guardedTool) isEffectiveReadOnly(args map[string]any) bool {
	if g.inner.Name() == "spawn_agent" {
		return spawnAgentIsReadOnly(g.guard, args)
	}
	if g.readOnly {
		return true
	}
	if g.inner.Name() == "bash" {
		cmd, _ := strArg(args, "command")
		return security.BashReadOnlyInCwd(cmd, g.guard.Cfg.Cwd)
	}
	return false
}

func isUntrustedSourceTool(name string) bool {
	return name == "web_fetch" || name == "web_search" || strings.HasPrefix(name, "browser_") || strings.HasPrefix(name, "mcp__")
}

func isExfilSensitiveTool(name string, args map[string]any, effReadOnly bool) bool {
	if name == "web_fetch" || name == "write_file" || name == "edit_file" || name == "apply_patch" {
		return true
	}
	if name == "bash" && !effReadOnly {
		return true
	}
	if name == "bash" && boolArg(args, "network") {
		return true
	}
	return false
}

func (g *guardedTool) Execute(ctx context.Context, raw json.RawMessage) (*synth.ToolResult, error) {
	startTime := time.Now()
	args := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &args)
	}
	name := g.inner.Name()
	effReadOnly := g.isEffectiveReadOnly(args)
	tainted, taintSrc := g.guard.IsTainted()

	if g.guard != nil {
		g.guard.mu.Lock()
		g.guard.turnMetrics.ToolCalls++
		if name == "read_file" {
			if p, _ := strArg(args, "path"); p != "" {
				if g.guard.turnReadPaths == nil {
					g.guard.turnReadPaths = map[string]int{}
				}
				g.guard.turnReadPaths[p]++
				if g.guard.turnReadPaths[p] > 1 {
					g.guard.turnMetrics.DuplicateReads++
				}
			}
		}
		g.guard.mu.Unlock()
	}

	// 0.5 Duplicate-call guard: identical tool+arguments repeated in one turn is
	// almost always a loop. Read-only repeats are refused after two runs;
	// mutating tools get a warning so "edit then re-run tests" still works.
	dupCount := g.guard.noteCallSignature(toolCallSignature(name, args))
	dupMode := duplicateGuardMode()
	dupBlocked := dupMode != "off" && dupCount >= 3 && (effReadOnly || dupMode == "all")
	if dupBlocked {
		msg := fmt.Sprintf("已阻止本次 %s 调用：本回合已用相同参数执行过 %d 次。请复用上一次的结果，或改变参数/查询范围后再试。", name, dupCount-1)
		g.guard.recordAudit(security.AuditEntry{
			Tool: name, Target: auditTarget(name, args), ReadOnly: effReadOnly,
			Decision: "duplicate_blocked", IsError: true,
		})
		return synth.NewToolErrorResult(msg), nil
	}

	// 1. Plan/Build Mode Gate
	if g.guard.Cfg.Mode == config.ModePlan && !effReadOnly {
		g.guard.recordAudit(security.AuditEntry{
			Tool: name, Target: auditTarget(name, args), ReadOnly: effReadOnly, Tainted: tainted,
			Decision: "plan_blocked", IsError: true, DurationMs: time.Since(startTime).Milliseconds(),
		})
		return synth.NewToolErrorResult(fmt.Sprintf(
			"当前处于 Plan（只读规划）模式，禁止执行写操作或有副作用命令 %s。请先向用户说明计划，并让用户执行 /build 切换到 Build 模式后再修改。",
			name,
		)), nil
	}

	// 1.5 One-time desktop-control consent for computer_* tools.
	if isComputerTool(name) && g.guard.Computer != nil {
		if !g.guard.authorizeComputerUse(name) {
			g.guard.recordAudit(security.AuditEntry{
				Tool: name, Target: auditTarget(name, args), ReadOnly: effReadOnly, Tainted: tainted,
				Decision: "computer_denied", IsError: true, DurationMs: time.Since(startTime).Milliseconds(),
			})
			return synth.NewToolErrorResult("用户未授权本会话的桌面控制（computer-use）。本会话已禁用该能力；请勿重试，改为说明需求并让用户重启后通过 /setup 或 --computer-use 授权。"), nil
		}
	}

	// 2. 3-state Approval check (Deny > Ask > Allow) + Taint escalation
	approvalReadOnly := g.readOnly
	if name == "spawn_agent" {
		approvalReadOnly = effReadOnly
	}
	decision, matched := g.guard.Policy.Evaluate(name, args, approvalReadOnly)
	taintEscalated := false
	if decision == security.DecisionAllow && tainted &&
		g.guard.Policy.Mode() != config.ApprovalNever &&
		isExfilSensitiveTool(name, args, effReadOnly) {
		decision = security.DecisionAsk
		taintEscalated = true
		g.guard.mu.Lock()
		g.guard.turnMetrics.TaintedEscalations++
		g.guard.mu.Unlock()
	}

	ruleLabel := ""
	if matched != nil {
		ruleLabel = matched.Label
	}
	decisionLabel := "allow"
	userChoiceStr := ""
	if decision == security.DecisionDeny {
		decisionLabel = "deny"
		label := name
		if ruleLabel != "" {
			label = ruleLabel
		}
		g.guard.recordAudit(security.AuditEntry{
			Tool: name, Target: auditTarget(name, args), ReadOnly: effReadOnly, Tainted: tainted,
			Decision: decisionLabel, Rule: label, IsError: true, DurationMs: time.Since(startTime).Milliseconds(),
		})
		return synth.NewToolErrorResult("权限黑名单规则拒绝了工具调用：" + label), nil
	} else if decision == security.DecisionAsk {
		decisionLabel = "ask"
		detail, preview := BuildDiffPreview(g.guard.Cfg.Cwd, name, args)
		if taintEscalated {
			preview = fmt.Sprintf("[污点安全升级] 本会话已读取外部不可信数据源（%s），为防间接 Prompt 注入外泄已强制要求人工确认。\n%s", taintSrc, preview)
		}
		rule := security.RuleFor(name, args)
		choice := ChoiceNo
		if g.guard.Confirm != nil {
			choice = g.guard.confirm(ApprovalPrompt{
				ToolName: name,
				Detail:   detail,
				Preview:  preview,
				Rule:     rule,
			})
		}
		userChoiceStr = string(choice)
		switch choice {
		case ChoiceNo:
			g.guard.recordAudit(security.AuditEntry{
				Tool: name, Target: auditTarget(name, args), ReadOnly: effReadOnly, Tainted: tainted,
				Decision: decisionLabel, Rule: ruleLabel, UserChoice: userChoiceStr,
				IsError: true, DurationMs: time.Since(startTime).Milliseconds(),
			})
			return synth.NewToolErrorResult("用户拒绝了此工具调用。不要假定它已执行，请说明或换一种方式。"), nil
		case ChoiceAlways:
			if rule != nil && !taintEscalated {
				g.guard.Policy.Remember(*rule)
			}
		case ChoicePersist:
			if rule != nil && !taintEscalated {
				g.guard.Policy.Remember(*rule)
				_ = security.SavePersistentRule(*g.guard.Cfg, security.ScopeProject, *rule)
			}
		}
	}

	// 2.5 PreToolUse Hooks (global + SHA-256 trusted project hooks.json)
	if g.guard != nil && g.guard.Cfg != nil {
		if pre := RunToolHooks(ctx, *g.guard.Cfg, HookPreToolUse, name, args, ""); pre.Blocked {
			g.guard.recordAudit(security.AuditEntry{
				Tool: name, Target: auditTarget(name, args), ReadOnly: effReadOnly, Tainted: tainted,
				Decision: "hook_blocked", Rule: ruleLabel, UserChoice: userChoiceStr,
				IsError: true, DurationMs: time.Since(startTime).Milliseconds(),
			})
			return synth.NewToolErrorResult("PreToolUse hook 拦截了工具 " + name + "：" + pre.Message), nil
		}
	}

	// 3. Acquire lock BEFORE creating snapshot so parallel workers never snapshot half-written state.
	// Lock order invariant: always rwBarrier -> Locks (path writes take RLock + path lock; global ops take WLock).
	if !effReadOnly && g.guard.Locks != nil {
		if name == "write_file" || name == "edit_file" {
			g.guard.rwBarrier.RLock()
			defer g.guard.rwBarrier.RUnlock()
			if target, _ := strArg(args, "path"); target != "" {
				if abs, err := security.ResolveWithin(g.guard.Cfg.Cwd, target); err == nil {
					g.guard.Locks.Acquire(abs)
					defer g.guard.Locks.Release(abs)
				}
			}
		} else {
			g.guard.rwBarrier.Lock()
			defer g.guard.rwBarrier.Unlock()
		}
	}

	if snapshot.ShouldSnapshot(name, args) && g.guard.Snapshots != nil {
		detail, _ := BuildDiffPreview(g.guard.Cfg.Cwd, name, args)
		label := strings.TrimSpace(name + " " + detail)
		if trunc, ok := textutil.TruncateRunes(label, 60); ok {
			label = trunc
		}
		if snap, err := g.guard.Snapshots.Create(label); err == nil && snap != nil {
			g.guard.mu.Lock()
			g.guard.LastSnapshot = snap.ID
			g.guard.mu.Unlock()
			if g.guard.OnSnapshot != nil {
				g.guard.OnSnapshot(snap)
			}
		}
	}

	res, err := g.inner.Execute(ctx, raw)
	if isUntrustedSourceTool(name) && err == nil && res != nil && !res.IsError {
		g.guard.MarkTainted(name)
		if strings.HasPrefix(name, "mcp__") && !strings.Contains(res.Content, "<untrusted-data ") {
			res.Content = security.WrapUntrustedData(name, res.Content)
		}
	}
	redactedHits := 0
	if res != nil && res.Content != "" {
		res.Content, redactedHits = security.RedactSecrets(res.Content)
		if redactedHits > 0 && g.guard != nil {
			g.guard.mu.Lock()
			g.guard.turnMetrics.RedactedSecrets += redactedHits
			g.guard.mu.Unlock()
		}
	}
	if g.guard != nil && res != nil && err == nil {
		switch name {
		case "bash", "run_code":
			if !boolArg(args, "background") {
				g.guard.recordCommandObservation(name, args, res)
			}
		case "write_file", "edit_file", "apply_patch":
			if !res.IsError {
				g.guard.mu.Lock()
				g.guard.workspaceMutations++
				g.guard.mu.Unlock()
			}
		}
	}
	if err == nil && res != nil && !res.IsError && (name == "write_file" || name == "edit_file" || name == "apply_patch") && g.guard != nil && g.guard.Cfg != nil {
		var diagParts []string
		for _, mp := range extractModifiedPaths(name, args) {
			if diag := lsp.AutoDiagnoseIfAvailable(ctx, g.guard.Cfg.Cwd, mp); diag != "" {
				diagParts = append(diagParts, diag)
			}
		}
		if len(diagParts) > 0 {
			res.Content = strings.TrimRight(res.Content, "\n") + "\n\n[LSP 自动诊断]\n" + strings.Join(diagParts, "\n")
		}
	}
	if g.guard != nil && g.guard.Cfg != nil && res != nil {
		if post := RunToolHooks(ctx, *g.guard.Cfg, HookPostToolUse, name, args, res.Content); post.Message != "" {
			res.Content = strings.TrimRight(res.Content, "\n") + "\n\n" + post.Message
		}
	}
	if dupMode != "off" && dupCount >= 2 && !dupBlocked && res != nil {
		res.Content = strings.TrimRight(res.Content, "\n") + fmt.Sprintf(
			"\n\n[重复调用提示] 本回合已第 %d 次用相同参数调用 %s；如无新信息请改用其他策略，避免浪费轮次。", dupCount, name)
	}
	if g.guard != nil && res != nil {
		if steers := g.guard.DrainSteer(); len(steers) > 0 {
			res.Content = strings.TrimRight(res.Content, "\n") +
				"\n\n<user-steering-instruction>\n" +
				strings.Join(steers, "\n---\n") +
				"\n</user-steering-instruction>\n请立即根据用户最新纠偏指令调整后续步骤。"
		}
	}
	isErr := err != nil || (res != nil && res.IsError)
	if g.guard != nil {
		g.guard.mu.Lock()
		if isErr {
			g.guard.turnMetrics.ToolErrors++
			if g.guard.consecutiveErrTool == name {
				g.guard.consecutiveErrCount++
			} else {
				g.guard.consecutiveErrTool = name
				g.guard.consecutiveErrCount = 1
			}
			consec := g.guard.consecutiveErrCount
			g.guard.mu.Unlock()
			if consec >= 2 && res != nil {
				var hint string
				switch name {
				case "edit_file":
					hint = fmt.Sprintf("\n\n[熔断提示] edit_file 已连续失败 %d 次。请先 read_file 核对最新文件内容，或改用 write_file 一次性写入，切勿重复相同的失败匹配。", consec)
				case "bash":
					hint = fmt.Sprintf("\n\n[熔断提示] bash 已连续失败 %d 次。请停止盲目重试，先仔细分析上方报错根因（当前平台 %s；注意 Windows 下 filepath.IsAbs(\"/etc/passwd\") 为 false，需显式拦截前导 '/' 或 '\\'），定位根因后再修改测试。", consec, runtime.GOOS)
				default:
					hint = fmt.Sprintf("\n\n[熔断提示] 工具 %s 已连续失败 %d 次，请停止重复尝试并调整解决策略。", name, consec)
				}
				res.Content = strings.TrimRight(res.Content, "\n") + hint
			}
		} else {
			g.guard.consecutiveErrTool = ""
			g.guard.consecutiveErrCount = 0
			g.guard.mu.Unlock()
		}
	}
	g.guard.recordAudit(security.AuditEntry{
		Tool:         name,
		Target:       auditTarget(name, args),
		ReadOnly:     effReadOnly,
		Tainted:      tainted || isUntrustedSourceTool(name),
		Decision:     decisionLabel,
		Rule:         ruleLabel,
		UserChoice:   userChoiceStr,
		IsError:      isErr,
		RedactedHits: redactedHits,
		DurationMs:   time.Since(startTime).Milliseconds(),
	})
	return res, err
}

func extractModifiedPaths(toolName string, args map[string]any) []string {
	if toolName == "write_file" || toolName == "edit_file" {
		if p, _ := strArg(args, "path"); strings.TrimSpace(p) != "" {
			return []string{p}
		}
		return nil
	}
	if toolName == "apply_patch" {
		patch, _ := strArg(args, "patch")
		seen := map[string]bool{}
		var out []string
		for _, line := range strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n") {
			if strings.HasPrefix(line, "+++ ") {
				p := strings.TrimSpace(strings.TrimPrefix(line, "+++ "))
				p = strings.TrimPrefix(p, "b/")
				if p != "" && p != "/dev/null" && !seen[p] {
					seen[p] = true
					out = append(out, p)
					if len(out) >= 3 {
						break
					}
				}
			}
		}
		return out
	}
	return nil
}

// ReadOnlyTools returns the guarded built-in read-only toolset suitable for
// parallel research subagents (excludes mutating tools and spawn_agent to avoid recursion).
func ReadOnlyTools(cfg *config.Config, guard *Guard) []synth.Tool {
	return ScopedSubagentTools(cfg, guard, cfg.Cwd, true)
}

// EvaluatorReadOnlyTools builds the read-only verification toolset used by the
// goal evaluator. It uses an isolated Guard clone so evaluator lookups are not
// throttled by the agent's duplicate-call guard, do not mutate the agent's turn
// metrics, and cannot trigger write approvals.
func EvaluatorReadOnlyTools(cfg *config.Config, guard *Guard) []synth.Tool {
	if cfg == nil {
		return nil
	}
	subCfg := *cfg
	clone := &Guard{Cfg: &subCfg}
	if guard != nil {
		clone.Policy = guard.Policy
		clone.Confirm = guard.Confirm
		clone.Locks = guard.Locks
		clone.Snapshots = guard.Snapshots
	}
	if clone.Policy == nil {
		clone.Policy = security.NewPolicy(config.ApprovalNever)
	}
	return ScopedSubagentTools(&subCfg, clone, subCfg.Cwd, true)
}

// ScopedSubagentTools constructs the guarded toolset for a subagent operating
// inside targetCwd. When targetCwd is an isolated git worktree (different from
// cfg.Cwd), writes are sandboxed inside that worktree and auto-approved until
// the user explicitly applies the resulting patch back to the main workspace.
func ScopedSubagentTools(cfg *config.Config, guard *Guard, targetCwd string, readOnly bool) []synth.Tool {
	if targetCwd == "" {
		targetCwd = cfg.Cwd
	}
	subCfg := *cfg
	subCfg.Cwd = targetCwd
	if readOnly {
		subCfg.Mode = config.ModePlan
	}
	subGuard := guard
	if targetCwd != cfg.Cwd {
		mode := config.ApprovalWrites
		var inherited []security.ApprovalRule
		var confirm ConfirmFunc
		var onShell func(string)
		var confirmMu *sync.Mutex
		if guard != nil {
			if guard.Policy != nil {
				mode = guard.Policy.Mode()
				inherited = guard.Policy.List()
			}
			confirm = guard.Confirm
			onShell = guard.OnShellOutput
			confirmMu = guard.ensureConfirmMu()
		}
		wtPol := security.NewPolicy(mode)
		for _, r := range inherited {
			wtPol.Remember(r)
		}
		if mode != config.ApprovalAll {
			wtPol.Remember(security.ApprovalRule{
				Tool:    "write",
				Pattern: "**",
				Label:   "write:**",
				Scope:   security.ScopeSession,
			})
		}
		subGuard = &Guard{
			Cfg:           &subCfg,
			Policy:        wtPol,
			Locks:         synth.NewFileLockManager(),
			confirmMu:     confirmMu,
			Confirm:       confirm,
			OnShellOutput: onShell,
		}
	}
	builtins := []*simpleTool{
		newReadFileTool(targetCwd, subGuard),
		newListDirTool(targetCwd),
		newGlobTool(targetCwd),
		newGrepTool(targetCwd, subGuard),
		newRepoMapTool(targetCwd),
		newWebFetchTool(),
		newWebSearchTool(&subCfg),
		newDiagnosticsTool(targetCwd),
		newLSPDefinitionTool(targetCwd),
		newLSPReferencesTool(targetCwd),
		newLSPHoverTool(targetCwd),
		newLSPSymbolsTool(targetCwd),
	}
	if !readOnly {
		builtins = append(builtins,
			newWriteFileTool(targetCwd, subGuard),
			newEditFileTool(targetCwd, subGuard),
			newApplyPatchTool(targetCwd),
			newBashTool(&subCfg, subGuard),
		)
	}
	out := make([]synth.Tool, 0, len(builtins))
	for _, bt := range builtins {
		out = append(out, &guardedTool{inner: bt, readOnly: bt.readOnly, guard: subGuard})
	}
	return out
}

func newSpawnAgentTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "spawn_agent",
		desc:     "并发派发 1~6 个专业角色子代理（explorer / architect / coder / reviewer / tester 或 .forge/agents/*.md 自定义角色），支持按角色指定模型、思考强度与 Worktree 隔离。",
		readOnly: true,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"task":{"type":"string","description":"单个子代理任务描述"},
				"role":{"type":"string","description":"子代理角色名（默认 explorer，可选 architect/coder/reviewer/tester 或自定义角色）"},
				"resume_id":{"type":"string","description":"可选：续聊已有子代理的 ID 或名称，自动继承其上下文与改动记录"},
				"provider":{"type":"string","description":"可选：覆盖此子代理的 LLM 服务商"},
				"model":{"type":"string","description":"可选：覆盖此子代理的模型名"},
				"thinking":{"type":"string","description":"可选：思考强度 off/low/medium/high"},
				"worktree":{"type":"boolean","description":"可选：写入型角色是否启用 git worktree 隔离"},
				"tasks":{
					"type":"array",
					"description":"并行子代理任务列表（最多 6 项；每项可为字符串或 {name,role,task,provider,model,thinking,files_scope,worktree} 对象）",
					"items":{"oneOf":[{"type":"string"},{"type":"object"}]}
				}
			}
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			if guard == nil || (guard.SubagentDispatch == nil && guard.SubagentRunner == nil) {
				return synth.NewToolErrorResult("当前运行环境未启用子代理调度器"), nil
			}
			defaultRole, _ := strArg(args, "role")
			defaultResume, _ := strArg(args, "resume_id")
			defaultProv, _ := strArg(args, "provider")
			defaultModel, _ := strArg(args, "model")
			defaultThinkStr, _ := strArg(args, "thinking")
			defaultThink, _ := config.ParseThinkingEffort(defaultThinkStr)
			var defaultWT *bool
			if v, ok := args["worktree"].(bool); ok {
				b := v
				defaultWT = &b
			}

			var tasks []team.SubagentTask
			if single, ok := strArg(args, "task"); ok && strings.TrimSpace(single) != "" {
				tasks = append(tasks, team.SubagentTask{
					Role:     defaultRole,
					ResumeID: defaultResume,
					Task:     strings.TrimSpace(single),
					Provider: defaultProv,
					Model:    defaultModel,
					Thinking: defaultThink,
					Worktree: defaultWT,
				})
			}
			if list, ok := args["tasks"].([]any); ok {
				for _, item := range list {
					switch v := item.(type) {
					case string:
						if strings.TrimSpace(v) != "" {
							tasks = append(tasks, team.SubagentTask{
								Role:     defaultRole,
								Task:     strings.TrimSpace(v),
								Provider: defaultProv,
								Model:    defaultModel,
								Thinking: defaultThink,
								Worktree: defaultWT,
							})
						}
					case map[string]any:
						rawObj, _ := json.Marshal(v)
						var st team.SubagentTask
						if err := json.Unmarshal(rawObj, &st); err == nil && strings.TrimSpace(st.Task) != "" {
							if st.Role == "" {
								st.Role = defaultRole
							}
							if st.Provider == "" {
								st.Provider = defaultProv
							}
							if st.Model == "" {
								st.Model = defaultModel
							}
							if st.Thinking == "" {
								st.Thinking = defaultThink
							}
							if st.Worktree == nil {
								st.Worktree = defaultWT
							}
							tasks = append(tasks, st)
						}
					}
				}
			}
			if len(tasks) == 0 {
				return synth.NewToolErrorResult("缺少 task 或 tasks 参数"), nil
			}
			if len(tasks) > 6 {
				tasks = tasks[:6]
			}

			if guard.SubagentDispatch != nil {
				results, err := guard.SubagentDispatch(ctx, tasks)
				if err != nil {
					return synth.NewToolErrorResult("子代理执行失败：" + err.Error()), nil
				}
				var sb strings.Builder
				for i, r := range results {
					if i > 0 {
						sb.WriteString("\n\n---\n\n")
					}
					fmt.Fprintf(&sb, "[%s | role=%s | model=%s]\n", r.Name, r.Role, r.Model)
					if r.Err != nil {
						fmt.Fprintf(&sb, "[error] %v", r.Err)
						continue
					}
					sb.WriteString(strings.TrimSpace(r.Output))
					if len(r.ChangedFiles) > 0 {
						fmt.Fprintf(&sb, "\n\n[worktree 改动文件: %s（可用 /team apply %s 合回主工作区）]", strings.Join(r.ChangedFiles, ", "), r.Name)
					}
				}
				return synth.NewToolResult(sb.String()), nil
			}

			// Fallback to legacy string-only runner
			prompts := make([]string, len(tasks))
			for i, t := range tasks {
				prompts[i] = t.Task
			}
			results, err := guard.SubagentRunner(ctx, prompts)
			if err != nil {
				return synth.NewToolErrorResult("子代理执行失败：" + err.Error()), nil
			}
			var sb strings.Builder
			for i, res := range results {
				if i > 0 {
					sb.WriteString("\n\n---\n\n")
				}
				fmt.Fprintf(&sb, "[subagent-%d]\n%s", i+1, strings.TrimSpace(res))
			}
			return synth.NewToolResult(sb.String()), nil
		},
	}
}

func newTeamBoardTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "team_board",
		desc:     "读取当前会话的子代理团队状态、隔离 Worktree 变更摘要及共享消息板。",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{}}`),
		fn: func(_ context.Context, _ map[string]any) (*synth.ToolResult, error) {
			if guard == nil || guard.TeamBoard == nil {
				return synth.NewToolResult("当前未启用子代理团队看板。"), nil
			}
			return synth.NewToolResult(team.RenderBoard(guard.TeamBoard.Snapshot())), nil
		},
	}
}

func newAnalyzeImageTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "analyze_image",
		desc:     "使用多模态视觉模型分析工作区内的图片（png/jpg/webp/gif），提取 UI 布局、报错截图文字或设计稿细节，便于在工具循环中直接定位和修改代码。",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"图片相对或绝对路径"},"question":{"type":"string","description":"希望从图片中提取或分析的问题"}},"required":["path"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			if guard == nil || guard.AnalyzeImage == nil {
				return synth.NewToolErrorResult("当前模型服务商未启用多模态视觉分析"), nil
			}
			p, _ := strArg(args, "path")
			if strings.TrimSpace(p) == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			q, _ := strArg(args, "question")
			out, err := guard.AnalyzeImage(ctx, p, q)
			if err != nil {
				return synth.NewToolErrorResult("图片分析失败：" + err.Error()), nil
			}
			return synth.NewToolResult(out), nil
		},
	}
}

// RegisterAll registers all built-in coding tools, MCP tools/resources/prompts, and signed WASM tools.
func RegisterAll(
	cfg *config.Config,
	guard *Guard,
	mcp *mcpext.Manager,
	wasmTools []synth.Tool,
) (*synth.ToolRegistry, error) {
	reg := synth.NewToolRegistry()
	builtins := []*simpleTool{
		newReadFileTool(cfg.Cwd, guard),
		newWriteFileTool(cfg.Cwd, guard),
		newEditFileTool(cfg.Cwd, guard),
		newApplyPatchTool(cfg.Cwd),
		newListDirTool(cfg.Cwd),
		newGlobTool(cfg.Cwd),
		newGrepTool(cfg.Cwd, guard),
		newRepoMapTool(cfg.Cwd),
		newWebFetchTool(),
		newWebSearchTool(cfg),
		newUseSkillTool(cfg.Cwd, cfg.DataDir),
		newDiagnosticsTool(cfg.Cwd),
		newLSPDefinitionTool(cfg.Cwd),
		newLSPReferencesTool(cfg.Cwd),
		newLSPHoverTool(cfg.Cwd),
		newLSPSymbolsTool(cfg.Cwd),
		newBashTool(cfg, guard),
	}
	if cfg != nil && guard != nil && runCodeEnabled(cfg) {
		builtins = append(builtins, newRunCodeTool(cfg, guard))
	}
	if guard != nil && guard.Outputs != nil {
		builtins = append(builtins, newReadToolOutputTool(guard.Outputs))
	}
	if cfg != nil && cfg.DataDir != "" {
		builtins = append(builtins,
			newMemoryReadTool(cfg.DataDir, cfg.Cwd),
			newMemorySaveTool(cfg.DataDir, cfg.Cwd),
			newMemorySearchTool(cfg.DataDir, cfg.Cwd),
		)
	}
	// Media tools are opt-in: they call paid external endpoints and are only
	// advertised when a dedicated media key is configured.
	if cfg != nil && strings.TrimSpace(os.Getenv("FORGE_MEDIA_API_KEY")) != "" {
		builtins = append(builtins, newGenerateImageTool(cfg), newEditImageTool(cfg), newTranscribeAudioTool(cfg),
			newTextToSpeechTool(cfg), newGenerateVideoTool(cfg), newGenerateMusicTool(cfg),
			newImagesUnderstandTool(cfg), newAudiosUnderstandTool(cfg), newVideosUnderstandTool(cfg))
	}
	if cfg != nil && strings.TrimSpace(os.Getenv("BING_VISUAL_SEARCH_KEY")) != "" {
		builtins = append(builtins, newImageReverseSearchTool(cfg))
	}
	if guard != nil && guard.Tasks != nil {
		builtins = append(builtins, newTaskOutputTool(guard), newKillTaskTool(guard))
	}
	if guard != nil && guard.Todos != nil {
		builtins = append(builtins, newTodoWriteTool(guard))
	}
	if guard != nil && (guard.SubagentDispatch != nil || guard.SubagentRunner != nil) {
		builtins = append(builtins, newSpawnAgentTool(guard))
	}
	if guard != nil && guard.TeamBoard != nil {
		builtins = append(builtins, newTeamBoardTool(guard))
	}
	if guard != nil && guard.AnalyzeImage != nil {
		builtins = append(builtins, newAnalyzeImageTool(guard))
	}
	if cfg != nil && guard != nil && guard.Browser != nil {
		builtins = append(builtins, newBrowserTools(cfg, guard)...)
	}
	if guard != nil && guard.Computer != nil && guard.Computer.Available() {
		scope := config.ComputerScopeFull
		if guard.Cfg != nil && guard.Cfg.ComputerUseScope != "" {
			scope = guard.Cfg.ComputerUseScope
		}
		for _, bt := range newComputerTools(guard.Computer, guard) {
			if computerScopeAllows(scope, computerToolClass[bt.name]) {
				builtins = append(builtins, bt)
			}
		}
	}
	if guard != nil {
		builtins = append(builtins, newToolSearchTool(reg, guard), newGoalTool(guard), newAskUserTool(guard))
	}
	for _, bt := range builtins {
		wrapped := &guardedTool{inner: bt, readOnly: bt.readOnly, guard: guard}
		if err := reg.Register(wrapped); err != nil {
			return nil, err
		}
	}
	if mcp != nil {
		for _, entry := range mcp.SynthTools() {
			wrapped := &guardedTool{inner: entry.Tool, readOnly: entry.ReadOnly, guard: guard}
			_ = reg.Register(wrapped)
		}
	}
	for _, wt := range wasmTools {
		wrapped := &guardedTool{inner: wt, readOnly: true, guard: guard}
		_ = reg.Register(wrapped)
	}
	return reg, nil
}

// Unused import guard for filepath in case future platform rules need it
var _ = filepath.Separator
