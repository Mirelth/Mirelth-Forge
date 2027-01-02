package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/lsp"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/snapshot"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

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

// nestedGuardLockKey marks a context whose execution chain already holds
// Guard.rwBarrier. PTC runs nested guarded tools synchronously on the run_code
// goroutine (and tools.parallel workers inherit the same context), so taking
// the barrier again would self-deadlock on the non-reentrant sync.RWMutex.
type nestedGuardLockKey struct{}

// withNestedGuardLock records that the enclosing execution of guard already
// holds guard.rwBarrier. Only nested tool calls on that context skip barrier
// acquisition; approvals, hooks, snapshots, path locks and audit still run.
func withNestedGuardLock(ctx context.Context, guard *Guard) context.Context {
	if guard == nil {
		return ctx
	}
	return context.WithValue(ctx, nestedGuardLockKey{}, guard)
}

// nestedGuardLockHeld reports whether ctx was produced by an enclosing
// execution of this exact guard while it held the barrier.
func nestedGuardLockHeld(ctx context.Context, guard *Guard) bool {
	if guard == nil || ctx == nil {
		return false
	}
	held, _ := ctx.Value(nestedGuardLockKey{}).(*Guard)
	return held == guard
}

type guardedTool struct {
	inner    synth.Tool
	readOnly bool
	guard    *Guard
}

func (g *guardedTool) Name() string { return g.inner.Name() }

// IsReadOnly exposes the tool's declared read-only capability to bridges such
// as PTC without executing it.
func (g *guardedTool) IsReadOnly() bool { return g != nil && g.readOnly }
func (g *guardedTool) Description() string {
	desc := g.inner.Description()
	if g.inner.Name() == "spawn_agent" {
		return desc + "\n" + LargeRepoExplorationGuidance
	}
	return desc
}
func (g *guardedTool) Parameters() json.RawMessage { return g.inner.Parameters() }

func (g *guardedTool) isEffectiveReadOnly(args map[string]any) bool {
	if g.inner.Name() == "spawn_agent" {
		return spawnAgentIsReadOnly(g.guard, args)
	}
	if g.inner.Name() == ProgressNoteToolName {
		return ProgressNoteReadOnly(args)
	}
	if g.inner.Name() == "lsp_code_action" {
		// Listing available actions (no apply_index) is a read-only query;
		// applying a WorkspaceEdit remains a write.
		return intArg(args, "apply_index", 0) <= 0
	}
	if g.readOnly {
		return true
	}
	if g.inner.Name() == "bash" {
		cmd, _ := strArg(args, "command")
		cwd := g.guard.Cfg.Cwd
		if persisted := g.guard.persistentShellCwd(cwd); persisted != "" {
			cwd = persisted
		}
		return security.BashReadOnlyInCwd(cmd, cwd)
	}
	return false
}

func (g *guardedTool) parallelReadOnlyAllowed(args map[string]any) bool {
	if g == nil || g.inner == nil {
		return false
	}
	switch g.inner.Name() {
	case "ask_user", ExitPlanModeToolName:
		return false
	}
	if g.guard != nil && g.guard.Policy != nil && g.guard.Policy.Mode() == config.ApprovalAll {
		return false
	}
	return g.isEffectiveReadOnly(args)
}

// ToolParallelReadOnlyAllowed reports whether tool may run concurrently inside
// a read-only batch from a single model round. Non-guarded tools, mutating
// calls, interactive prompts, and ApprovalAll sessions stay strictly serial.
func ToolParallelReadOnlyAllowed(tool synth.Tool, raw json.RawMessage) bool {
	gt, ok := tool.(*guardedTool)
	if !ok || gt == nil {
		return false
	}
	return gt.ParallelReadOnlyAllowed(raw)
}

// ParallelReadOnlyAllowed reports whether a call to this guarded tool with the
// given raw JSON arguments may run concurrently inside one read-only batch. It
// is the single source of truth behind ToolParallelReadOnlyAllowed and is also
// detected by internal/team (which cannot import this package) via an
// interface assertion.
func (g *guardedTool) ParallelReadOnlyAllowed(raw json.RawMessage) bool {
	if g == nil || g.inner == nil {
		return false
	}
	args := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return false
		}
	}
	return g.parallelReadOnlyAllowed(args)
}

func isUntrustedSourceTool(name string) bool {
	if name == "web_fetch" || name == "web_search" || strings.HasPrefix(name, "browser_") || strings.HasPrefix(name, "mcp__") {
		return true
	}
	switch name {
	case "mcp_read_resource", "mcp_get_prompt", "mcp_list_resources", "mcp_list_prompts", "mcp_describe_tool",
		"computer_screenshot", "computer_ui_tree", "computer_windows",
		"generate_image", "edit_image", "transcribe_audio", "text_to_speech",
		"generate_video", "generate_music", "images_understand", "audios_understand",
		"videos_understand", "image_reverse_search":
		return true
	}
	return false
}

// liveObservationTools report live, time-varying state (running task output,
// screen/window captures, browser DOM, diagnostics). Repeating them is normal
// polling, so the accumulated duplicate-call guard never blocks or hints them.
func isLiveObservationTool(name string) bool {
	switch name {
	case "task_output", "computer_screenshot", "computer_windows", "computer_ui_tree",
		"browser_screenshot", "browser_observe", "diagnostics":
		return true
	}
	return false
}

// governanceExemptTool reports tools that enforce their own output budget
// (pagination or offload) and therefore skip the session-wide cap.
func governanceExemptTool(name string) bool {
	return name == "read_file" || name == "read_tool_output"
}

func isExfilSensitiveTool(name string, args map[string]any, effReadOnly bool) bool {
	if name == "web_fetch" || name == "web_search" || name == "write_file" || name == "edit_file" || name == "multi_edit" || name == "apply_patch" ||
		name == "lsp_rename" || name == "run_code" || name == "mcp_add_server" {
		return true
	}
	if name == "lsp_code_action" && !effReadOnly {
		return true
	}
	if name == "bash" && !effReadOnly {
		return true
	}
	if name == "bash" && boolArg(args, "network") {
		return true
	}
	switch name {
	case "computer_click", "computer_type", "computer_key", "computer_drag", "computer_focus",
		"computer_act", "computer_program",
		"browser_click", "browser_type", "browser_program":
		return true
	}
	if strings.HasPrefix(name, "mcp__") && !effReadOnly {
		return true
	}
	return false
}

func (g *guardedTool) Execute(ctx context.Context, raw json.RawMessage) (*synth.ToolResult, error) {
	startTime := time.Now()
	args := map[string]any{}
	if len(raw) > 0 {
		if uerr := json.Unmarshal(raw, &args); uerr != nil {
			name := g.inner.Name()
			if g.guard != nil {
				g.guard.recordAudit(security.AuditEntry{
					Tool: name, Target: "{}", ReadOnly: g.readOnly, Decision: "schema_invalid",
					IsError: true, DurationMs: time.Since(startTime).Milliseconds(),
				})
			}
			return synth.NewToolErrorResult(fmt.Sprintf("工具 %s 参数不是合法的 JSON 对象：%v。请检查参数 JSON 语法后重新调用。", name, uerr)), nil
		}
	}
	name := g.inner.Name()
	if validationErr := validateToolArguments(name, g.inner.Parameters(), args); validationErr != "" {
		if g.guard != nil {
			g.guard.recordAudit(security.AuditEntry{
				Tool: name, Target: auditTarget(name, args), ReadOnly: g.readOnly, Decision: "schema_invalid",
				IsError: true, DurationMs: time.Since(startTime).Milliseconds(),
			})
		}
		return synth.NewToolErrorResult(validationErr), nil
	}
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
	// Live observation tools poll changing state and are never counted.
	dupCount := 0
	if !isLiveObservationTool(name) {
		dupCount = g.guard.noteCallSignature(toolCallSignature(name, args), effReadOnly)
	}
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

	// 0.8 Managed policy tool gate. Registration also filters denied tools, but
	// execution is re-checked so dynamic registration paths cannot bypass it.
	if g.guard != nil && g.guard.Cfg != nil {
		if denial := managedToolDenialArgs(g.guard.Cfg, name, args); denial != "" {
			g.guard.recordAudit(security.AuditEntry{
				Tool: name, Target: auditTarget(name, args), ReadOnly: effReadOnly, Tainted: tainted,
				Decision: "managed_denied", Rule: "managed", IsError: true, DurationMs: time.Since(startTime).Milliseconds(),
			})
			return synth.NewToolErrorResult(denial), nil
		}
	}

	// 1. Plan/Ask/Build/Auto Mode Gate
	if g.guard.Cfg.Mode.IsReadOnly() && !effReadOnly {
		decision := "plan_blocked"
		msg := fmt.Sprintf(
			"当前处于 Plan（只读规划）模式，禁止执行写操作或有副作用命令 %s。请先调用 exit_plan_mode 提交分步计划并请求用户批准；批准后会自动切换到 Build 模式执行。",
			name,
		)
		if g.guard.Cfg.Mode == config.ModeAsk {
			decision = "ask_blocked"
			msg = fmt.Sprintf(
				"当前处于 Ask（纯问答只读）模式，禁止执行写操作或有副作用命令 %s。如需修改代码请提示用户切换到 Build 或 Auto 模式。",
				name,
			)
		}
		g.guard.recordAudit(security.AuditEntry{
			Tool: name, Target: auditTarget(name, args), ReadOnly: effReadOnly, Tainted: tainted,
			Decision: decision, IsError: true, DurationMs: time.Since(startTime).Milliseconds(),
		})
		return synth.NewToolErrorResult(msg), nil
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

	// 2. PreToolUse hooks run before approval so managed/global/project hooks can
	// deny, ask, inject context, or rewrite arguments before the final approval
	// decision. Managed hooks are first and their rewrites cannot be overridden.
	var pre HookOutcome
	if g.guard != nil && g.guard.Cfg != nil {
		pre = RunToolHooks(ctx, *g.guard.Cfg, HookPreToolUse, name, args, "")
		if pre.Blocked {
			g.guard.recordAudit(security.AuditEntry{
				Tool: name, Target: auditTarget(name, args), ReadOnly: effReadOnly, Tainted: tainted,
				Decision: "hook_blocked", Rule: joinAuditRule("", hookAuditTag(pre)),
				IsError: true, DurationMs: time.Since(startTime).Milliseconds(),
			})
			return synth.NewToolErrorResult("PreToolUse hook 拦截了工具 " + name + "：" + pre.Message), nil
		}
		if pre.InputUpdated && pre.UpdatedInput != nil {
			args = pre.UpdatedInput
			if encoded, err := json.Marshal(args); err == nil {
				raw = encoded
			}
			effReadOnly = g.isEffectiveReadOnly(args)
			if validationErr := validateToolArguments(name, g.inner.Parameters(), args); validationErr != "" {
				g.guard.recordAudit(security.AuditEntry{
					Tool: name, Target: auditTarget(name, args), ReadOnly: effReadOnly, Tainted: tainted,
					Decision: "hook_invalid_input", Rule: joinAuditRule("", hookAuditTag(pre)),
					IsError: true, DurationMs: time.Since(startTime).Milliseconds(),
				})
				return synth.NewToolErrorResult("hook 改写后的参数未通过 Schema 校验：" + validationErr), nil
			}
			if err := revalidateHookInput(g.guard.Cfg, name, args); err != nil {
				g.guard.recordAudit(security.AuditEntry{
					Tool: name, Target: auditTarget(name, args), ReadOnly: effReadOnly, Tainted: tainted,
					Decision: "hook_invalid_input", Rule: joinAuditRule("", hookAuditTag(pre)),
					IsError: true, DurationMs: time.Since(startTime).Milliseconds(),
				})
				return synth.NewToolErrorResult("hook updatedInput 未通过重新校验：" + err.Error()), nil
			}
			if g.guard.Cfg.Mode.IsReadOnly() && !effReadOnly {
				decision := "plan_blocked"
				msg := "hook 改写的参数在 Plan 模式下产生副作用，已拒绝。"
				if g.guard.Cfg.Mode == config.ModeAsk {
					decision = "ask_blocked"
					msg = "hook 改写的参数在 Ask 模式下产生副作用，已拒绝。"
				}
				g.guard.recordAudit(security.AuditEntry{
					Tool: name, Target: auditTarget(name, args), ReadOnly: effReadOnly, Tainted: tainted,
					Decision: decision, Rule: joinAuditRule("", hookAuditTag(pre)),
					IsError: true, DurationMs: time.Since(startTime).Milliseconds(),
				})
				return synth.NewToolErrorResult(msg), nil
			}
			if denial := managedToolDenialArgs(g.guard.Cfg, name, args); denial != "" {
				g.guard.recordAudit(security.AuditEntry{
					Tool: name, Target: auditTarget(name, args), ReadOnly: effReadOnly, Tainted: tainted,
					Decision: "managed_denied", Rule: "managed", IsError: true, DurationMs: time.Since(startTime).Milliseconds(),
				})
				return synth.NewToolErrorResult(denial), nil
			}
		}
	}

	// 3. 3-state Approval check (Deny > Ask > Allow) + Taint escalation
	approvalReadOnly := g.readOnly
	if name == "spawn_agent" || name == ProgressNoteToolName || name == "lsp_code_action" {
		approvalReadOnly = effReadOnly
	}
	decision, matched := g.guard.Policy.Evaluate(name, args, approvalReadOnly)
	if pre.Decision == "ask" && decision == security.DecisionAllow {
		decision = security.DecisionAsk
	}
	taintEscalated := false
	if decision == security.DecisionAllow && tainted &&
		isExfilSensitiveTool(name, args, effReadOnly) {
		g.guard.mu.Lock()
		g.guard.turnMetrics.TaintedEscalations++
		g.guard.mu.Unlock()
		if g.guard.Policy.Mode() == config.ApprovalNever {
			g.guard.recordAudit(security.AuditEntry{
				Tool: name, Target: auditTarget(name, args), ReadOnly: effReadOnly, Tainted: tainted,
				Decision: "taint_blocked", Rule: "taint:" + taintSrc, IsError: true, DurationMs: time.Since(startTime).Milliseconds(),
			})
			return synth.NewToolErrorResult(fmt.Sprintf(
				"污点安全策略已拦截 %s：本会话已读取外部不可信数据源（%s），在 --yes/ApprovalNever 模式下禁止自动执行敏感/外泄工具。请切换交互审批模式或人工确认。",
				name, taintSrc,
			)), nil
		}
		decision = security.DecisionAsk
		taintEscalated = true
	}

	ruleLabel := ""
	if matched != nil {
		ruleLabel = matched.Label
	}
	auditRuleLabel := joinAuditRule(ruleLabel, hookAuditTag(pre))
	decisionLabel := "allow"
	userChoiceStr := ""
	if decision == security.DecisionDeny {
		decisionLabel = "deny"
		label := name
		if auditRuleLabel != "" {
			label = auditRuleLabel
		}
		g.guard.recordAudit(security.AuditEntry{
			Tool: name, Target: auditTarget(name, args), ReadOnly: effReadOnly, Tainted: tainted,
			Decision: decisionLabel, Rule: label, IsError: true, DurationMs: time.Since(startTime).Milliseconds(),
		})
		return synth.NewToolErrorResult("权限黑名单规则拒绝了工具调用：" + label), nil
	} else if decision == security.DecisionAsk {
		decisionLabel = "ask"
		detail, preview := BuildDiffPreview(g.guard.Cfg.Cwd, name, args)
		riskLevel := ""
		suppressRemember := false
		if strings.HasPrefix(auditRuleLabel, "irreversible:") {
			riskLevel = "irreversible"
			suppressRemember = true
			reason := strings.TrimSpace(strings.TrimPrefix(auditRuleLabel, "irreversible:"))
			preview = fmt.Sprintf("[不可逆高危操作] 检测到潜在不可逆操作（%s），必须人工显式确认；不支持记住或持久化授权。\n%s", reason, preview)
		}
		if taintEscalated {
			if riskLevel == "" {
				riskLevel = "tainted"
			}
			suppressRemember = true
			preview = fmt.Sprintf("[污点安全升级] 本会话已读取外部不可信数据源（%s），为防间接 Prompt 注入外泄已强制要求人工确认。\n%s", taintSrc, preview)
		}
		if pre.Decision == "ask" {
			source := pre.SourceLabel()
			if source == "" {
				source = "unknown"
			}
			preview = fmt.Sprintf("[hook 要求人工确认（来源：%s）] %s\n%s", source, pre.Message, preview)
		}
		rule := security.RuleFor(name, args)
		choice := ChoiceNo
		if g.guard.Confirm != nil {
			choice = g.guard.confirm(ApprovalPrompt{
				ToolName:         name,
				Detail:           detail,
				Preview:          preview,
				Rule:             rule,
				RiskLevel:        riskLevel,
				SuppressRemember: suppressRemember,
			})
		}
		userChoiceStr = string(choice)
		switch choice {
		case ChoiceNo:
			g.guard.recordAudit(security.AuditEntry{
				Tool: name, Target: auditTarget(name, args), ReadOnly: effReadOnly, Tainted: tainted,
				Decision: decisionLabel, Rule: auditRuleLabel, UserChoice: userChoiceStr,
				IsError: true, DurationMs: time.Since(startTime).Milliseconds(),
			})
			return synth.NewToolErrorResult("用户拒绝了此工具调用。不要假定它已执行，请说明或换一种方式。"), nil
		case ChoiceAlways:
			if rule != nil && !suppressRemember {
				g.guard.Policy.Remember(*rule)
			}
		case ChoicePersist:
			if rule != nil && !suppressRemember {
				g.guard.Policy.Remember(*rule)
				_ = security.SavePersistentRule(*g.guard.Cfg, security.ScopeProject, *rule)
			}
		}
	}

	// 3. Acquire lock BEFORE creating snapshot so parallel workers never snapshot half-written state.
	// Lock order invariant: always rwBarrier -> Locks (path writes take RLock + path lock; global ops take WLock).
	// A nested PTC call already runs under the enclosing tool's write barrier;
	// re-taking it on the same goroutine would deadlock, so only the path lock
	// is added there. Host python/node/bash run_code never sets the marker.
	nestedLock := nestedGuardLockHeld(ctx, g.guard)
	if !effReadOnly && g.guard.Locks != nil {
		if name == "write_file" || name == "edit_file" || name == "multi_edit" {
			if !nestedLock {
				g.guard.rwBarrier.RLock()
				defer g.guard.rwBarrier.RUnlock()
			}
			if target, _ := strArg(args, "path"); target != "" {
				if abs, err := security.ResolveWithin(g.guard.Cfg.Cwd, target); err == nil {
					g.guard.Locks.Acquire(abs)
					defer g.guard.Locks.Release(abs)
				}
			}
		} else if !nestedLock {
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
		wrapUntrusted := strings.HasPrefix(name, "mcp__") || name == "mcp_read_resource" || name == "mcp_get_prompt"
		if wrapUntrusted && !strings.Contains(res.Content, "<untrusted-data ") {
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
		case "write_file", "edit_file", "multi_edit", "apply_patch", "lsp_rename", "lsp_code_action":
			if !res.IsError {
				g.guard.mu.Lock()
				g.guard.workspaceMutations++
				g.guard.mu.Unlock()
			}
		}
		if err == nil && !res.IsError && !effReadOnly {
			// A successful mutation makes earlier read-only counts stale: the
			// workspace may now return different content for the same query.
			g.guard.resetReadOnlyCallSignatures()
		}
	}
	if err == nil && res != nil && !res.IsError && (name == "write_file" || name == "edit_file" || name == "multi_edit" || name == "apply_patch" || name == "lsp_rename" || (name == "lsp_code_action" && !effReadOnly)) && g.guard != nil && g.guard.Cfg != nil {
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
	if g.guard != nil && res != nil {
		if ctxText := pre.ContextText(); ctxText != "" {
			if redactedCtx, hits := security.RedactSecrets(ctxText); hits > 0 {
				ctxText = redactedCtx
				g.guard.mu.Lock()
				g.guard.turnMetrics.RedactedSecrets += hits
				g.guard.mu.Unlock()
			}
			res.Content = ctxText + "\n\n" + res.Content
		}
		if g.guard.Cfg != nil {
			if post := RunToolHooks(ctx, *g.guard.Cfg, HookPostToolUse, name, args, res.Content); post.Message != "" {
				postMsg := post.Message
				if redactedPost, hits := security.RedactSecrets(postMsg); hits > 0 {
					postMsg = redactedPost
					g.guard.mu.Lock()
					g.guard.turnMetrics.RedactedSecrets += hits
					g.guard.mu.Unlock()
				}
				res.Content = strings.TrimRight(res.Content, "\n") + "\n\n" + postMsg
			}
		}
	}
	if dupMode != "off" && dupCount >= 2 && !dupBlocked && res != nil {
		res.Content = strings.TrimRight(res.Content, "\n") + fmt.Sprintf(
			"\n\n[重复调用提示] 本回合已第 %d 次用相同参数调用 %s；如无新信息请改用其他策略，避免浪费轮次。", dupCount, name)
	}
	if g.guard != nil && res != nil && !g.guard.LoopSteerOwned() {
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
				case "edit_file", "multi_edit":
					hint = fmt.Sprintf("\n\n[熔断提示] %s 已连续失败 %d 次。请先 read_file 核对最新文件内容，或改用 write_file 一次性写入，切勿重复相同的失败匹配。", name, consec)
				case "bash":
					hint = fmt.Sprintf("\n\n[熔断提示] bash 已连续失败 %d 次。请停止盲目重试，先仔细分析上方报错根因（当前平台 %s），定位根因后再修改或重试。", consec, runtime.GOOS)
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

	// 4. Session-wide output governance: cap the total characters and per-line
	// length of every tool result before it reaches the model. read_file and
	// read_tool_output already paginate themselves and are exempt.
	if err == nil && res != nil && res.Content != "" && g.guard != nil && g.guard.Outputs != nil && !governanceExemptTool(name) {
		res.Content = g.guard.Outputs.GovernToolOutput(name, res.Content, toolOutputMaxChars, toolOutputMaxLineChars)
	}
	g.guard.RecordToolDecision(name, decisionLabel, tainted || isUntrustedSourceTool(name))
	g.guard.recordAudit(security.AuditEntry{
		Tool:         name,
		Target:       auditTarget(name, args),
		ReadOnly:     effReadOnly,
		Tainted:      tainted || isUntrustedSourceTool(name),
		Decision:     decisionLabel,
		Rule:         auditRuleLabel,
		UserChoice:   userChoiceStr,
		IsError:      isErr,
		RedactedHits: redactedHits,
		DurationMs:   time.Since(startTime).Milliseconds(),
	})
	return res, err
}

func joinAuditRule(base, tag string) string {
	switch {
	case strings.TrimSpace(base) == "":
		return tag
	case tag == "":
		return base
	default:
		return base + ";" + tag
	}
}

// hookAuditTag makes hook provenance visible in audit.jsonl without changing
// the AuditEntry schema.
func hookAuditTag(out HookOutcome) string {
	parts := make([]string, 0, 3)
	if src := out.SourceLabel(); src != "" {
		parts = append(parts, "hook="+src)
	}
	if out.Decision != "" {
		parts = append(parts, out.Decision)
	}
	if out.InputUpdated {
		parts = append(parts, "updatedInput")
	}
	return strings.Join(parts, ",")
}

// isMCPPolicyTool reports whether name is an MCP bridge tool governed by the
// managed MCP allow/deny lists (mcp__* plus resource/prompt/describe helpers).
func isMCPPolicyTool(name string) bool {
	if strings.HasPrefix(name, "mcp__") {
		return true
	}
	switch name {
	case "mcp_read_resource", "mcp_get_prompt", "mcp_list_resources", "mcp_list_prompts", "mcp_describe_tool":
		return true
	}
	return false
}

// managedToolDenial returns a non-empty fail-closed reason when the system
// policy forbids the tool. MCP names are additionally checked against the MCP
// allow/deny lists (full name and server name).
func managedToolDenial(cfg *config.Config, name string) string {
	return managedToolDenialArgs(cfg, name, nil)
}

func managedToolDenialArgs(cfg *config.Config, name string, args map[string]any) string {
	if cfg == nil || cfg.Managed == nil {
		return ""
	}
	if isMCPPolicyTool(name) {
		if !cfg.Managed.MCPAllowed(name) {
			return "managed policy 禁止 MCP 工具：" + name
		}
		if srv, _ := strArg(args, "server"); strings.TrimSpace(srv) != "" && name != "" {
			if !cfg.Managed.MCPAllowed(strings.TrimSpace(srv)) && !cfg.Managed.MCPAllowed("mcp__"+strings.TrimSpace(srv)+"__") {
				return "managed policy 禁止 MCP 服务器：" + strings.TrimSpace(srv)
			}
		}
	}
	if !cfg.Managed.ToolAllowed(name) {
		return "managed policy 禁止工具：" + name
	}
	return ""
}

var pathArgTools = map[string]bool{
	"read_file": true, "write_file": true, "edit_file": true, "multi_edit": true, "list_dir": true,
	"grep": true, "glob": true, "repo_map": true, "diagnostics": true,
	"lsp_definition": true, "lsp_references": true, "lsp_hover": true, "lsp_symbols": true,
	"lsp_workspace_symbol": true, "lsp_call_hierarchy": true, "lsp_implementation": true, "lsp_type_definition": true, "lsp_prepare_rename": true, "lsp_rename": true, "lsp_code_action": true,
}

// revalidateHookInput re-checks paths and patch targets after a hook rewrites
// tool arguments, before approval is evaluated and the tool runs.
func revalidateHookInput(cfg *config.Config, name string, args map[string]any) error {
	if cfg == nil {
		return nil
	}
	if p, ok := strArg(args, "path"); ok && strings.TrimSpace(p) != "" && pathArgTools[name] {
		if _, err := security.ResolveWithin(cfg.Cwd, p); err != nil {
			return err
		}
	}
	if name == "apply_patch" {
		patch, _ := strArg(args, "patch")
		for _, line := range strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n") {
			if !strings.HasPrefix(line, "+++ ") {
				continue
			}
			p := strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(line, "+++ ")), "b/")
			if p == "" || p == "/dev/null" {
				continue
			}
			if _, err := security.ResolveWithin(cfg.Cwd, p); err != nil {
				return err
			}
		}
	}
	return nil
}

func extractModifiedPaths(toolName string, args map[string]any) []string {
	if toolName == "write_file" || toolName == "edit_file" || toolName == "multi_edit" || toolName == "lsp_rename" || toolName == "lsp_code_action" {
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
