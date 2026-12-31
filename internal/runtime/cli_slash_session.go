package runtime

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/diff"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
)

func slashSessionCommands(sc *slashContext) (bool, bool) {
	switch sc.cmd {
	case "clear":
		sc.out.WriteString(i18n.T("已清空屏幕显示（当前会话树与快照仍保留）。"))
	case "compact":
		summary, n, saved, err := sc.eng.Compact(sc.ctx, sc.argStr)
		if err != nil {
			fmt.Fprintf(&sc.out, i18n.T("压缩失败：%v"), err)
			return true, false
		}
		fmt.Fprintf(&sc.out, i18n.T("✓ 已语义压缩 %d 条早期消息，释放约 %d tokens（完整历史已归档至 pre-compact-* 分支）。\n\n摘要预览：\n%s"), n, saved, summary)
	case "cost", "usage":
		u := sc.eng.UsageSnapshot()
		fmt.Fprintf(&sc.out, i18n.T("Token 用量：输入 %d · 输出 %d · 合计 %d"),
			u.InputTokens, u.OutputTokens, u.InputTokens+u.OutputTokens)
		if u.CacheReadTokens > 0 || u.CacheCreationTokens > 0 {
			hitPct := 0
			if u.InputTokens > 0 {
				hitPct = (u.CacheReadTokens * 100) / u.InputTokens
			}
			fmt.Fprintf(&sc.out, i18n.T("\nPrompt Cache：命中 %d（%d%%）· 写入 %d"),
				u.CacheReadTokens, hitPct, u.CacheCreationTokens)
		}
		fmt.Fprintf(&sc.out, i18n.T("\n上下文窗口：约 %s / %s（%d%%）\n估算费用：$%.4f"),
			config.FormatContextLength(u.ContextTokens), config.FormatContextLength(u.ContextLimit), u.ContextPct, u.CostUSD)
	case "resume", "sessions":
		if strings.EqualFold(sc.argStr, "all") {
			list, err := session.ListSessions(sc.eng.Cfg.DataDir, "", 30)
			if err != nil {
				fmt.Fprintf(&sc.out, i18n.T("读取跨工作区会话失败：%v"), err)
				return true, false
			}
			if len(list) == 0 {
				sc.out.WriteString(i18n.T("暂无已保存的历史会话。"))
				return true, false
			}
			sc.out.WriteString(i18n.T("全部工作区历史会话（执行 /resume <id> 恢复）："))
			for _, s := range list {
				fmt.Fprintf(&sc.out, i18n.T("\n  %-18s  %s  [%s|%d条]  %s  (%s)"),
					s.ID, time.UnixMilli(s.UpdatedAt).Format("01-02 15:04"), s.CurrentBranch, s.NodeCount, s.Title, s.Cwd)
			}
			return true, false
		}
		if sc.argStr == "" {
			list, err := session.ListSessions(sc.eng.Cfg.DataDir, sc.eng.Cfg.Cwd, 15)
			if err != nil {
				fmt.Fprintf(&sc.out, i18n.T("读取历史会话失败：%v"), err)
				return true, false
			}
			if len(list) == 0 {
				list, _ = session.ListSessions(sc.eng.Cfg.DataDir, "", 15)
			}
			if len(list) == 0 {
				sc.out.WriteString(i18n.T("暂无已保存的历史会话。"))
				return true, false
			}
			sc.out.WriteString(i18n.T("历史会话列表（执行 /resume <id> 或 /resume latest 恢复）："))
			for _, s := range list {
				curMark := "  "
				if s.ID == sc.eng.Tree.ID {
					curMark = "* "
				}
				fmt.Fprintf(&sc.out, i18n.T("\n%s%-18s  %s  [%s|%d条]  %s"),
					curMark, s.ID, time.UnixMilli(s.UpdatedAt).Format("01-02 15:04"), s.CurrentBranch, s.NodeCount, s.Title)
			}
			return true, false
		}
		fields := strings.Fields(sc.argStr)
		if len(fields) > 0 && strings.EqualFold(fields[0], "search") {
			query := strings.TrimSpace(strings.TrimPrefix(sc.argStr, fields[0]))
			if query == "" {
				sc.out.WriteString(i18n.T("用法：/resume search <关键词>"))
				return true, false
			}
			hits, err := session.SearchSessions(sc.eng.Cfg.DataDir, sc.eng.Cfg.Cwd, query, 20)
			if err != nil {
				fmt.Fprintf(&sc.out, i18n.T("搜索会话失败：%v"), err)
				return true, false
			}
			if len(hits) == 0 {
				// Fall back to other workspaces so a match is never hidden.
				hits, _ = session.SearchSessions(sc.eng.Cfg.DataDir, "", query, 20)
			}
			if len(hits) == 0 {
				fmt.Fprintf(&sc.out, i18n.T("未找到包含 %q 的历史会话。"), query)
				return true, false
			}
			fmt.Fprintf(&sc.out, i18n.T("会话搜索 %q（%d 条，执行 /resume <id> 恢复）："), query, len(hits))
			for _, s := range hits {
				fmt.Fprintf(&sc.out, i18n.T("\n  %-18s  %s  [%s|%d条]  %s\n    %s"),
					s.ID, time.UnixMilli(s.UpdatedAt).Format("01-02 15:04"), s.CurrentBranch, s.NodeCount, s.Title, s.Snippet)
			}
			return true, false
		}
		var loaded *session.Tree
		var err error
		if strings.EqualFold(sc.argStr, "latest") || strings.EqualFold(sc.argStr, "last") {
			loaded, err = session.LatestSession(sc.eng.Cfg.DataDir, sc.eng.Cfg.Cwd)
		} else {
			loaded, err = session.Load(sc.eng.Cfg.DataDir, sc.argStr)
		}
		if err != nil {
			fmt.Fprintf(&sc.out, i18n.T("恢复会话失败：%v"), err)
			return true, false
		}
		if err := sc.eng.ResumeSession(sc.ctx, loaded); err != nil {
			fmt.Fprintf(&sc.out, i18n.T("恢复会话失败：%v"), err)
			return true, false
		}
		fmt.Fprintf(&sc.out, i18n.T("✓ 已恢复会话 %s（分支 %s，共 %d 节点）：%s"), loaded.ID, loaded.CurrentBranch, len(loaded.Nodes), loaded.Title)
	case "tasks":
		if sc.eng.Tasks == nil {
			sc.out.WriteString(i18n.T("当前未启用后台任务管理器。"))
			return true, false
		}
		if len(sc.args) == 0 {
			sc.out.WriteString(sc.eng.Tasks.RenderSummary())
			return true, false
		}
		sub := strings.ToLower(sc.args[0])
		if (sub == "output" || sub == "log" || sub == "logs") && len(sc.args) >= 2 {
			info, body, err := sc.eng.Tasks.Output(sc.args[1], 60)
			if err != nil {
				fmt.Fprintf(&sc.out, i18n.T("查看失败：%v"), err)
			} else {
				fmt.Fprintf(&sc.out, "[%s | %s | exit=%d] %s\n%s", info.ID, info.Status, info.ExitCode, info.Command, body)
			}
			return true, false
		}
		if sub == "kill" && len(sc.args) >= 2 {
			if err := sc.eng.Tasks.Kill(sc.args[1]); err != nil {
				fmt.Fprintf(&sc.out, i18n.T("终止失败：%v"), err)
			} else {
				fmt.Fprintf(&sc.out, i18n.T("✓ 已终止后台任务 %s"), sc.args[1])
			}
			return true, false
		}
		sc.out.WriteString(i18n.T("用法：/tasks | /tasks output <id> | /tasks kill <id>"))
	case "todo":
		if sc.eng.Todos == nil {
			sc.out.WriteString(i18n.T("当前未启用任务清单。"))
			return true, false
		}
		sc.out.WriteString(sc.eng.Todos.Render())
	case "commands":
		cmds := ListCustomCommands(sc.eng.Cfg.Cwd, sc.eng.Cfg.DataDir)
		if len(cmds) == 0 {
			sc.out.WriteString(i18n.T("未发现自定义命令（可在 .forge/commands/<名称>.md 或 ~/.forge/commands/<名称>.md 创建，支持 $ARGUMENTS 占位符）。"))
			return true, false
		}
		sc.out.WriteString(i18n.T("已发现的自定义斜杠命令："))
		for _, c := range cmds {
			fmt.Fprintf(&sc.out, "\n  /%-14s [%s] %s", c.Name, c.Source, c.Description)
		}
	case "plan":
		sc.eng.metaMu.Lock()
		if sc.eng.Cfg.Mode == config.ModeAuto {
			if sc.eng.Guard != nil && sc.eng.Guard.Policy != nil {
				sc.eng.Guard.Policy.SetMode(config.ApprovalWrites)
				sc.eng.Cfg.Approval = sc.eng.Guard.Policy.Mode()
			} else {
				sc.eng.Cfg.Approval = config.ApprovalWrites
			}
		}
		sc.eng.Cfg.Mode = config.ModePlan
		sc.eng.metaMu.Unlock()
		_ = sc.eng.RebuildAgent()
		sc.out.WriteString(i18n.T("已切换到 Plan 模式（只读分析与规划，拦截写操作）。"))
	case "ask":
		sc.eng.metaMu.Lock()
		if sc.eng.Cfg.Mode == config.ModeAuto {
			if sc.eng.Guard != nil && sc.eng.Guard.Policy != nil {
				sc.eng.Guard.Policy.SetMode(config.ApprovalWrites)
				sc.eng.Cfg.Approval = sc.eng.Guard.Policy.Mode()
			} else {
				sc.eng.Cfg.Approval = config.ApprovalWrites
			}
		}
		sc.eng.Cfg.Mode = config.ModeAsk
		sc.eng.metaMu.Unlock()
		_ = sc.eng.RebuildAgent()
		sc.out.WriteString(i18n.T("已切换到 Ask 模式（纯问答只读，拦截写操作）。"))
	case "build":
		sc.eng.metaMu.Lock()
		if sc.eng.Cfg.Mode == config.ModeAuto {
			if sc.eng.Guard != nil && sc.eng.Guard.Policy != nil {
				sc.eng.Guard.Policy.SetMode(config.ApprovalWrites)
				sc.eng.Cfg.Approval = sc.eng.Guard.Policy.Mode()
			} else {
				sc.eng.Cfg.Approval = config.ApprovalWrites
			}
		}
		sc.eng.Cfg.Mode = config.ModeBuild
		sc.eng.metaMu.Unlock()
		_ = sc.eng.RebuildAgent()
		sc.out.WriteString(i18n.T("已切换到 Build 模式（允许读写与命令执行）。"))
	case "auto":
		sc.eng.metaMu.Lock()
		sc.eng.Cfg.Mode = config.ModeAuto
		if sc.eng.Guard != nil && sc.eng.Guard.Policy != nil {
			sc.eng.Guard.Policy.SetMode(config.ApprovalNever)
			sc.eng.Cfg.Approval = sc.eng.Guard.Policy.Mode()
		} else {
			sc.eng.Cfg.Approval = config.ApprovalNever
		}
		sc.eng.metaMu.Unlock()
		_ = sc.eng.RebuildAgent()
		sc.out.WriteString(i18n.T("已切换到 Auto 模式（自动放行写操作与命令，保留快照与安全黑名单）。"))
	case "goal":
		if len(sc.args) == 0 {
			if g := sc.eng.Guard.Goal(); g != "" {
				fmt.Fprintf(&sc.out, i18n.T("当前目标：%s"), g)
			} else {
				sc.out.WriteString(i18n.T("尚未设置目标（用法：/goal <目标描述>，/goal clear 清除）"))
			}
			return true, false
		}
		if strings.EqualFold(sc.args[0], "clear") || strings.EqualFold(sc.args[0], "off") {
			sc.eng.Guard.SetGoal("")
			sc.eng.SyncWorkspaceProgressGoal("", true)
			sc.out.WriteString(i18n.T("已清除目标"))
			return true, false
		}
		goals := strings.TrimSpace(strings.Join(sc.args, " "))
		if goals == "" {
			sc.out.WriteString(i18n.T("尚未设置目标（用法：/goal <目标描述>，/goal clear 清除）"))
			return true, false
		}
		sc.eng.Guard.SetGoal(goals)
		sc.eng.SyncWorkspaceProgressGoal(goals, false)
		fmt.Fprintf(&sc.out, i18n.T("✓ 已设置目标：%s"), goals)
	case "progress":
		out, err := sc.eng.HandleProgressSlash(sc.ctx, sc.argStr)
		if err != nil {
			fmt.Fprintf(&sc.out, i18n.T("进度账本操作失败：%v"), err)
			return true, false
		}
		sc.out.WriteString(out)
	case "tree":
		sc.out.WriteString(strings.TrimRight(sc.eng.Tree.RenderTree(), "\n"))
	case "fork":
		if len(sc.args) == 0 {
			sc.out.WriteString(i18n.T("用法：/fork <分支名> [节点id]"))
			return true, false
		}
		from := ""
		if len(sc.args) > 1 {
			from = sc.args[1]
		}
		if err := sc.eng.Tree.Fork(sc.args[0], from); err != nil {
			fmt.Fprintf(&sc.out, i18n.T("分叉失败：%v"), err)
		} else {
			_ = sc.eng.RebuildAgent()
			_ = sc.eng.SyncMemoryFromTree(sc.ctx)
			fmt.Fprintf(&sc.out, i18n.T("已创建并切换到分支 %s（HEAD=%s）"), sc.eng.Tree.CurrentBranch, sc.eng.Tree.HeadID)
		}
	case "checkout":
		if sc.argStr == "" {
			sc.out.WriteString(i18n.T("用法：/checkout <分支名|节点id>"))
			return true, false
		}
		if err := sc.eng.Tree.Checkout(sc.argStr); err != nil {
			fmt.Fprintf(&sc.out, i18n.T("切换失败：%v"), err)
		} else {
			_ = sc.eng.RebuildAgent()
			_ = sc.eng.SyncMemoryFromTree(sc.ctx)
			fmt.Fprintf(&sc.out, i18n.T("已切换到分支 %s（HEAD=%s）"), sc.eng.Tree.CurrentBranch, sc.eng.Tree.HeadID)
		}
	case "checkpoints":
		list := sc.eng.Snapshots.List()
		if len(list) == 0 {
			sc.out.WriteString(i18n.T("本会话还没有快照。"))
			return true, false
		}
		for i, s := range list {
			if i > 0 {
				sc.out.WriteByte('\n')
			}
			fmt.Fprintf(&sc.out, "  #%d  %s  %s", s.ID, time.UnixMilli(s.CreatedAt).Format("15:04:05"), s.Label)
		}
	case "undo":
		keepChat := false
		id := 0
		for _, a := range sc.args {
			if a == "--keep-chat" {
				keepChat = true
			} else if n, err := strconv.Atoi(a); err == nil && n > 0 {
				id = n
			}
		}
		if id == 0 {
			list := sc.eng.Snapshots.List()
			if len(list) > 0 {
				id = list[len(list)-1].ID
			}
		}
		msg, err := sc.eng.Snapshots.Restore(id)
		if err != nil {
			fmt.Fprintf(&sc.out, i18n.T("回滚失败：%v"), err)
			return true, false
		}
		sc.out.WriteString(msg)
		if !keepChat && id > 0 {
			if head, rerr := sc.eng.Tree.RollbackToSnapshot(id); rerr == nil {
				_ = sc.eng.RebuildAgent()
				_ = sc.eng.SyncMemoryFromTree(sc.ctx)
				fmt.Fprintf(&sc.out, i18n.T("\n对话树已同步回退到 %s（原路径保留在分支 undo-%d）。"), head, id)
			}
		}
		_ = sc.eng.Tree.Save(sc.eng.Cfg.DataDir)
	case "diff":
		c := exec.Command("git", "diff", "--no-color")
		c.Dir = sc.eng.Cfg.Cwd
		var buf bytes.Buffer
		c.Stdout = &buf
		if err := c.Run(); err != nil || buf.Len() == 0 {
			sc.out.WriteString(i18n.T("(没有未提交的 git diff)"))
		} else {
			sc.out.WriteString(strings.TrimRight(diff.Colorize(buf.String()), "\n"))
		}
	case "feedback":
		if len(sc.args) == 0 {
			sc.out.WriteString(i18n.T("用法：/feedback <good|bad> [备注说明]"))
			return true, false
		}
		rating := strings.ToLower(strings.TrimSpace(sc.args[0]))
		if rating != "good" && rating != "bad" {
			sc.out.WriteString(i18n.T("评分仅支持 good 或 bad，例如：/feedback bad 修改遗漏了边界测试"))
			return true, false
		}
		note := strings.TrimSpace(strings.Join(sc.args[1:], " "))
		p, err := ExportHumanFeedback(sc.eng, rating, note)
		if err != nil {
			fmt.Fprintf(&sc.out, i18n.T("保存人工反馈失败：%v"), err)
		} else {
			fmt.Fprintf(&sc.out, i18n.T("✓ 已将脱敏后的对话轨迹与人工评分（%s）写入：%s"), rating, p)
		}
	case "export":
		format := session.FormatMarkdown
		pathArg := ""
		rest := sc.args
		if len(rest) > 0 {
			if f, ok := session.ParseExportFormat(rest[0]); ok && (rest[0] != "" && !strings.ContainsAny(rest[0], `/\.`)) {
				format = f
				rest = rest[1:]
			}
		}
		pathArg = strings.TrimSpace(strings.Join(rest, " "))
		if pathArg == "" {
			ext := "md"
			if format == session.FormatJSON {
				ext = "json"
			}
			pathArg = fmt.Sprintf("forge-session-%s.%s", sc.eng.Tree.ID, ext)
		}
		abs, err := security.ResolveWithin(sc.eng.Cfg.Cwd, pathArg)
		if err != nil {
			fmt.Fprintf(&sc.out, i18n.T("导出路径无效：%v"), err)
			return true, false
		}
		var data []byte
		if format == session.FormatJSON {
			data, err = session.ExportJSON(sc.eng.Tree)
		} else {
			data = []byte(session.ExportMarkdown(sc.eng.Tree))
		}
		if err != nil {
			fmt.Fprintf(&sc.out, i18n.T("导出失败：%v"), err)
			return true, false
		}
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			fmt.Fprintf(&sc.out, i18n.T("创建导出目录失败：%v"), err)
			return true, false
		}
		if err := os.WriteFile(abs, data, 0o600); err != nil {
			fmt.Fprintf(&sc.out, i18n.T("写入导出文件失败：%v"), err)
			return true, false
		}
		fmt.Fprintf(&sc.out, i18n.T("✓ 已导出当前分支（密钥已脱敏）到 %s"), abs)
	case "team", "colony", "ants", "swarm":
		if len(sc.args) > 0 && strings.EqualFold(sc.args[0], "retry") {
			return handleColonyRetry(sc)
		}
		if len(sc.args) == 0 || strings.EqualFold(sc.args[0], "board") || strings.EqualFold(sc.args[0], "status") {
			sc.out.WriteString(team.RenderBoard(sc.eng.TeamBoard.Snapshot()))
			return true, false
		}
		if strings.EqualFold(sc.args[0], "clear") {
			sc.eng.TeamBoard.Clear()
			sc.out.WriteString(i18n.T("已清空 Colony 蚁群看板。"))
			return true, false
		}
		if strings.EqualFold(sc.args[0], "apply") {
			if len(sc.args) < 2 {
				sc.out.WriteString(i18n.T("用法：/colony apply <成员名>（可先用 /colony board 查看成员）"))
				return true, false
			}
			msg, _, err := sc.eng.ApplyTeamWorkerPatch(sc.ctx, sc.args[1])
			if err != nil {
				fmt.Fprintf(&sc.out, i18n.T("合回失败：%v"), err)
			} else {
				sc.out.WriteString(msg)
			}
			return true, false
		}
		report, err := sc.eng.RunTeam(sc.ctx, sc.argStr)
		if err != nil {
			fmt.Fprintf(&sc.out, i18n.T("Colony 蚁群执行失败：%v"), err)
		} else {
			sc.out.WriteString(report)
		}
	case "tools":
		if config.NormalizeToolProfile(sc.eng.Cfg.ToolProfile) == config.ToolProfileMinimal {
			sc.out.WriteString(i18n.T("当前为 minimal 精简模式（仅 6 个核心工具），无需切换延迟加载"))
			return true, false
		}
		sub := ""
		if len(sc.args) > 0 {
			sub = strings.ToLower(strings.TrimSpace(sc.args[0]))
		}
		switch sub {
		case "", "status":
			mode := "full"
			if sc.eng.Cfg.DeferTools {
				mode = "defer"
			}
			fmt.Fprintf(&sc.out, i18n.T("工具加载模式：%s（可用 /tools defer|full|toggle 或 Ctrl+F 切换）"), mode)
		case "defer", "on", "1", "true":
			sc.eng.Cfg.DeferTools = true
			if err := sc.eng.RebuildAgent(); err != nil {
				fmt.Fprintf(&sc.out, i18n.T("切换工具加载模式失败：%v"), err)
			} else {
				sc.out.WriteString(i18n.T("已开启延迟加载工具（仅核心 12 工具，按需 tool_search；Ctrl+F 展开全部）"))
			}
		case "full", "all", "off", "0", "false":
			sc.eng.Cfg.DeferTools = false
			if err := sc.eng.RebuildAgent(); err != nil {
				fmt.Fprintf(&sc.out, i18n.T("切换工具加载模式失败：%v"), err)
			} else {
				sc.out.WriteString(i18n.T("已展开全部工具（Ctrl+F 可切回延迟加载）"))
			}
		case "toggle":
			sc.eng.Cfg.DeferTools = !sc.eng.Cfg.DeferTools
			if err := sc.eng.RebuildAgent(); err != nil {
				fmt.Fprintf(&sc.out, i18n.T("切换工具加载模式失败：%v"), err)
			} else if sc.eng.Cfg.DeferTools {
				sc.out.WriteString(i18n.T("已开启延迟加载工具（仅核心 12 工具，按需 tool_search；Ctrl+F 展开全部）"))
			} else {
				sc.out.WriteString(i18n.T("已展开全部工具（Ctrl+F 可切回延迟加载）"))
			}
		default:
			sc.out.WriteString(i18n.T("用法：/tools [defer|full|toggle]"))
		}
	case "debate":
		if sc.argStr == "" {
			sc.out.WriteString(i18n.T("用法：/debate <架构或技术选型议题>"))
			return true, false
		}
		report, err := sc.eng.RunDebate(sc.ctx, sc.argStr)
		if err != nil {
			fmt.Fprintf(&sc.out, i18n.T("多代理辩论失败：%v"), err)
		} else {
			sc.out.WriteString(report)
		}
	default:
		return false, false
	}
	return true, false
}
