package runtime

import (
	"fmt"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
)

// acpCfgSnapshot returns a consistent copy of the engine config under metaMu.
// ACP extension handlers run on the read loop while /colony or /compact slash
// commands may mutate Cfg in a goroutine, so field reads must be synchronized.
func acpCfgSnapshot(eng *Engine) config.Config {
	if eng == nil {
		return config.Config{}
	}
	eng.metaMu.RLock()
	defer eng.metaMu.RUnlock()
	return eng.Cfg
}

// acpAvailableCommands returns the slash-command palette advertised to ACP
// clients through `session/update` → `available_commands_update` (sent after
// session/new, session/fork and session/load). Interactive terminal-only
// commands (editor/mouse/theme/clear/copy) are intentionally omitted;
// project/plugin custom commands are appended.
func acpAvailableCommands(eng *Engine) []map[string]any {
	type entry struct{ name, hint, desc string }
	builtin := []entry{
		{"colony", "board | <goal> | apply <member> | steer <member> <text> | retry <member>", "Colony 蚁群：启动多子代理协作、查看看板、合回改动、注入纠偏或断点重试（/team、/ants 同义）"},
		{"team", "board | <goal> | apply <member>", "Colony 蚁群命令别名（同 /colony）"},
		{"progress", "show | done | archive", "查看、完成或归档跨会话工作区进度账本"},
		{"compact", "[重点]", "语义压缩早期对话，释放上下文窗口（保留原分支）"},
		{"cost", "", "查看本会话 Token 用量、上下文占比与估算费用"},
		{"context", "<长度>", "设置上下文长度（32k / 64k / 128k / 200k / 1M）"},
		{"model", "[名称]", "查看或切换模型"},
		{"thinking", "<off|low|medium|high>", "切换思考强度"},
		{"plan", "", "切换到 Plan（只读规划）"},
		{"ask", "", "切换到 Ask（纯问答只读）"},
		{"build", "", "切换到 Build（可读写执行并自动建快照）"},
		{"auto", "", "切换到 Auto（全自动免审批）"},
		{"goal", "[目标|clear]", "设置会话目标并评估完成"},
		{"permissions", "[suggest]", "查看高频手动放行并生成最小权限 Allow 规则建议"},
		{"allow", "[规则] [--save]", "查看或新增工具授权规则"},
		{"deny", "<规则> [--block]", "撤销授权规则或加入拒绝黑名单"},
		{"memory", "[add|global|clear]", "查看或管理跨会话持久记忆（MEMORY.md）"},
		{"skills", "", "查看已发现的 Agent Skills"},
		{"agents", "", "列出内置与自定义子代理角色"},
		{"tasks", "[output|kill]", "查看、读取日志或终止后台 shell 任务"},
		{"todo", "", "查看会话任务步骤清单"},
		{"commands", "", "查看 .forge/commands 自定义模板命令"},
		{"tree", "", "查看非线性会话分支树"},
		{"fork", "<分支> [节点]", "从当前或指定节点分叉新分支"},
		{"checkout", "<分支|节点>", "切换活跃对话分支或节点"},
		{"undo", "[编号]", "回滚工作区快照并同步回退对话树"},
		{"checkpoints", "", "列出本会话全部快照检查点"},
		{"diff", "", "查看工作区未提交的 Git Diff"},
		{"export", "[md|json] [路径]", "导出当前分支对话（自动脱敏）"},
		{"digest", "[list|approve|rollback]", "查看、批准合并或回滚 Morning Digest 待审队列"},
		{"gc", "[--older-than 7d]", "清理过期 worktree、终态 mission 与已完成 DAG"},
		{"doctor", "", "本地环境体检（模型配置/沙箱/Git/MCP/LSP/Digest 队列）"},
		{"mcp", "", "查看 MCP 服务器与 tools/resources/prompts"},
		{"audit", "[条数]", "查看最近工具调用安全审计日志"},
		{"usage", "", "查看本会话 Token 与费用用量快照"},
		{"feedback", "<good|bad> [备注]", "记录人工评估反馈并脱敏导出"},
		{"language", "[zh|en]", "切换界面语言（zh / en）"},
		{"help", "", "显示斜杠命令与快捷键帮助"},
	}
	out := make([]map[string]any, 0, len(builtin)+4)
	seen := map[string]bool{}
	for _, e := range builtin {
		seen[e.name] = true
		item := map[string]any{"name": e.name, "description": e.desc}
		if e.hint != "" {
			item["input"] = map[string]any{"hint": e.hint}
		}
		out = append(out, item)
	}
	if eng != nil {
		cfg := acpCfgSnapshot(eng)
		for _, cc := range ListCustomCommands(cfg.Cwd, cfg.DataDir) {
			name := cc.Name
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			desc := cc.Description
			if desc == "" {
				desc = "自定义命令（" + cc.Source + "）"
			}
			out = append(out, map[string]any{
				"name":        name,
				"description": desc,
				"input":       map[string]any{"hint": "自定义命令参数"},
			})
		}
	}
	return out
}

// acpForgeStatus builds the `_forge/status` payload: progress ledger, colony
// board snapshot and usage stats for the specialized Forge Studio panel.
func acpForgeStatus(eng *Engine) map[string]any {
	cfg := acpCfgSnapshot(eng)
	eng.metaMu.RLock()
	tree := eng.Tree
	eng.metaMu.RUnlock()
	st := map[string]any{
		"cwd":      cfg.Cwd,
		"mode":     string(cfg.Mode),
		"model":    cfg.Model,
		"thinking": string(cfg.ThinkingEffort),
	}
	usage := eng.UsageSnapshot()
	st["usage"] = map[string]any{
		"inputTokens":    usage.InputTokens,
		"outputTokens":   usage.OutputTokens,
		"cacheRead":      usage.CacheReadTokens,
		"cacheCreation":  usage.CacheCreationTokens,
		"contextTokens":  usage.ContextTokens,
		"contextLimit":   usage.ContextLimit,
		"contextPercent": usage.ContextPct,
		"costUsd":        usage.CostUSD,
	}
	if tree != nil {
		sid, branch, _ := tree.SnapshotMeta()
		st["branch"] = branch
		st["nodes"] = tree.NodeCount()
		st["sessionId"] = sid
	}

	var progress any
	if ledger, err := session.LoadProgress(cfg.DataDir, cfg.Cwd); err == nil && ledger != nil {
		checklist := make([]map[string]any, 0, len(ledger.Checklist))
		for _, item := range ledger.Checklist {
			checklist = append(checklist, map[string]any{
				"state": item.State,
				"id":    item.ID,
				"text":  item.Text,
			})
		}
		trailEntries := ledger.Trail
		if len(trailEntries) > 30 {
			trailEntries = trailEntries[len(trailEntries)-30:]
		}
		trail := make([]map[string]any, 0, len(trailEntries))
		for _, entry := range trailEntries {
			trail = append(trail, map[string]any{
				"at":      entry.At.UTC().Format(time.RFC3339),
				"session": entry.Session,
				"text":    entry.Text,
			})
		}
		findings := ledger.Findings
		if findings == nil {
			findings = []string{}
		}
		blockers := ledger.Blockers
		if blockers == nil {
			blockers = []string{}
		}
		activeGoal := ledger.ActiveGoal
		if activeGoal == nil {
			activeGoal = []string{}
		}
		progress = map[string]any{
			"updated":    acpTimeRFC3339(ledger.Updated),
			"status":     ledger.Status,
			"slug":       ledger.Slug,
			"activeGoal": activeGoal,
			"checklist":  checklist,
			"findings":   findings,
			"blockers":   blockers,
			"trail":      trail,
		}
	}
	st["progress"] = progress

	var colony any
	if eng.TeamBoard != nil {
		snap := eng.TeamBoard.Snapshot()
		messages := snap.Messages
		if len(messages) > 50 {
			messages = messages[len(messages)-50:]
		}
		var workers any = snap.Workers
		if snap.Workers == nil {
			workers = []any{}
		}
		if messages == nil {
			messages = []team.BoardMessage{}
		}
		colony = map[string]any{
			"teamId":      snap.TeamID,
			"kind":        snap.Kind,
			"goal":        snap.Goal,
			"status":      string(snap.Status),
			"activeCount": snap.ActiveCount(),
			"startedAt":   acpTimeRFC3339(snap.StartedAt),
			"finishedAt":  acpTimeRFC3339(snap.FinishedAt),
			"workers":     workers,
			"messages":    messages,
		}
	}
	st["colony"] = colony
	return st
}

func acpTimeRFC3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// acpColonyRunGoal reports whether a slash command launches a Colony run
// (as opposed to board/apply/retry/clear subcommands).
func acpColonyRunGoal(cmd string) bool {
	fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(cmd), "/"))
	if len(fields) < 2 {
		return false
	}
	switch strings.ToLower(fields[0]) {
	case "colony", "team", "ants", "swarm":
	default:
		return false
	}
	switch strings.ToLower(fields[1]) {
	case "board", "status", "clear", "apply", "retry", "steer":
		return false
	}
	return true
}

// acpColonyStreamDelta returns human-readable progress lines for team board
// changes that have not been reported yet (worker status transitions and new
// board messages). seenWorkers/seenMessages are updated in place.
func acpColonyStreamDelta(seenWorkers map[string]string, seenMessages map[string]bool, snap team.BoardSnapshot) []string {
	var lines []string
	for _, w := range snap.Workers {
		key := w.ID
		if key == "" {
			key = w.Name
		}
		status := string(w.Status)
		if prev, ok := seenWorkers[key]; !ok || prev != status {
			seenWorkers[key] = status
			task := ""
			if w.Task != "" {
				task = " — " + w.Task
			}
			lines = append(lines, fmt.Sprintf("[colony] %s (%s) %s%s", w.Name, w.Role, status, task))
		}
	}
	for _, m := range snap.Messages {
		key := m.Timestamp.UTC().Format(time.RFC3339Nano) + "|" + m.From + "|" + m.To + "|" + m.Content
		if seenMessages[key] {
			continue
		}
		seenMessages[key] = true
		to := m.To
		if to == "" {
			to = "all"
		}
		lines = append(lines, fmt.Sprintf("[colony] %s → %s: %s", m.From, to, m.Content))
	}
	return lines
}
