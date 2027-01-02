package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func newAskUserPicker(req tools.AskUserRequest) *PickerState {
	items := make([]PickerItem, 0, len(req.Options))
	for i, opt := range req.Options {
		items = append(items, PickerItem{ID: fmt.Sprintf("%d", i), Label: opt.Label, Detail: opt.Description})
	}
	hint := i18n.T("↑/↓ 选择 · Enter 确认 · Esc 取消")
	if req.AllowFreeText {
		hint = i18n.T("↑/↓ 选择 · 直接输入文字=自由回答 · Enter 确认 · Esc 取消")
	}
	if strings.HasPrefix(strings.TrimSpace(req.Question), tools.PlanReviewPrefix) {
		body := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(req.Question), tools.PlanReviewPrefix))
		body = strings.TrimLeft(body, "：: \n")
		lines := strings.Split(body, "\n")
		for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
		return &PickerState{
			Kind:       "ask_user",
			PlanReview: true,
			Title:      i18n.T("Plan 审阅"),
			Hint:       i18n.T("↑/↓ 选择方案 · PgUp/PgDn 滚动计划 · Enter 批准 · 输入文字=修订反馈 · Esc 取消"),
			Items:      items,
			Body:       lines,
		}
	}
	return &PickerState{Kind: "ask_user", Title: req.Question, Hint: hint, Items: items}
}

func pendingAskFor(m *Model) *pendingAskUser {
	if m.Picker == nil {
		return nil
	}
	v, ok := askUserPending.Load(m.Picker)
	if !ok {
		return nil
	}
	pending, _ := v.(*pendingAskUser)
	return pending
}

func resolveAskUser(m *Model, pending *pendingAskUser, resp tools.AskUserResponse, err error) {
	if m.Picker == nil {
		return
	}
	picker := m.Picker
	m.Picker = nil
	askUserPending.Delete(picker)
	if pending == nil {
		return
	}
	select {
	case pending.msg.reply <- askUserReply{resp: resp, err: err}:
	default:
	}
	switch {
	case err != nil:
		if picker.PlanReview {
			m.AppendEntry(RoleNotice, "", i18n.T("Plan 审阅已取消：")+err.Error())
		} else {
			m.AppendEntry(RoleNotice, "", i18n.T("ask_user 已取消：")+err.Error())
		}
	case picker.PlanReview && pending != nil:
		if tools.PlanReviewApproved(pending.msg.req, resp) {
			m.AppendEntry(RoleNotice, "", i18n.T("Plan 已批准 → ")+resp.Answer+i18n.T("（已自动切换到 Build 模式）"))
		} else {
			detail := strings.TrimSpace(resp.Answer)
			if detail == "" {
				detail = i18n.T("继续修订")
			}
			m.AppendEntry(RoleNotice, "", i18n.T("Plan 未批准，继续留在 Plan 模式：")+detail)
		}
	case resp.Answer != "":
		m.AppendEntry(RoleNotice, "", "ask_user → "+resp.Answer)
	}
}

// Run launches the zero-CGO full-screen terminal TUI powered by Mirelth-Synth v8.0.
// handleTUICommand implements presentation/queue commands that only exist in the
// interactive surface, before they reach the runtime slash dispatcher.
func handleTUICommand(line, firstCmd string, fields []string, m *Model, eng *runtime.Engine) bool {
	switch firstCmd {
	case "/worktree":
		sub := ""
		if len(fields) > 1 {
			sub = strings.ToLower(fields[1])
		}
		switch sub {
		case "", "panel":
			m.Picker = buildWorktreePicker(eng)
		case "list":
			m.AppendEntry(RoleNotice, "", renderWorktreeList(eng))
		case "create", "new":
			name := strings.TrimSpace(strings.Join(fields[2:], " "))
			handleWorktreeSelection(context.Background(), eng, m, "__new__", name)
		case "switch", "use":
			if len(fields) < 3 {
				m.AppendEntry(RoleNotice, "", i18n.T("用法：/worktree switch <路径|分支名>"))
				return true
			}
			query := strings.Join(fields[2:], " ")
			root, list, _ := repoWorktrees(eng)
			matched := ""
			if root != "" && (samePath(root, query) || strings.EqualFold(query, "main") || strings.EqualFold(query, "root")) {
				matched = root
			}
			if matched == "" {
				for _, wt := range list {
					if wt.Branch == query || samePath(wt.Path, query) || strings.HasSuffix(strings.ToLower(wt.Path), strings.ToLower(query)) {
						matched = wt.Path
						break
					}
				}
			}
			if matched == "" {
				m.AppendEntry(RoleError, "", i18n.T("未找到 worktree：")+query)
				return true
			}
			handleWorktreeSelection(context.Background(), eng, m, matched, "")
		case "cleanup", "remove":
			handleWorktreeSelection(context.Background(), eng, m, "__cleanup__", "")
		default:
			m.AppendEntry(RoleNotice, "", i18n.T("用法：/worktree [list|create <名称>|switch <路径>|cleanup]"))
		}
		return true
	case "/team", "/colony", "/ants", "/swarm":
		if len(fields) >= 3 && strings.EqualFold(fields[1], "steer") {
			member := fields[2]
			msg := strings.TrimSpace(strings.Join(fields[3:], " "))
			if msg == "" {
				m.AppendEntry(RoleNotice, "", i18n.T("用法：/team steer <成员> <纠偏指令>"))
				return true
			}
			if eng.TeamBoard == nil || !eng.TeamBoard.Steer(member, msg) {
				m.AppendEntry(RoleError, "", i18n.T("未找到运行中的团队成员：")+member)
				return true
			}
			m.AppendEntry(RoleNotice, "", i18n.T("已向 ")+member+i18n.T(" 注入纠偏指令：")+msg)
			return true
		}
	case "/queue":
		text := strings.TrimSpace(strings.TrimPrefix(line, firstCmd))
		low := strings.ToLower(text)
		if low == "pop" || low == "edit" {
			if len(m.QueuedPrompts) == 0 {
				m.StatusNote = i18n.T("当前没有排队中的追问")
				return true
			}
			m.Input.Set(m.QueuedPrompts[0])
			m.QueuedPrompts = m.QueuedPrompts[1:]
			m.StatusNote = i18n.T("已拉回队头追问到输入框")
			return true
		}
		if low == "clear" {
			m.QueuedPrompts = nil
			m.StatusNote = i18n.T("已清空排队追问")
			return true
		}
		if text == "" {
			m.AppendEntry(RoleNotice, "", i18n.T("用法：/queue <要排队的问题> | /queue pop | /queue clear"))
			return true
		}
		m.QueuedPrompts = append(m.QueuedPrompts, text)
		m.StatusNote = i18n.T("⏳ 已排队 1 条追问")
		m.AppendEntry(RoleNotice, "", i18n.T("已排队，本轮结束后自动发送：")+text)
		return true
	case "/find":
		query := strings.TrimSpace(strings.TrimPrefix(line, firstCmd))
		m.Picker = buildFindPicker(m, query)
		return true
	case "/copy":
		CopyLatestAssistantReply(m)
		return true
	case "/hotkeys":
		m.AppendEntry(RoleNotice, "", i18n.T("快捷键速查：Ctrl+G 配置向导 · Shift+Tab/Ctrl+P 切换模式 · Alt+A 蚁群面板 · Alt+T 任务面板 · Alt+E 轨迹折叠 · Alt+P 切模型 · Ctrl+Y 复制回复 · Ctrl+R 搜历史 · Ctrl+S 搜对话 · Ctrl+Z 撤销 · Ctrl+←/→ 按词移动 · Esc×2 回溯 · Ctrl+F 展开/延迟工具 · Shift+Enter 换行 · Ctrl+V 粘贴文本/贴图 · Ctrl+O 工具输出 · Ctrl+T 思考 · Ctrl+X 外部编辑器 · Alt+M 鼠标选区 · Esc 中止 · Ctrl+C×2 退出"))
		return true
	case "/keybindings":
		sub := ""
		if len(fields) > 1 {
			sub = strings.ToLower(fields[1])
		}
		if sub == "init" {
			p, err := WriteSampleKeyBindings(eng.Cfg.DataDir)
			if err != nil {
				m.AppendEntry(RoleError, "", i18n.T("生成 keybindings.json 失败：")+err.Error())
			} else {
				m.AppendEntry(RoleNotice, "", fmt.Sprintf(i18n.T("✓ 已生成默认快捷键模板：%s（修改后执行 /reload 立即生效）"), p))
			}
			return true
		}
		m.AppendEntry(RoleNotice, "", FormatKeyBindings(m.Bindings))
		return true
	case "/reload":
		kb, kerr := LoadKeyBindings(eng.Cfg.DataDir)
		if kerr != nil {
			m.AppendEntry(RoleError, "", i18n.T("重载 keybindings.json 失败：")+kerr.Error())
		} else {
			m.Bindings = kb
		}
		if rerr := eng.RebuildAgent(); rerr != nil {
			m.AppendEntry(RoleError, "", i18n.T("重载运行时配置失败：")+rerr.Error())
		} else if kerr == nil {
			m.StatusNote = i18n.T("✓ 已热重载快捷键与代理配置")
			m.AppendEntry(RoleNotice, "", i18n.T("✓ 已热重载 keybindings.json 与代理配置"))
		}
		return true
	case "/plan", "/ask", "/build", "/auto":
		if m.Streaming {
			m.StatusNote = i18n.T("当前回合进行中，结束后再切换模式")
			return true
		}
		switch firstCmd {
		case "/plan":
			applyMode(eng, m, config.ModePlan)
		case "/ask":
			applyMode(eng, m, config.ModeAsk)
		case "/build":
			applyMode(eng, m, config.ModeBuild)
		case "/auto":
			requestAutoMode(eng, m)
		}
		return true
	case "/statusline":
		mode := ""
		if len(fields) > 1 {
			mode = strings.ToLower(fields[1])
		}
		switch mode {
		case "compact", "on":
			m.CompactStatus = true
		case "full", "off":
			m.CompactStatus = false
		default:
			m.AppendEntry(RoleNotice, "", i18n.T("用法：/statusline compact|full（compact 隐藏费用与思考强度）"))
			return true
		}
		eng.Cfg.StatuslineCompact = m.CompactStatus
		if err := config.SaveNonSensitive(eng.Cfg); err != nil {
			m.AppendEntry(RoleError, "", fmt.Sprintf(i18n.T("保存状态栏设置失败：%v"), err))
		} else {
			m.AppendEntry(RoleNotice, "", i18n.T("✓ 状态栏设置已更新"))
		}
		return true
	case "/theme":
		mode := ""
		if len(fields) > 1 {
			mode = strings.ToLower(fields[1])
		}
		switch mode {
		case "mono", "light", "none":
			m.Mono = true
			eng.Cfg.Theme = "mono"
		case "color", "dark", "auto":
			m.Mono = false
			eng.Cfg.Theme = "auto"
		default:
			m.AppendEntry(RoleNotice, "", i18n.T("用法：/theme mono|color（mono 关闭 ANSI 颜色）"))
			return true
		}
		if err := config.SaveNonSensitive(eng.Cfg); err != nil {
			m.AppendEntry(RoleError, "", fmt.Sprintf(i18n.T("保存主题失败：%v"), err))
		} else {
			m.AppendEntry(RoleNotice, "", i18n.T("✓ 主题已更新"))
		}
		return true
	}
	return false
}

// buildDigestPicker lists pending Morning Digest entries for one-click approve
// or rollback inside the TUI.
func buildDigestPicker(eng *runtime.Engine) *PickerState {
	if eng == nil {
		return nil
	}
	entries, err := team.NewDigestStore(eng.Cfg.DataDir).List()
	if err != nil || len(entries) == 0 {
		return nil
	}
	var items []PickerItem
	for _, e := range entries {
		if !strings.EqualFold(e.Status, "pending") {
			continue
		}
		items = append(items, PickerItem{
			ID:     e.ID,
			Label:  e.ID,
			Detail: fmt.Sprintf("[%s] %s · %s", e.Tier, e.WorkerID, e.Reason),
		})
	}
	if len(items) == 0 {
		return nil
	}
	return &PickerState{
		Kind:  "digest",
		Title: i18n.T("Morning Digest 待审队列"),
		Hint:  i18n.T("Enter 批准并合并 · r 回滚拒绝 · Esc 关闭"),
		Items: items,
	}
}

// buildPermissionsPicker mines audit.jsonl for repeated manual approvals so
// the user can persist a least-privilege Allow rule with one keystroke.
func buildPermissionsPicker(eng *runtime.Engine) *PickerState {
	if eng == nil {
		return nil
	}
	auditPath := filepath.Join(eng.Cfg.DataDir, "audit.jsonl")
	sugs, _, _, err := security.SuggestAllowRulesFromFile(auditPath, 3)
	if err != nil || len(sugs) == 0 {
		return nil
	}
	items := make([]PickerItem, 0, len(sugs))
	for _, s := range sugs {
		spec := fmt.Sprintf("allow:%s:%s", s.Rule.Tool, s.Rule.Pattern)
		items = append(items, PickerItem{
			ID:     spec,
			Label:  spec,
			Detail: fmt.Sprintf(i18n.T("%d 次人工放行（%.0f%%）"), s.Approvals, s.Share*100),
		})
	}
	return &PickerState{
		Kind:  "permissions",
		Title: i18n.T("最小权限 Allow 建议"),
		Hint:  i18n.T("Enter 保存到项目策略 · Esc 关闭"),
		Items: items,
	}
}

// applyTurnOutputMode refreshes the UI-owned mode snapshot from the turn's
// final mode. The TurnOutput arrives over the event-loop channel, which gives
// the turn goroutine's exit_plan_mode write a happens-before edge, so the TUI
// never reads eng.Cfg.Mode while a turn is running.
func applyTurnOutputMode(m *Model, out *runtime.TurnOutput) {
	if m == nil || out == nil || out.Mode == "" {
		return
	}
	m.Mode = out.Mode
}

// syncModeFromEngine refreshes the UI snapshot after an idle slash command
// (for example /plan, /build, /agent) has mutated the engine mode. It is only
// safe when no turn goroutine is running.
func syncModeFromEngine(m *Model, eng *runtime.Engine) {
	if m == nil || eng == nil || m.Streaming {
		return
	}
	m.Mode = eng.Cfg.Mode
}

func applyMode(eng *runtime.Engine, m *Model, target config.Mode) {
	if !target.IsValid() {
		target = config.ModeBuild
	}
	m.Mode = target
	eng.Cfg.Mode = target
	if target == config.ModeAuto {
		if eng.Guard != nil && eng.Guard.Policy != nil {
			eng.Guard.Policy.SetMode(config.ApprovalNever)
			eng.Cfg.Approval = eng.Guard.Policy.Mode()
		} else {
			eng.Cfg.Approval = config.ApprovalNever
		}
		m.StatusNote = i18n.T("已切换到 Auto（全自动免审批）模式")
	} else {
		base := m.BaseApproval
		if base == "" {
			base = config.ApprovalWrites
		}
		if eng.Guard != nil && eng.Guard.Policy != nil {
			eng.Guard.Policy.SetMode(base)
			eng.Cfg.Approval = eng.Guard.Policy.Mode()
		} else {
			eng.Cfg.Approval = base
		}
		switch target {
		case config.ModePlan:
			m.StatusNote = i18n.T("已切换到 Plan（只读规划）模式")
		case config.ModeAsk:
			m.StatusNote = i18n.T("已切换到 Ask（纯问答只读）模式")
		default:
			m.StatusNote = i18n.T("已切换到 Build（读写执行）模式")
		}
	}
	_ = eng.RebuildAgent()
}

func requestAutoMode(eng *runtime.Engine, m *Model) {
	if m.AutoConfirmed {
		applyMode(eng, m, config.ModeAuto)
		return
	}
	m.CloseCompletions()
	m.Picker = &PickerState{
		Kind:  "auto_confirm",
		Title: i18n.T("确认切换到 Auto（全自动免审批）模式？"),
		Hint:  i18n.T("↑/↓ 选择 · Enter 确认 · Esc 取消"),
		Items: []PickerItem{
			{
				ID:     "confirm",
				Label:  i18n.T("确认开启 Auto 模式"),
				Detail: i18n.T("写文件与执行命令将自动放行（保留快照与安全黑名单），本会话不再重复确认"),
			},
			{
				ID:     "cancel",
				Label:  i18n.T("取消（保持当前模式）"),
				Detail: i18n.T("继续使用当前模式（按 Esc 也可取消）"),
			},
		},
	}
}

func togglePlanBuild(eng *runtime.Engine, m *Model) {
	if m.Streaming {
		m.StatusNote = i18n.T("当前回合进行中，结束后再切换模式")
		return
	}
	if m.Mode == "" {
		m.Mode = eng.Cfg.Mode
	}
	switch m.Mode {
	case config.ModeBuild:
		applyMode(eng, m, config.ModePlan)
	case config.ModePlan:
		applyMode(eng, m, config.ModeAsk)
	case config.ModeAsk:
		requestAutoMode(eng, m)
	case config.ModeAuto:
		applyMode(eng, m, config.ModeBuild)
	default:
		applyMode(eng, m, config.ModePlan)
	}
}

func toggleDeferTools(eng *runtime.Engine, m *Model) {
	if m.Streaming {
		m.StatusNote = i18n.T("当前回合进行中，结束后再切换工具加载模式")
		return
	}
	if config.NormalizeToolProfile(eng.Cfg.ToolProfile) == config.ToolProfileMinimal {
		m.StatusNote = i18n.T("当前为 minimal 精简模式（仅 6 个核心工具），无需切换延迟加载")
		return
	}
	eng.Cfg.DeferTools = !eng.Cfg.DeferTools
	if err := eng.RebuildAgent(); err != nil {
		m.StatusNote = i18n.T("切换工具加载模式失败：") + err.Error()
		return
	}
	if eng.Cfg.DeferTools {
		m.StatusNote = i18n.T("已开启延迟加载工具（仅核心 12 工具，按需 tool_search；Ctrl+F 展开全部）")
	} else {
		m.StatusNote = i18n.T("已展开全部工具（Ctrl+F 可切回延迟加载）")
	}
}

// SynthVersion exposes Synth runtime version string cleanly.
func SynthVersion() string { return synth.Version }

func hydrateFromTree(eng *runtime.Engine, m *Model) {
	if eng == nil || eng.Tree == nil {
		return
	}
	m.ClearTranscript()
	for _, n := range eng.Tree.ActiveContextPath() {
		switch n.Role {
		case "user":
			m.AppendEntry(RoleUser, "", n.Content)
		case "assistant":
			m.AppendEntry(RoleAssistant, "", n.Content)
		case "summary":
			m.AppendEntry(RoleNotice, i18n.T("上下文压缩摘要"), n.Content)
		}
	}
}

func handleAskUserEnter(m *Model) {
	pending := pendingAskFor(m)
	if pending == nil {
		m.Picker = nil
		return
	}
	resp, err := pending.ui.Confirm()
	if err != nil {
		m.StatusNote = err.Error()
		return
	}
	resolveAskUser(m, pending, resp, nil)
}

func buildTreePicker(tree *session.Tree) *PickerState {
	_, br, head := tree.SnapshotMeta()
	p := &PickerState{
		Kind:  "tree",
		Title: fmt.Sprintf(i18n.T("会话分支树（当前分支: %s · HEAD: %s）"), br, head),
		Hint:  i18n.T("Enter 切换节点 · f 从节点分叉 · Esc 关闭"),
	}
	for i := len(tree.Order) - 1; i >= 0; i-- {
		id := tree.Order[i]
		n := tree.Nodes[id]
		if n == nil {
			continue
		}
		preview := strings.Join(strings.Fields(n.Content), " ")
		if rs := []rune(preview); len(rs) > 48 {
			preview = string(rs[:48]) + "…"
		}
		tag := fmt.Sprintf("[%s|%s]", n.Branch, n.Role)
		if n.ID == head {
			tag += " HEAD"
		}
		p.Items = append(p.Items, PickerItem{
			ID:     n.ID,
			Label:  fmt.Sprintf("%-5s %s", n.ID, tag),
			Detail: preview,
		})
	}
	return p
}

func buildResumePicker(eng *runtime.Engine) *PickerState {
	list, err := session.ListSessions(eng.Cfg.DataDir, eng.Cfg.Cwd, 15)
	if err != nil || len(list) == 0 {
		list, err = session.ListSessions(eng.Cfg.DataDir, "", 15)
	}
	if err != nil || len(list) == 0 {
		return nil
	}
	p := &PickerState{
		Kind:  "resume",
		Title: i18n.T("恢复历史会话"),
		Hint:  i18n.T("↑/↓ 选择 · Enter 恢复 · Esc 关闭"),
	}
	curID, _, _ := eng.Tree.SnapshotMeta()
	for _, s := range list {
		mark := ""
		if curID != "" && s.ID == curID {
			mark = i18n.T(" (当前)")
		}
		p.Items = append(p.Items, PickerItem{
			ID:     s.ID,
			Label:  fmt.Sprintf("%-18s %s%s", s.ID, time.UnixMilli(s.UpdatedAt).Format("01-02 15:04"), mark),
			Detail: fmt.Sprintf(i18n.T("[%s|%d条] %s"), s.CurrentBranch, s.NodeCount, s.Title),
		})
	}
	return p
}

// buildModelPicker opens a keyboard-driven model chooser for the active
// provider. Typing filters, ↑/↓ moves, Enter applies, Esc cancels.
func buildModelPicker(cfg config.Config) *PickerState {
	models := config.SearchCatalog("", cfg.Provider, 300)
	if len(models) == 0 {
		models = config.SearchCatalog("", "", 300)
	}
	p := &PickerState{
		Kind:  "model",
		Title: fmt.Sprintf(i18n.T("选择模型（服务商: %s）"), cfg.Provider),
		Hint:  i18n.T("输入筛选 · ↑/↓ 选择 · Enter 切换 · Esc 关闭"),
	}
	for _, m := range models {
		detail := fmt.Sprintf("%s · %s", m.Provider, config.FormatContextLength(m.Context))
		if m.Input > 0 || m.OutputCost > 0 {
			detail += fmt.Sprintf(i18n.T(" · $%.2f/$%.2f 每 1M"), m.Input, m.OutputCost)
		}
		if m.ID == cfg.Model {
			detail += i18n.T(" (当前)")
		}
		p.Items = append(p.Items, PickerItem{ID: m.ID, Label: m.ID, Detail: detail})
	}
	p.All = append([]PickerItem(nil), p.Items...)
	return p
}

func buildThinkingPicker(cfg config.Config) *PickerState {
	cur := cfg.ThinkingEffort
	if cur == "" {
		cur = config.ThinkingMedium
	}
	levels := []struct {
		id     config.ThinkingEffort
		detail string
	}{
		{config.ThinkingOff, i18n.T("关闭（最快直接输出）")},
		{config.ThinkingLow, i18n.T("轻度思考（简明推理）")},
		{config.ThinkingMedium, i18n.T("均衡（推荐日常编程）")},
		{config.ThinkingHigh, i18n.T("深度思考（复杂架构与排错）")},
	}
	p := &PickerState{
		Kind:  "thinking",
		Title: fmt.Sprintf(i18n.T("选择思考强度（当前: %s）"), cur),
		Hint:  i18n.T("↑/↓ 选择 · Enter 应用 · Esc 关闭"),
	}
	for i, lv := range levels {
		detail := lv.detail
		if lv.id == cur {
			detail += i18n.T(" (当前)")
			p.Idx = i
		}
		p.Items = append(p.Items, PickerItem{ID: string(lv.id), Label: string(lv.id), Detail: detail})
	}
	return p
}

func buildSkillsPicker(eng *runtime.Engine) *PickerState {
	skills := tools.LoadSkills(eng.Cfg.Cwd, eng.Cfg.DataDir)
	if len(skills) == 0 {
		return nil
	}
	p := &PickerState{
		Kind:  "skills",
		Title: fmt.Sprintf(i18n.T("选择 Agent Skill（共 %d 个）"), len(skills)),
		Hint:  i18n.T("输入筛选 · ↑/↓ 选择 · Enter 使用 · Esc 关闭"),
	}
	for _, s := range skills {
		p.Items = append(p.Items, PickerItem{
			ID:     s.Name,
			Label:  fmt.Sprintf("%s [%s]", s.Name, s.Source),
			Detail: s.Description,
		})
	}
	p.All = append([]PickerItem(nil), p.Items...)
	return p
}

func buildContextPicker(cfg config.Config) *PickerState {
	presets := []struct {
		id  string
		tok int
	}{
		{"32k", 32000},
		{"64k", 64000},
		{"128k", 128000},
		{"200k", 200000},
		{"1M", 1000000},
	}
	cur := cfg.ContextLength
	p := &PickerState{
		Kind:  "context",
		Title: fmt.Sprintf(i18n.T("选择上下文长度（当前: %s）"), config.FormatContextLength(cur)),
		Hint:  i18n.T("↑/↓ 选择 · Enter 应用 · Esc 关闭"),
	}
	for i, pr := range presets {
		detail := fmt.Sprintf("%d tokens", pr.tok)
		if cur > 0 && (cur == pr.tok || (pr.id == "1M" && cur >= 1000000) || (pr.id == "128k" && cur == 131072) || (pr.id == "64k" && cur == 65536) || (pr.id == "32k" && cur == 32768)) {
			detail += i18n.T(" (当前)")
			p.Idx = i
		}
		p.Items = append(p.Items, PickerItem{ID: pr.id, Label: pr.id, Detail: detail})
	}
	return p
}

func buildProviderPicker(cfg config.Config) *PickerState {
	p := &PickerState{
		Kind:  "provider",
		Title: fmt.Sprintf(i18n.T("选择模型服务商（当前: %s）"), cfg.Provider),
		Hint:  i18n.T("输入筛选 · ↑/↓ 选择 · Enter 切换 · Esc 关闭"),
	}
	for i, name := range config.ProviderOrder {
		detail := ""
		if name == cfg.Provider {
			detail = i18n.T("当前")
			p.Idx = i
		}
		p.Items = append(p.Items, PickerItem{ID: name, Label: name, Detail: detail})
	}
	p.All = append([]PickerItem(nil), p.Items...)
	return p
}

func buildToolsPicker(cfg config.Config) *PickerState {
	cur := "full"
	if cfg.DeferTools {
		cur = "defer"
	}
	opts := []struct {
		id     string
		label  string
		detail string
	}{
		{"defer", "defer", i18n.T("延迟加载：仅核心 12 工具，按需 tool_search")},
		{"full", "full", i18n.T("展开全部工具")},
	}
	p := &PickerState{
		Kind:  "tools",
		Title: fmt.Sprintf(i18n.T("选择工具加载模式（当前: %s）"), cur),
		Hint:  i18n.T("↑/↓ 选择 · Enter 应用 · Esc 关闭"),
	}
	for i, o := range opts {
		detail := o.detail
		if o.id == cur {
			detail += i18n.T(" (当前)")
			p.Idx = i
		}
		p.Items = append(p.Items, PickerItem{ID: o.id, Label: o.label, Detail: detail})
	}
	return p
}

func buildLanguagePicker() *PickerState {
	cur := string(i18n.Current())
	opts := []struct {
		id     string
		detail string
	}{
		{"zh", i18n.T("简体中文")},
		{"en", i18n.T("English")},
		{"auto", i18n.T("跟随系统语言")},
	}
	p := &PickerState{
		Kind:  "language",
		Title: fmt.Sprintf(i18n.T("选择界面语言（当前: %s）"), cur),
		Hint:  i18n.T("↑/↓ 选择 · Enter 应用 · Esc 关闭"),
	}
	for i, o := range opts {
		detail := o.detail
		if o.id == cur {
			detail += i18n.T(" (当前)")
			p.Idx = i
		}
		p.Items = append(p.Items, PickerItem{ID: o.id, Label: o.id, Detail: detail})
	}
	return p
}

func buildThemePicker(m *Model) *PickerState {
	cur := "color"
	if m != nil && m.Mono {
		cur = "mono"
	}
	opts := []struct {
		id     string
		detail string
	}{
		{"color", i18n.T("彩色 TrueColor 主题")},
		{"mono", i18n.T("单色无 ANSI 主题")},
	}
	p := &PickerState{
		Kind:  "theme",
		Title: fmt.Sprintf(i18n.T("选择主题（当前: %s）"), cur),
		Hint:  i18n.T("↑/↓ 选择 · Enter 应用 · Esc 关闭"),
	}
	for i, o := range opts {
		detail := o.detail
		if o.id == cur {
			detail += i18n.T(" (当前)")
			p.Idx = i
		}
		p.Items = append(p.Items, PickerItem{ID: o.id, Label: o.id, Detail: detail})
	}
	return p
}

func buildStatuslinePicker(m *Model) *PickerState {
	cur := "full"
	if m != nil && m.CompactStatus {
		cur = "compact"
	}
	opts := []struct {
		id     string
		detail string
	}{
		{"full", i18n.T("完整状态栏：含费用与思考强度")},
		{"compact", i18n.T("紧凑状态栏")},
	}
	p := &PickerState{
		Kind:  "statusline",
		Title: fmt.Sprintf(i18n.T("选择状态栏密度（当前: %s）"), cur),
		Hint:  i18n.T("↑/↓ 选择 · Enter 应用 · Esc 关闭"),
	}
	for i, o := range opts {
		detail := o.detail
		if o.id == cur {
			detail += i18n.T(" (当前)")
			p.Idx = i
		}
		p.Items = append(p.Items, PickerItem{ID: o.id, Label: o.id, Detail: detail})
	}
	return p
}

func buildAgentsPicker(eng *runtime.Engine) *PickerState {
	p := &PickerState{
		Kind:  "agents",
		Title: fmt.Sprintf(i18n.T("选择 Agent 预设或子代理角色（当前预设: %s）"), eng.Cfg.PromptAgent),
		Hint:  i18n.T("输入筛选 · ↑/↓ 选择 · Enter 切换/选用 · Esc 关闭"),
	}
	for i, preset := range config.AgentPresets {
		detail := i18n.T("顶层 Agent 预设")
		if preset == eng.Cfg.PromptAgent {
			detail += i18n.T(" (当前)")
			p.Idx = i
		}
		p.Items = append(p.Items, PickerItem{
			ID:     "preset:" + preset,
			Label:  preset + " [preset]",
			Detail: detail,
		})
	}
	for _, r := range team.ListRoles(eng.Cfg.Cwd, eng.Cfg.DataDir) {
		mode := i18n.T("可写")
		if r.ReadOnly {
			mode = i18n.T("只读")
		}
		p.Items = append(p.Items, PickerItem{
			ID:     "role:" + r.Name,
			Label:  fmt.Sprintf("%s [%s|%s]", r.Name, r.Source, mode),
			Detail: r.Description,
		})
	}
	p.All = append([]PickerItem(nil), p.Items...)
	return p
}

func buildCheckpointsPicker(eng *runtime.Engine) *PickerState {
	if eng == nil || eng.Snapshots == nil {
		return nil
	}
	list := eng.Snapshots.List()
	if len(list) == 0 {
		return nil
	}
	p := &PickerState{
		Kind:  "checkpoints",
		Title: fmt.Sprintf(i18n.T("选择快照检查点回滚（共 %d 个）"), len(list)),
		Hint:  i18n.T("↑/↓ 选择 · Enter 回滚 · Esc 关闭"),
	}
	for i := len(list) - 1; i >= 0; i-- {
		snap := list[i]
		p.Items = append(p.Items, PickerItem{
			ID:     strconv.Itoa(snap.ID),
			Label:  fmt.Sprintf("#%d %s", snap.ID, time.UnixMilli(snap.CreatedAt).Format("01-02 15:04:05")),
			Detail: snap.Label,
		})
	}
	return p
}

func buildTodoPicker(m *Model, eng *runtime.Engine) *PickerState {
	var items []tools.TodoItem
	if m != nil && len(m.Todos) > 0 {
		items = m.Todos
	} else if eng != nil && eng.Todos != nil {
		items = eng.Todos.List()
	}
	if len(items) == 0 {
		return nil
	}
	done, inProgress, pending := 0, 0, 0
	hasGroup := false
	type groupAgg struct {
		name  string
		done  int
		total int
		doing bool
	}
	var groupOrder []string
	groupMap := map[string]*groupAgg{}
	for _, it := range items {
		switch it.Status {
		case "done":
			done++
		case "in_progress":
			inProgress++
		default:
			pending++
		}
		g := strings.TrimSpace(it.Group)
		if g != "" {
			hasGroup = true
		} else {
			g = i18n.T("默认")
		}
		agg, ok := groupMap[g]
		if !ok {
			agg = &groupAgg{name: g}
			groupMap[g] = agg
			groupOrder = append(groupOrder, g)
		}
		agg.total++
		if it.Status == "done" {
			agg.done++
		} else if it.Status == "in_progress" {
			agg.doing = true
		}
	}
	total := len(items)
	pct := (done * 100) / total
	const barW = 16
	filled := (done * barW) / total
	bar := strings.Repeat("█", filled) + strings.Repeat("░", barW-filled)
	p := &PickerState{
		Kind:  "todo",
		Title: fmt.Sprintf(i18n.T("任务清单 · %d/%d 完成 (%d%%)"), done, total, pct),
		Hint:  i18n.T("↑/↓ 选择 · Enter 切换状态 · Esc 关闭"),
		Body: []string{
			fmt.Sprintf(i18n.T("\x1b[38;2;64;214;178m%s\x1b[0m  %d%%  ·  ✓ %d  ◉ %d  ○ %d"), bar, pct, done, inProgress, pending),
		},
	}
	if hasGroup {
		for _, gName := range groupOrder {
			agg := groupMap[gName]
			gIcon := "○"
			if agg.done == agg.total {
				gIcon = "\x1b[32m✓\x1b[0m"
			} else if agg.doing {
				gIcon = "\x1b[38;2;92;156;255m◉\x1b[0m"
			}
			p.Body = append(p.Body, fmt.Sprintf("%s %s \x1b[90m%d/%d\x1b[0m", gIcon, agg.name, agg.done, agg.total))
		}
	}
	for i, it := range items {
		icon := "○"
		statusText := i18n.T("待办")
		switch it.Status {
		case "done":
			icon = "✓"
			statusText = i18n.T("已完成")
		case "in_progress":
			icon = "◉"
			statusText = i18n.T("进行中")
		}
		detail := statusText
		if g := strings.TrimSpace(it.Group); g != "" {
			detail = fmt.Sprintf("[%s] %s", g, statusText)
		}
		p.Items = append(p.Items, PickerItem{
			ID:     strconv.Itoa(i),
			Label:  fmt.Sprintf("%s %s", icon, it.Content),
			Detail: detail,
		})
	}
	return p
}

func buildTasksPicker(eng *runtime.Engine) *PickerState {
	if eng == nil || eng.Tasks == nil {
		return nil
	}
	list := eng.Tasks.List()
	if len(list) == 0 {
		return nil
	}
	p := &PickerState{
		Kind:  "tasks",
		Title: fmt.Sprintf(i18n.T("后台任务（共 %d 个）"), len(list)),
		Hint:  i18n.T("↑/↓ 选择 · Enter 查看日志 · k 终止 · Esc 关闭"),
	}
	for _, t := range list {
		p.Items = append(p.Items, PickerItem{
			ID:     t.ID,
			Label:  fmt.Sprintf("%s [%s]", t.ID, t.Status),
			Detail: t.Command,
		})
	}
	return p
}

func buildColonyHubPicker(eng *runtime.Engine) *PickerState {
	if eng == nil || eng.TeamBoard == nil {
		return nil
	}
	snap := eng.TeamBoard.Snapshot()
	if len(snap.Workers) == 0 {
		return nil
	}
	p := &PickerState{
		Kind:  "colony_hub",
		Title: fmt.Sprintf(i18n.T("Colony 蚁群监控台 · %d/%d 完成 · %s"), snap.DoneCount(), len(snap.Workers), snap.Goal),
		Hint:  i18n.T("↑/↓ 选择 · Enter 详情 · a 合回 · s 纠偏 · r 刷新 · Esc 关闭"),
	}
	for _, w := range snap.Workers {
		icon := "○"
		switch w.Status {
		case team.StatusRunning:
			icon = "⠋"
		case team.StatusCompleted:
			icon = "✓"
		case team.StatusFailed:
			icon = "✗"
		case team.StatusCancelled:
			icon = "⊘"
		}
		modeTag := "ro"
		if !w.ReadOnly {
			if w.WorktreePath != "" {
				modeTag = "wt"
			} else {
				modeTag = "rw"
			}
		}
		dur := ""
		if w.Duration > 0 {
			dur = fmt.Sprintf(" %.1fs", w.Duration.Seconds())
		}
		detail := w.Summary
		if len(w.ChangedFiles) > 0 {
			state := i18n.T("待合回")
			if w.PatchApplied {
				state = i18n.T("已合回")
			}
			detail = fmt.Sprintf(i18n.T("%d 文件 (%s) · %s"), len(w.ChangedFiles), state, detail)
		}
		if w.Error != "" {
			detail = "err: " + w.Error
		}
		p.Items = append(p.Items, PickerItem{
			ID:     w.Name,
			Label:  fmt.Sprintf("%s %s [%s|%s]%s", icon, w.Name, w.Role, modeTag, dur),
			Detail: detail,
		})
	}
	refreshColonyHubBody(p, snap)
	return p
}

func refreshColonyHubBody(p *PickerState, snap team.BoardSnapshot) {
	if p == nil || p.Kind != "colony_hub" || len(p.Items) == 0 || p.Idx < 0 || p.Idx >= len(p.Items) {
		return
	}
	targetName := p.Items[p.Idx].ID
	var wk *team.WorkerState
	for i := range snap.Workers {
		if snap.Workers[i].Name == targetName {
			wk = &snap.Workers[i]
			break
		}
	}
	if wk == nil {
		p.Body = nil
		return
	}
	var lines []string
	meta := fmt.Sprintf(i18n.T("状态: %s · 模型: %s"), wk.Status, wk.Model)
	if wk.Branch != "" {
		meta += i18n.T(" · 分支: ") + wk.Branch
	}
	lines = append(lines, meta)
	if wk.Task != "" {
		lines = append(lines, i18n.T("任务: ")+strings.Join(strings.Fields(wk.Task), " "))
	}
	if len(wk.ChangedFiles) > 0 {
		lines = append(lines, i18n.T("改动: ")+strings.Join(wk.ChangedFiles, ", "))
	}
	if wk.Error != "" {
		lines = append(lines, i18n.T("错误: ")+wk.Error)
	}
	if wk.ReviewStatus != "" || wk.MergeStatus != "" {
		lines = append(lines, fmt.Sprintf(i18n.T("审查: %s · 合并门禁: %s"), wk.ReviewStatus, wk.MergeStatus))
	}
	preview := strings.TrimSpace(wk.FullOutput)
	if preview == "" {
		preview = strings.TrimSpace(wk.Summary)
	}
	if preview != "" {
		pLines := strings.Split(preview, "\n")
		maxTail := max(1, 12-len(lines))
		if len(pLines) > maxTail {
			pLines = pLines[len(pLines)-maxTail:]
		}
		lines = append(lines, pLines...)
	}
	if len(lines) > 12 {
		lines = lines[:12]
	}
	p.Body = lines
}

func formatColonyWorkerDetail(snap team.BoardSnapshot, name string) string {
	for _, w := range snap.Workers {
		if w.Name != name {
			continue
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, i18n.T("## 蚂蚁 `%s`（%s · %s · %s）\n"), w.Name, w.Role, w.Model, w.Status)
		if w.Branch != "" {
			fmt.Fprintf(&sb, i18n.T("- 分支：`%s`\n"), w.Branch)
		}
		if w.Task != "" {
			fmt.Fprintf(&sb, i18n.T("- 任务：%s\n"), w.Task)
		}
		if len(w.ChangedFiles) > 0 {
			fmt.Fprintf(&sb, i18n.T("- 改动文件：`%s`\n"), strings.Join(w.ChangedFiles, "`, `"))
		}
		if w.Error != "" {
			fmt.Fprintf(&sb, i18n.T("- 错误：%s\n"), w.Error)
		}
		if strings.TrimSpace(w.FullOutput) != "" {
			sb.WriteString("\n" + strings.TrimSpace(w.FullOutput) + "\n")
		} else if strings.TrimSpace(w.Summary) != "" {
			sb.WriteString("\n" + strings.TrimSpace(w.Summary) + "\n")
		}
		if strings.TrimSpace(w.PatchText) != "" {
			sb.WriteString("\n```diff\n" + strings.TrimSpace(w.PatchText) + "\n```")
		}
		return strings.TrimSpace(sb.String())
	}
	return ""
}

func cycleQuickModel(ctx context.Context, eng *runtime.Engine, m *Model, refreshBanner func()) {
	if m.Streaming {
		m.StatusNote = i18n.T("当前回合进行中，结束后再切换模型")
		return
	}
	models := config.SearchCatalog("", eng.Cfg.Provider, 8)
	var ring []string
	seen := map[string]bool{}
	for _, cm := range models {
		if cm.ID != "" && !seen[cm.ID] {
			seen[cm.ID] = true
			ring = append(ring, cm.ID)
		}
	}
	if eng.Cfg.Model != "" && !seen[eng.Cfg.Model] {
		ring = append([]string{eng.Cfg.Model}, ring...)
	}
	if len(ring) <= 1 {
		m.StatusNote = i18n.T("当前服务商没有其他可轮切模型（可用 /model 搜索切换）")
		return
	}
	curIdx := 0
	for i, id := range ring {
		if id == eng.Cfg.Model {
			curIdx = i
			break
		}
	}
	next := ring[(curIdx+1)%len(ring)]
	if out, _ := runtime.ExecuteSlash(ctx, eng, "/model "+next, &m.PendingImages); out != "" {
		m.AppendEntry(RoleNotice, "", out)
	}
	m.StatusNote = fmt.Sprintf(i18n.T("已轮切模型为 %s（Alt+P 继续切换）"), eng.Cfg.Model)
	if refreshBanner != nil {
		refreshBanner()
	}
}

func buildHistoryPicker(m *Model) *PickerState {
	raw := m.Input.History()
	p := &PickerState{
		Kind:  "history",
		Title: fmt.Sprintf(i18n.T("历史输入搜索（共 %d 条）"), len(raw)),
		Hint:  i18n.T("输入筛选 · ↑/↓ 选择 · Enter 填入输入框 · Esc 关闭"),
	}
	for i := len(raw) - 1; i >= 0; i-- {
		s := raw[i]
		first := strings.SplitN(s, "\n", 2)[0]
		detail := ""
		if strings.Contains(s, "\n") {
			detail = fmt.Sprintf(i18n.T("%d 行"), PasteLineCount(s))
		}
		p.Items = append(p.Items, PickerItem{
			ID:     s,
			Label:  TruncateVisual(first, 60),
			Detail: detail,
		})
	}
	p.All = append([]PickerItem(nil), p.Items...)
	return p
}

func buildFindPicker(m *Model, initialQuery string) *PickerState {
	p := &PickerState{
		Kind:   "find",
		Title:  i18n.T("搜索当前对话"),
		Hint:   i18n.T("输入关键词 · ↑/↓ 选择 · Enter 跳转并高亮 · Esc 关闭"),
		Filter: strings.TrimSpace(initialQuery),
	}
	for i, e := range m.Entries {
		if strings.TrimSpace(e.Body) == "" {
			continue
		}
		snippet := strings.ReplaceAll(strings.TrimSpace(e.Body), "\r\n", " ")
		snippet = strings.ReplaceAll(snippet, "\n", " ")
		p.Items = append(p.Items, PickerItem{
			ID:     strconv.Itoa(i),
			Label:  fmt.Sprintf("[%s] %s", e.Role, TruncateVisual(snippet, 56)),
			Detail: e.Title,
		})
	}
	p.All = append([]PickerItem(nil), p.Items...)
	filterModelPicker(p)
	return p
}

func buildRewindPicker(m *Model, eng *runtime.Engine) *PickerState {
	p := &PickerState{
		Kind:  "rewind",
		Title: i18n.T("回溯并重编辑"),
		Hint:  i18n.T("↑/↓ 选择 · Enter 回滚并填入原消息 · Esc 关闭"),
	}
	if eng != nil && eng.Snapshots != nil {
		snaps := eng.Snapshots.List()
		for i := len(snaps) - 1; i >= 0; i-- {
			snap := snaps[i]
			prompt := ""
			if m != nil {
				prompt = m.LastPrompt
			}
			p.Items = append(p.Items, PickerItem{
				ID:     fmt.Sprintf("snap:%d|%s", snap.ID, prompt),
				Label:  fmt.Sprintf("#%d %s", snap.ID, time.UnixMilli(snap.CreatedAt).Format("01-02 15:04:05")),
				Detail: snap.Label,
			})
		}
	}
	if eng != nil && eng.Tree != nil {
		nodes := eng.Tree.ActiveContextPath()
		for i := len(nodes) - 1; i >= 0; i-- {
			n := nodes[i]
			if n.Role != "user" || strings.TrimSpace(n.Content) == "" {
				continue
			}
			p.Items = append(p.Items, PickerItem{
				ID:     fmt.Sprintf("node:%s|%s", n.ParentID, n.Content),
				Label:  TruncateVisual(strings.ReplaceAll(strings.TrimSpace(n.Content), "\n", " "), 58),
				Detail: i18n.T("回退对话节点"),
			})
		}
	}
	if len(p.Items) == 0 {
		return nil
	}
	return p
}

func filterModelPicker(p *PickerState) {
	if p == nil || (p.Kind != "model" && p.Kind != "skills" && p.Kind != "provider" && p.Kind != "agents" && p.Kind != "history" && p.Kind != "find") {
		return
	}
	needle := strings.ToLower(strings.TrimSpace(p.Filter))
	p.Items = p.All[:0:0]
	for _, it := range p.All {
		if needle == "" || strings.Contains(strings.ToLower(it.ID), needle) ||
			strings.Contains(strings.ToLower(it.Label), needle) ||
			strings.Contains(strings.ToLower(it.Detail), needle) {
			p.Items = append(p.Items, it)
		}
	}
	if p.Idx >= len(p.Items) {
		p.Idx = max(0, len(p.Items)-1)
	}
}
