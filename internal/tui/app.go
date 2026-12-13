package tui

import (
	"context"
	"errors"
	"fmt"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/mcpext"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

type tuiMsg interface{}

// streamFlushInterval bounds both token batching and stream-driven repaints.
const streamFlushInterval = 33 * time.Millisecond

type keyBatchMsg struct{ events []KeyEvent }
type resizeMsg struct{ w, h int }
type tickMsg struct{}
type introTickMsg struct{}
type renderFlushMsg struct{}
type streamFlushMsg struct {
	answer  string
	thought string
	epoch   uint64
}
type streamToolMsg struct{ kind, detail string }
type shellLineMsg struct{ line string }
type todoUpdateMsg struct{ items []tools.TodoItem }
type teamUpdateMsg struct{ snap team.BoardSnapshot }
type asyncReportDoneMsg struct {
	report string
	err    error
}
type turnDoneMsg struct {
	out *runtime.TurnOutput
	err error
}
type approvalReqMsg struct {
	prompt tools.ApprovalPrompt
	reply  chan tools.ApprovalChoice
}
type askUserReqMsg struct {
	req   tools.AskUserRequest
	reply chan askUserReply
}
type askUserReply struct {
	resp tools.AskUserResponse
	err  error
}

// askUserPending associates the picker modal currently showing an ask_user
// question with the blocked tool call and its UI-agnostic session state.
var askUserPending sync.Map

type pendingAskUser struct {
	msg askUserReqMsg
	ui  *tools.AskUserSession
}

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
		const maxBodyLines = 16
		if len(lines) > maxBodyLines {
			lines = append(lines[:maxBodyLines-1], "…")
		}
		return &PickerState{
			Kind:       "ask_user",
			PlanReview: true,
			Title:      i18n.T("Plan 审阅"),
			Hint:       i18n.T("↑/↓ 选择方案 · Enter 批准 · 输入文字=修订反馈 · Esc 取消"),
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
	case "/team", "/swarm":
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
		if text == "" {
			m.AppendEntry(RoleNotice, "", i18n.T("用法：/queue <要排队的问题>（本轮结束后自动发送）"))
			return true
		}
		m.QueuedPrompts = append(m.QueuedPrompts, text)
		m.StatusNote = i18n.T("⏳ 已排队 1 条追问")
		m.AppendEntry(RoleNotice, "", i18n.T("已排队，本轮结束后自动发送：")+text)
		return true
	case "/hotkeys":
		m.AppendEntry(RoleNotice, "", i18n.T("快捷键速查：Ctrl+G 配置向导 · Shift+Tab/Ctrl+P 切换 Plan/Build · Shift+Enter 换行 · Ctrl+V 粘贴文本/贴图 · Ctrl+O 工具输出 · Ctrl+T 思考 · Ctrl+X 外部编辑器 · Alt+M 鼠标选区 · Esc 中止 · Ctrl+C×2 退出"))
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

func Run(ctx context.Context, cfg config.Config, initialPrompt string, initialImages []string, appVersion string, openSetup bool) int {
	inFD := int(os.Stdin.Fd())
	outFD := int(os.Stdout.Fd())

	i18n.Init(cfg.DataDir)

	msgCh := make(chan tuiMsg, 128)
	var eng *runtime.Engine

	confirmFn := func(req tools.ApprovalPrompt) tools.ApprovalChoice {
		reply := make(chan tools.ApprovalChoice, 1)
		select {
		case msgCh <- approvalReqMsg{prompt: req, reply: reply}:
		case <-ctx.Done():
			return tools.ChoiceNo
		}
		select {
		case choice := <-reply:
			return choice
		case <-ctx.Done():
			return tools.ChoiceNo
		}
	}

	askUserFn := func(actx context.Context, req tools.AskUserRequest) (tools.AskUserResponse, error) {
		reply := make(chan askUserReply, 1)
		select {
		case msgCh <- askUserReqMsg{req: req, reply: reply}:
		case <-actx.Done():
			return tools.AskUserResponse{SelectedIndex: -1}, actx.Err()
		}
		select {
		case r := <-reply:
			return r.resp, r.err
		case <-actx.Done():
			return tools.AskUserResponse{SelectedIndex: -1}, actx.Err()
		}
	}

	var err error
	eng, err = runtime.NewEngine(ctx, cfg, runtime.EngineOptions{
		Confirm:           confirmFn,
		AskUser:           askUserFn,
		AllowUnconfigured: true,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, i18n.T("启动失败：%v\n"), err)
		return 1
	}
	defer eng.Close()

	restoreRaw, rawErr := EnableRaw(inFD, outFD)
	if rawErr != nil {
		// Fall back cleanly if terminal raw mode cannot be initialized.
		return runtime.RunInteractive(ctx, cfg, initialPrompt, initialImages)
	}

	cleanupTerm := func() {
		// Show cursor, disable mouse/bracketed paste, leave alt screen, restore raw mode.
		_, _ = os.Stdout.WriteString("\x1b[?25h\x1b[?1006l\x1b[?1000l\x1b[?2004l\x1b[?1049l")
		restoreRaw()
	}
	defer func() {
		cleanupTerm()
		if r := recover(); r != nil {
			panic(r)
		}
	}()

	// Enter alt screen + bracketed paste + SGR mouse wheel
	_, _ = os.Stdout.WriteString("\x1b[?1049h\x1b[?2004h\x1b[?1000h\x1b[?1006h")

	w, h := GetSize(outFD)
	m := NewModel(w, h)
	m.Mode = eng.Cfg.Mode
	m.Mono = strings.EqualFold(eng.Cfg.Theme, "mono")
	m.CompactStatus = eng.Cfg.StatuslineCompact
	m.IntroActive = true
	m.IntroFrame = 0
	m.PendingImages = append(m.PendingImages, initialImages...)
	wantSetupOnStart := openSetup || config.NeedsOnboarding(eng.Cfg)
	if notice := mcpext.PendingProjectNotice(eng.Cfg); notice != "" {
		m.AppendEntry(RoleNotice, "", "[mcp] "+notice+i18n.T("（可用 /mcp-trust 信任）"))
	}
	if hnotice := tools.PendingHooksNotice(eng.Cfg); hnotice != "" {
		m.AppendEntry(RoleNotice, "", "[hooks] "+hnotice)
	}
	if wnotice := security.PendingWASMNotice(eng.Cfg.DataDir, filepath.Join(eng.Cfg.Cwd, ".forge", "wasm")); wnotice != "" {
		m.AppendEntry(RoleNotice, "", "[wasm] "+wnotice)
	}
	refreshBanner := func() {
		if eng.Cfg.Provider == "demo" || eng.Cfg.Provider == "mock" {
			m.Banner = &BannerCard{
				Title: i18n.T("当前处于离线演示模式（DemoProvider）"),
				Body:  i18n.T("输入 /setup 或按 Ctrl+G 可配置服务商、API Key、接口地址、上下文长度与思考强度，立即接入真实模型。"),
				Hint:  "esc to dismiss",
			}
		} else if warn := config.Warning(eng.Cfg); warn != "" {
			m.Banner = &BannerCard{
				Title: i18n.T("尚未完成模型环境配置"),
				Body:  warn + i18n.T(" 输入 /setup 或按 Ctrl+G 可直接交互填写。"),
				Hint:  "esc to dismiss",
			}
		} else {
			m.Banner = nil
		}
	}
	refreshBanner()

	loopCtx, loopCancel := context.WithCancel(ctx)
	defer loopCancel()

	// Batch provider tokens into at most one flush per frame. Without this every
	// token would wake the event loop and force a full-screen repaint.
	stream := &streamCoalescer{}
	var streamEpoch uint64
	go func() {
		t := time.NewTicker(streamFlushInterval)
		defer t.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-t.C:
				if !stream.HasPending() {
					continue
				}
				answer, thought, epoch := stream.Drain()
				select {
				case msgCh <- streamFlushMsg{answer: answer, thought: thought, epoch: epoch}:
				case <-loopCtx.Done():
					return
				}
			}
		}
	}()

	// Forward live subagent / team board updates directly into the TUI event loop
	if eng.TeamBoard != nil {
		eng.TeamBoard.SetOnUpdate(func(snap team.BoardSnapshot) {
			select {
			case msgCh <- teamUpdateMsg{snap: snap}:
			default:
			}
		})
		defer eng.TeamBoard.SetOnUpdate(nil)
	}
	if eng.Guard != nil {
		eng.Guard.OnShellOutput = func(line string) {
			select {
			case msgCh <- shellLineMsg{line: line}:
			default:
			}
		}
	}
	if eng.Todos != nil {
		eng.Todos.SetOnUpdate(func(items []tools.TodoItem) {
			select {
			case msgCh <- todoUpdateMsg{items: items}:
			default:
			}
		})
		defer eng.Todos.SetOnUpdate(nil)
	}
	// If started with -c / --resume, hydrate visible transcript from active context path
	if eng.Tree != nil && eng.Tree.NodeCount() > 0 {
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
		sid, br, _ := eng.Tree.SnapshotMeta()
		m.StatusNote = fmt.Sprintf(i18n.T("已恢复会话 %s（%s）"), sid, br)
	}

	// Startup splash animation driver (~630ms, skippable on any keypress)
	go func() {
		t := time.NewTicker(45 * time.Millisecond)
		defer t.Stop()
		for i := 0; i <= introMaxFrames; i++ {
			select {
			case <-loopCtx.Done():
				return
			case <-t.C:
				select {
				case msgCh <- introTickMsg{}:
				default:
				}
			}
		}
	}()

	// Keyboard reader goroutine
	go func() {
		buf := make([]byte, 4096)
		var leftover []byte
		for {
			n, rerr := os.Stdin.Read(buf)
			if n > 0 {
				combined := append(leftover, buf[:n]...)
				if text, partial, isPaste := detectPasteBurst(combined, leftover); isPaste {
					// Terminals without bracketed-paste support deliver a paste as
					// one raw burst. Insert it verbatim so pasted newlines cannot
					// submit the prompt or fire shortcuts; an incomplete trailing
					// UTF-8 rune is carried into the next read.
					select {
					case msgCh <- keyBatchMsg{events: []KeyEvent{{Kind: KeyPaste, Text: text}}}:
					case <-loopCtx.Done():
						return
					}
					leftover = partial
				} else {
					evs, rem := ParseKeys(combined)
					leftover = rem
					if len(evs) > 0 {
						select {
						case msgCh <- keyBatchMsg{events: evs}:
						case <-loopCtx.Done():
							return
						}
					}
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	// Terminal resize watcher
	go WatchResize(loopCtx, outFD, func(nw, nh int) {
		select {
		case msgCh <- resizeMsg{w: nw, h: nh}:
		case <-loopCtx.Done():
		}
	})

	// Spinner ticker
	go func() {
		t := time.NewTicker(120 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-t.C:
				select {
				case msgCh <- tickMsg{}:
				default:
				}
			}
		}
	}()

	// Idle wake-up ticker: while nothing is streaming, poll the engine for
	// finished background tasks and due cron prompts so the model can act on
	// them without waiting for the user's next message.
	go func() {
		t := time.NewTicker(idleCheckInterval)
		defer t.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-t.C:
				select {
				case msgCh <- idleTickMsg{}:
				default:
				}
			}
		}
	}()

	var turnCancel context.CancelFunc
	var approvalQueue []approvalReqMsg
	dequeueApproval := func() {
		if m.Modal == nil && len(approvalQueue) > 0 {
			next := approvalQueue[0]
			approvalQueue = approvalQueue[1:]
			m.Modal = &ApprovalState{Prompt: next.prompt, Reply: next.reply}
		}
	}
	startAsyncTeam := func(kind, prompt string) {
		m.AppendEntry(RoleUser, "", "/"+kind+" "+prompt)
		m.Streaming = true
		m.ShowTeamPanel = true
		m.ScrollOffset = 0
		m.StatusNote = ""
		var tctx context.Context
		tctx, turnCancel = context.WithCancel(loopCtx)
		go func() {
			var report string
			var rerr error
			if kind == "debate" {
				report, rerr = eng.RunDebate(tctx, prompt)
			} else {
				report, rerr = eng.RunTeam(tctx, prompt)
			}
			msgCh <- asyncReportDoneMsg{report: report, err: rerr}
		}()
	}

	startTurnWithDisplay := func(prompt string, displayUser bool) {
		streamEpoch = stream.NewEpoch()
		if displayUser {
			m.Input.PushHistory(prompt)
			m.AppendEntry(RoleUser, "", prompt)
		}
		m.Streaming = true
		m.StreamAnswer = ""
		m.StreamThought = ""
		m.ScrollOffset = 0
		m.StatusNote = ""
		imgs := append([]string(nil), m.PendingImages...)
		m.PendingImages = nil

		var tctx context.Context
		tctx, turnCancel = context.WithCancel(loopCtx)
		go func() {
			out, terr := eng.RunTurn(tctx, prompt, imgs,
				func(tok string) { stream.PushAnswer(tok) },
				func(th string) { stream.PushThought(th) },
				func(kind, detail string) { msgCh <- streamToolMsg{kind: kind, detail: detail} },
			)
			msgCh <- turnDoneMsg{out: out, err: terr}
		}()
	}
	startTurn := func(prompt string) {
		startTurnWithDisplay(prompt, true)
	}

	frames := &frameCache{}
	renderFrame := func() {
		usage := eng.UsageSnapshot()
		_, branch, _ := eng.Tree.SnapshotMeta()
		meta := HeaderMeta{
			Version:        appVersion,
			Provider:       eng.Cfg.Provider,
			BaseURL:        eng.Cfg.BaseURL,
			HasAPIKey:      eng.Cfg.APIKey != "",
			Model:          eng.Cfg.Model,
			ContextLength:  eng.Cfg.ContextLength,
			ThinkingEffort: eng.Cfg.ThinkingEffort,
			Mode:           m.Mode,
			Branch:         branch,
			Snapshots:      eng.Snapshots.Count(),
			Cwd:            eng.Cfg.Cwd,
			ContextTokens:  usage.ContextTokens,
			ContextPct:     usage.ContextPct,
			InputTokens:    usage.InputTokens,
			OutputTokens:   usage.OutputTokens,
			CostUSD:        usage.CostUSD,
		}
		frame, _, _ := Render(m, meta)
		if m.Mono {
			frame = StripSGR(frame)
		}
		if !frames.Changed(frame) {
			return
		}
		_, _ = os.Stdout.WriteString(frame)
	}

	finishIntro := func() {
		if !m.IntroActive {
			return
		}
		m.IntroActive = false
		m.IntroFrame = introMaxFrames
		if wantSetupOnStart && m.Setup == nil {
			m.Setup = NewSetupState(eng.Cfg, !openSetup)
			wantSetupOnStart = false
		}
	}

	if strings.TrimSpace(initialPrompt) != "" {
		m.IntroActive = false
		m.IntroFrame = introMaxFrames
		wantSetupOnStart = false
		startTurn(strings.TrimSpace(initialPrompt))
	}
	renderFrame()

	buildExtraSlash := func() []CompletionItem {
		var extras []CompletionItem
		for _, cc := range runtime.ListCustomCommands(eng.Cfg.Cwd, eng.Cfg.DataDir) {
			extras = append(extras, CompletionItem{
				Insert: "/" + cc.Name,
				Label:  "/" + cc.Name,
				Detail: "[cmd:" + cc.Source + "] " + cc.Description,
			})
		}
		if eng.MCP != nil {
			for _, srv := range eng.MCP.Servers {
				for _, p := range srv.Prompts {
					extras = append(extras, CompletionItem{
						Insert: "/mcp-prompt " + srv.Name + ":" + p.Name,
						Label:  "/mcp-prompt " + srv.Name + ":" + p.Name,
						Detail: "[mcp] " + p.Description,
					})
				}
			}
		}
		return extras
	}

	refreshComp := func() {
		kind, items := ComputeCompletionsWithExtras(eng.Cfg.Cwd, m.Input, buildExtraSlash())
		m.SetCompletions(kind, items)
	}

	lastRender := time.Now()
	renderPending := false

	for {
		var rawMsg tuiMsg
		select {
		case <-ctx.Done():
			if turnCancel != nil {
				turnCancel()
			}
			return 0
		case rawMsg = <-msgCh:
		}

		needRender := true
		immediateRender := false
		switch ev := rawMsg.(type) {
		case renderFlushMsg:
			if renderPending {
				renderPending = false
				immediateRender = true
			} else {
				needRender = false
			}
		case introTickMsg:
			if !m.IntroActive {
				needRender = false
			} else {
				immediateRender = true
				m.IntroFrame++
				if m.IntroFrame >= introMaxFrames {
					finishIntro()
				}
			}
		case tickMsg:
			if !m.Streaming {
				needRender = false
			} else {
				m.SpinnerIdx++
			}
		case idleTickMsg:
			needRender = false
			planMode := m.Mode == config.ModePlan
			if !CanWakeIdle(m, planMode) {
				break
			}
			if decision := DecideIdleTurn(m, planMode, eng.TakeIdleNotifications()); decision.Start {
				m.AppendEntry(RoleNotice, decision.Title, decision.Summary)
				startTurnWithDisplay(decision.Block, false)
				immediateRender = true
				needRender = true
			}
		case resizeMsg:
			immediateRender = true
			m.Width, m.Height = ev.w, ev.h
		case streamFlushMsg:
			if !m.Streaming || ev.epoch != streamEpoch {
				needRender = false
			} else {
				m.StreamAnswer += ev.answer
				m.StreamThought += ev.thought
			}
		case streamToolMsg:
			if ev.kind == "call" {
				m.AppendToolCall(ev.detail)
			} else {
				m.AppendToolResult(ev.detail)
			}
		case shellLineMsg:
			if len(m.Entries) > 0 && m.Entries[len(m.Entries)-1].Role == RoleTool && m.Entries[len(m.Entries)-1].Live {
				m.AppendToolLine(ev.line)
			} else {
				m.AppendToolCall("shell")
				m.AppendToolLine(ev.line)
			}
		case todoUpdateMsg:
			m.Todos = ev.items
		case teamUpdateMsg:
			cp := ev.snap
			if len(cp.Workers) == 0 && cp.TeamID == "" {
				m.Team = nil
				m.ShowTeamPanel = false
			} else {
				m.Team = &cp
				if cp.Status == team.StatusRunning {
					m.ShowTeamPanel = true
				}
			}
		case asyncReportDoneMsg:
			immediateRender = true
			if turnCancel != nil {
				turnCancel()
				turnCancel = nil
			}
			m.Streaming = false
			m.FinalizeLiveTools()
			if ev.err != nil {
				m.AppendEntry(RoleError, "", ev.err.Error())
			} else if strings.TrimSpace(ev.report) != "" {
				m.AppendEntry(RoleAssistant, "", ev.report)
			}
		case approvalReqMsg:
			immediateRender = true
			if m.Modal != nil {
				approvalQueue = append(approvalQueue, ev)
			} else {
				m.Modal = &ApprovalState{Prompt: ev.prompt, Reply: ev.reply}
			}
		case askUserReqMsg:
			immediateRender = true
			if m.Picker != nil || m.Modal != nil || m.Setup != nil {
				select {
				case ev.reply <- askUserReply{err: errors.New("当前已有交互弹窗，无法展示 ask_user")}:
				default:
				}
			} else {
				p := newAskUserPicker(ev.req)
				askUserPending.Store(p, &pendingAskUser{msg: ev, ui: tools.NewAskUserSession(ev.req)})
				m.Picker = p
			}
		case turnDoneMsg:
			immediateRender = true
			if turnCancel != nil {
				turnCancel()
				turnCancel = nil
			}
			if extraA, extraT, _ := stream.Drain(); extraA != "" || extraT != "" {
				m.StreamAnswer += extraA
				m.StreamThought += extraT
			}
			m.Streaming = false
			// A tool that errored or was aborted may never emit a result event;
			// close its live entry so the transcript stops showing "live output".
			m.FinalizeLiveTools()
			if m.Modal != nil {
				m.Modal.Reply <- tools.ChoiceNo
				m.Modal = nil
			}
			if m.Picker != nil && m.Picker.Kind == "ask_user" {
				resolveAskUser(m, pendingAskFor(m), tools.AskUserResponse{SelectedIndex: -1}, errors.New("本轮已结束，未收到回答"))
			}
			for _, q := range approvalQueue {
				q.reply <- tools.ChoiceNo
			}
			approvalQueue = nil
			thought := strings.TrimSpace(m.StreamThought)
			ans := m.StreamAnswer
			if ev.out != nil {
				if strings.TrimSpace(ev.out.Answer) != "" {
					ans = ev.out.Answer
				}
				if thought == "" {
					thought = strings.TrimSpace(ev.out.Reasoning)
				}
			}
			applyTurnOutputMode(m, ev.out)
			if thought != "" {
				m.AppendEntry(RoleThought, "", thought)
			}
			if strings.TrimSpace(ans) != "" {
				m.AppendEntry(RoleAssistant, "", ans)
			}
			if ev.out != nil {
				for _, wmsg := range ev.out.Warnings {
					m.AppendEntry(RoleNotice, "", "[ref] "+wmsg)
				}
				if ev.out.SnapshotID > 0 {
					m.AppendEntry(RoleNotice, "", fmt.Sprintf(i18n.T("✓ 已建快照 #%d（/undo %d 可回滚文件与对话）"), ev.out.SnapshotID, ev.out.SnapshotID))
				}
			}
			if ev.err != nil {
				m.AppendEntry(RoleError, "", ev.err.Error())
			}
			m.StreamAnswer = ""
			m.StreamThought = ""
			// Auto-dequeue any unconsumed mid-turn steer messages or queued prompts
			if ev.err == nil {
				if unconsumed := eng.DrainPendingSteer(); len(unconsumed) > 0 {
					m.QueuedPrompts = append(unconsumed, m.QueuedPrompts...)
				}
			}
			if ev.err == nil && len(m.QueuedPrompts) > 0 {
				nextPrompt := m.QueuedPrompts[0]
				m.QueuedPrompts = m.QueuedPrompts[1:]
				startTurn(nextPrompt)
			}
		case keyBatchMsg:
			immediateRender = true
			for _, k := range ev.events {
				if m.IntroActive {
					finishIntro()
					if m.Setup != nil {
						// Wizard just popped up; let the user see it before handling next key
						continue
					}
				}
				if handleKeyEvent(loopCtx, eng, m, k, &turnCancel, startTurn, startAsyncTeam, refreshComp, refreshBanner) {
					return 0
				}
				dequeueApproval()
			}
		}

		// Drain any queued messages cleanly before painting
		for len(msgCh) > 0 {
			next := <-msgCh
			switch nev := next.(type) {
			case renderFlushMsg:
				renderPending = false
				immediateRender = true
				needRender = true
			case streamFlushMsg:
				if m.Streaming && nev.epoch == streamEpoch {
					m.StreamAnswer += nev.answer
					m.StreamThought += nev.thought
					needRender = true
				}
			case resizeMsg:
				m.Width, m.Height = nev.w, nev.h
				immediateRender = true
				needRender = true
			default:
				// Re-queue non-coalescible events in order and render now
				select {
				case msgCh <- nev:
				default:
				}
				goto paint
			}
		}

	paint:
		if needRender {
			if immediateRender || time.Since(lastRender) >= streamFlushInterval {
				if immediateRender {
					// The screen may have been repainted by an external editor or
					// resize; force the next identical-looking frame out too.
					frames.Invalidate()
				}
				renderFrame()
				lastRender = time.Now()
				renderPending = false
			} else if !renderPending {
				renderPending = true
				wait := streamFlushInterval - time.Since(lastRender)
				time.AfterFunc(wait, func() {
					select {
					case msgCh <- renderFlushMsg{}:
					case <-loopCtx.Done():
					}
				})
			}
		}
	}
}

func handleKeyEvent(
	ctx context.Context,
	eng *runtime.Engine,
	m *Model,
	k KeyEvent,
	turnCancel *context.CancelFunc,
	startTurn func(string),
	startAsyncTeam func(kind, prompt string),
	refreshComp func(),
	refreshBanner func(),
) bool {
	// 1. Approval modal has highest priority
	if m.Modal != nil {
		switch k.Kind {
		case KeyRune:
			switch strings.ToLower(string(k.Rune)) {
			case "y":
				m.Modal.Reply <- tools.ChoiceYes
				m.Modal = nil
			case "n":
				m.Modal.Reply <- tools.ChoiceNo
				m.Modal = nil
			case "a":
				m.Modal.Reply <- tools.ChoiceAlways
				m.Modal = nil
			case "s":
				m.Modal.Reply <- tools.ChoicePersist
				m.Modal = nil
			}
		case KeyEnter:
			m.Modal.Reply <- tools.ChoiceYes
			m.Modal = nil
		case KeyEsc, KeyCtrlC:
			m.Modal.Reply <- tools.ChoiceNo
			m.Modal = nil
		case KeyUp, KeyPgUp, KeyMouseWheelUp:
			if m.Modal.Scroll > 0 {
				m.Modal.Scroll--
			}
		case KeyDown, KeyPgDn, KeyMouseWheelDown:
			m.Modal.Scroll++
		}
		return false
	}

	// 1.5 Interactive Setup / Onboarding modal
	if m.Setup != nil {
		if k.Kind == KeyCtrlC {
			m.Setup = nil
			m.StatusNote = i18n.T("已取消配置向导（随时输入 /setup 或按 Ctrl+G 重新打开）")
			return false
		}
		saved, closed := m.Setup.HandleKey(k, eng.Cfg.DataDir)
		if saved {
			nextCfg := m.Setup.BuildConfig(eng.Cfg)
			saveCred := m.Setup.SaveCredential
			if err := eng.ApplyConfig(nextCfg, true, saveCred); err != nil {
				m.Setup.ErrMsg = i18n.T("应用配置失败：") + err.Error()
				return false
			}
			syncModeFromEngine(m, eng)
			m.Setup = nil
			refreshBanner()
			m.StatusNote = fmt.Sprintf(i18n.T("已更新配置：%s / %s · %s · %s"),
				eng.Cfg.Provider, eng.Cfg.Model, eng.Cfg.ThinkingEffort, config.FormatContextLength(eng.Cfg.ContextLength))
			m.AppendEntry(RoleNotice, "", fmt.Sprintf(
				i18n.T("✓ 环境配置已生效并保存（服务商: %s · 模型: %s · 上下文: %s · 思考强度: %s）"),
				eng.Cfg.Provider, eng.Cfg.Model, config.FormatContextLength(eng.Cfg.ContextLength), eng.Cfg.ThinkingEffort,
			))
			return false
		}
		if closed {
			m.Setup = nil
			m.StatusNote = i18n.T("已跳过配置向导（输入 /setup 或按 Ctrl+G 可随时配置）")
		}
		return false
	}

	// 1.5 Picker modal (/tree or /resume interactive selector, ask_user prompt)
	if m.Picker != nil {
		switch k.Kind {
		case KeyEsc, KeyCtrlC:
			if m.Picker.Kind == "ask_user" {
				pending := pendingAskFor(m)
				var err error
				if pending != nil {
					err = pending.ui.Cancel()
				} else {
					err = errors.New("用户取消了提问")
				}
				resolveAskUser(m, pending, tools.AskUserResponse{SelectedIndex: -1}, err)
				return false
			}
			m.Picker = nil
		case KeyUp:
			if m.Picker.Kind == "ask_user" {
				if pending := pendingAskFor(m); pending != nil {
					pending.ui.Prev()
					m.Picker.Idx = pending.ui.Index()
				}
			} else if len(m.Picker.Items) > 0 {
				m.Picker.Idx = (m.Picker.Idx - 1 + len(m.Picker.Items)) % len(m.Picker.Items)
			}
		case KeyDown:
			if m.Picker.Kind == "ask_user" {
				if pending := pendingAskFor(m); pending != nil {
					pending.ui.Next()
					m.Picker.Idx = pending.ui.Index()
				}
			} else if len(m.Picker.Items) > 0 {
				m.Picker.Idx = (m.Picker.Idx + 1) % len(m.Picker.Items)
			}
		case KeyEnter:
			if m.Picker.Kind == "ask_user" {
				handleAskUserEnter(m)
				return false
			}
			if len(m.Picker.Items) > 0 {
				sel := m.Picker.Items[m.Picker.Idx]
				kind := m.Picker.Kind
				filter := m.Picker.Filter
				m.Picker = nil
				switch kind {
				case "worktree":
					if handleWorktreeSelection(ctx, eng, m, sel.ID, filter) {
						return true
					}
				case "exit_worktree":
					if handleWorktreeSelection(ctx, eng, m, sel.ID, "") {
						return true
					} else {
						return false
					}
				case "tree":
					if err := eng.Tree.Checkout(sel.ID); err != nil {
						m.AppendEntry(RoleError, "", i18n.T("切换节点失败：")+err.Error())
					} else {
						_ = eng.RebuildAgent()
						_ = eng.SyncMemoryFromTree(ctx)
						hydrateFromTree(eng, m)
						_, br, head := eng.Tree.SnapshotMeta()
						m.StatusNote = fmt.Sprintf(i18n.T("已切换到分支 %s (HEAD=%s)"), br, head)
					}
				case "model":
					if out, _ := runtime.ExecuteSlash(ctx, eng, "/model "+sel.ID, &m.PendingImages); out != "" {
						m.AppendEntry(RoleNotice, "", out)
					}
					refreshBanner()
				case "resume":
					loaded, err := session.Load(eng.Cfg.DataDir, sel.ID)
					if err != nil {
						m.AppendEntry(RoleError, "", i18n.T("加载会话失败：")+err.Error())
					} else if err := eng.ResumeSession(ctx, loaded); err != nil {
						m.AppendEntry(RoleError, "", i18n.T("恢复会话失败：")+err.Error())
					} else {
						hydrateFromTree(eng, m)
						m.StatusNote = fmt.Sprintf(i18n.T("已恢复会话 %s (%s)"), loaded.ID, loaded.CurrentBranch)
					}
				}
			} else {
				m.Picker = nil
			}
		case KeyBackspace:
			if m.Picker.Kind == "ask_user" {
				if pending := pendingAskFor(m); pending != nil && pending.ui.Backspace() {
					m.Picker.Filter = pending.ui.Text()
				}
				return false
			}
			if m.Picker.Kind == "model" && len(m.Picker.Filter) > 0 {
				rs := []rune(m.Picker.Filter)
				m.Picker.Filter = string(rs[:len(rs)-1])
				filterModelPicker(m.Picker)
			}
			if m.Picker.Kind == "worktree" && len(m.Picker.Filter) > 0 {
				rs := []rune(m.Picker.Filter)
				m.Picker.Filter = string(rs[:len(rs)-1])
			}
		case KeyPaste:
			if m.Picker.Kind == "ask_user" {
				if pending := pendingAskFor(m); pending != nil {
					for _, r := range strings.TrimRight(k.Text, "\r\n") {
						if !pending.ui.TypeRune(r) {
							break
						}
					}
					m.Picker.Filter = pending.ui.Text()
				}
				return false
			}
		case KeyRune:
			if m.Picker.Kind == "ask_user" {
				if pending := pendingAskFor(m); pending != nil && pending.ui.TypeRune(k.Rune) {
					m.Picker.Filter = pending.ui.Text()
				}
				return false
			}
			if m.Picker.Kind == "model" {
				m.Picker.Filter += string(k.Rune)
				filterModelPicker(m.Picker)
				return false
			}
			if m.Picker.Kind == "worktree" {
				m.Picker.Filter += string(k.Rune)
				return false
			}
			if m.Picker.Kind == "tree" && (k.Rune == 'f' || k.Rune == 'F') && len(m.Picker.Items) > 0 {
				sel := m.Picker.Items[m.Picker.Idx]
				m.Picker = nil
				branchName := fmt.Sprintf("fork-%s-%d", sel.ID, time.Now().Unix()%1000)
				if err := eng.Tree.Fork(branchName, sel.ID); err != nil {
					m.AppendEntry(RoleError, "", i18n.T("分叉失败：")+err.Error())
				} else {
					_ = eng.RebuildAgent()
					_ = eng.SyncMemoryFromTree(ctx)
					hydrateFromTree(eng, m)
					m.StatusNote = fmt.Sprintf(i18n.T("已从 %s 分叉新分支 %s"), sel.ID, branchName)
				}
			}
		}
		return false
	}

	// 2. Global shortcuts
	switch k.Kind {
	case KeyCtrlC:
		if m.Streaming && *turnCancel != nil {
			(*turnCancel)()
			m.StatusNote = i18n.T("正在中止当前推理...")
			return false
		}
		if m.Input.Len() > 0 {
			m.Input.Clear()
			m.CloseCompletions()
			m.StatusNote = i18n.T("已清空输入（再按 Ctrl+C 退出）")
			m.LastCtrlC = time.Now()
			return false
		}
		if time.Since(m.LastCtrlC) < 1500*time.Millisecond {
			return requestQuit(eng, m)
		}
		m.LastCtrlC = time.Now()
		m.StatusNote = i18n.T("再按一次 Ctrl+C 退出")
		return false
	case KeyCtrlD:
		if m.Input.Len() == 0 && !m.Streaming {
			return requestQuit(eng, m)
		}
		return false
	case KeyCtrlG:
		if !m.Streaming {
			m.CloseCompletions()
			m.Setup = NewSetupState(eng.Cfg, false)
		}
		return false
	case KeyCtrlL:
		m.ClearTranscript()
		m.StatusNote = i18n.T("已清屏（会话树保留）")
		return false
	case KeyCtrlT:
		m.ToggleThoughts()
		return false
	case KeyCtrlO:
		m.ToggleToolOutput()
		return false
	case KeyCtrlP:
		togglePlanBuild(eng, m)
		return false
	case KeyCtrlV:
		if txt, terr := readClipboardText(); terr == nil {
			if paste := NormalizePasteText(txt); paste != "" {
				m.Input.InsertString(paste)
				m.CloseCompletions()
				refreshComp()
				m.StatusNote = fmt.Sprintf(i18n.T("已粘贴剪贴板文本（%d 行）"), PasteLineCount(paste))
				return false
			}
		}
		if imgPath, perr := readClipboardImage(eng.Cfg.DataDir); perr != nil {
			m.StatusNote = perr.Error()
		} else {
			m.PendingImages = append(m.PendingImages, imgPath)
			m.StatusNote = i18n.T("已从剪贴板贴图：") + filepath.Base(imgPath)
		}
		return false
	case KeyCtrlX:
		if !m.Streaming {
			if txt, ok, eerr := openExternalEditor(m.Input.Text()); eerr != nil {
				m.StatusNote = i18n.T("外部编辑器失败：") + eerr.Error()
			} else if ok {
				m.Input.Set(txt)
				m.StatusNote = i18n.T("已从外部编辑器载入内容")
			}
		}
		return false
	case KeyAltM:
		toggleMouseCapture(m)
		return false
	case KeyPgUp, KeyMouseWheelUp:
		m.ScrollBy(5)
		return false
	case KeyPgDn, KeyMouseWheelDown:
		m.ScrollBy(-5)
		return false
	case KeyEsc:
		if m.CompOpen {
			m.CloseCompletions()
			return false
		}
		if m.Streaming && *turnCancel != nil {
			(*turnCancel)()
			m.StatusNote = i18n.T("已发送中止信号")
			return false
		}
		if m.ShowTeamPanel {
			m.ShowTeamPanel = false
			return false
		}
		if m.Banner != nil {
			m.Banner = nil
			return false
		}
		return false
	}

	// 3. Completion popup navigation
	if m.CompOpen {
		switch k.Kind {
		case KeyUp:
			m.CycleCompletion(-1)
			return false
		case KeyDown:
			m.CycleCompletion(1)
			return false
		case KeyTab:
			if len(m.CompItems) == 1 {
				m.AcceptCompletion()
			} else {
				m.CycleCompletion(1)
			}
			return false
		case KeyShiftTab:
			m.CycleCompletion(-1)
			return false
		case KeyEnter:
			m.AcceptCompletion()
			return false
		}
	}

	if k.Kind == KeyShiftTab {
		togglePlanBuild(eng, m)
		return false
	}

	if k.Kind == KeyTab {
		refreshComp()
		if len(m.CompItems) == 1 {
			m.AcceptCompletion()
		}
		return false
	}

	// 4. Input editing & submit (steering/queueing allowed while streaming!)
	switch k.Kind {
	case KeyEnter:
		line := strings.TrimSpace(m.Input.Text())
		m.Input.Clear()
		m.CloseCompletions()
		if line == "" {
			return false
		}
		if m.Streaming {
			m.Input.PushHistory(line)
			eng.Steer(line)
			m.AppendEntry(RoleNotice, "", i18n.T("⚡ 已注入实时纠偏指令：")+line)
			m.StatusNote = i18n.T("⚡ 已注入实时纠偏指令（将在当前工具完成后生效）")
			return false
		}
		if strings.HasPrefix(line, "!") {
			m.Input.PushHistory(line)
			cmdText := strings.TrimSpace(strings.TrimPrefix(line, "!"))
			if cmdText != "" {
				m.AppendEntry(RoleUser, "", line)
				res := runtime.RunQuickShell(ctx, eng, cmdText)
				m.AppendEntry(RoleTool, "! "+cmdText, res)
				m.StatusNote = i18n.T("本地命令输出已注入上下文")
			}
			return false
		}
		if strings.HasPrefix(line, "/") {
			m.Input.PushHistory(line)
			fields := strings.Fields(line)
			firstCmd := strings.ToLower(fields[0])
			if firstCmd == "/clear" {
				m.ClearTranscript()
				m.StatusNote = i18n.T("已清空屏幕显示")
				return false
			}
			if firstCmd == "/setup" || firstCmd == "/config" {
				m.Setup = NewSetupState(eng.Cfg, false)
				return false
			}
			if firstCmd == "/tree" && len(fields) == 1 && eng.Tree != nil && eng.Tree.NodeCount() > 0 {
				m.Picker = buildTreePicker(eng.Tree)
				return false
			}
			if firstCmd == "/paste" {
				if txt, terr := readClipboardText(); terr == nil && NormalizePasteText(txt) != "" {
					paste := NormalizePasteText(txt)
					m.Input.InsertString(paste)
					m.StatusNote = fmt.Sprintf(i18n.T("已粘贴剪贴板文本（%d 行）"), PasteLineCount(paste))
				} else if imgPath, perr := readClipboardImage(eng.Cfg.DataDir); perr != nil {
					m.StatusNote = perr.Error()
					m.AppendEntry(RoleError, "", perr.Error())
				} else {
					m.PendingImages = append(m.PendingImages, imgPath)
					m.StatusNote = i18n.T("已从剪贴板贴图：") + filepath.Base(imgPath)
				}
				return false
			}
			if firstCmd == "/editor" {
				if txt, ok, eerr := openExternalEditor(""); eerr != nil {
					m.AppendEntry(RoleError, "", i18n.T("外部编辑器失败：")+eerr.Error())
				} else if ok {
					m.Input.Set(txt)
					m.StatusNote = i18n.T("已从外部编辑器载入内容")
				}
				return false
			}
			if firstCmd == "/mouse" {
				toggleMouseCapture(m)
				return false
			}
			if firstCmd == "/model" && len(fields) == 1 {
				m.Picker = buildModelPicker(eng.Cfg)
				return false
			}
			if (firstCmd == "/resume" || firstCmd == "/sessions") && len(fields) == 1 {
				if p := buildResumePicker(eng); p != nil {
					m.Picker = p
					return false
				}
			}
			if firstCmd == "/team" || firstCmd == "/swarm" {
				if len(fields) >= 2 && !strings.EqualFold(fields[1], "board") && !strings.EqualFold(fields[1], "status") && !strings.EqualFold(fields[1], "clear") && !strings.EqualFold(fields[1], "apply") && !strings.EqualFold(fields[1], "steer") {
					goal := strings.TrimSpace(strings.TrimPrefix(line, fields[0]))
					startAsyncTeam("team", goal)
					return false
				}
			}
			if firstCmd == "/debate" {
				if len(fields) >= 2 {
					topic := strings.TrimSpace(strings.TrimPrefix(line, fields[0]))
					startAsyncTeam("debate", topic)
					return false
				}
			}
			if cmdSpec, expanded, ok := runtime.ExpandCustomCommand(eng.Cfg.Cwd, eng.Cfg.DataDir, line); ok {
				m.StatusNote = fmt.Sprintf(i18n.T("执行自定义命令 /%s (%s)"), cmdSpec.Name, cmdSpec.Source)
				startTurn(expanded)
				return false
			}
			if handled := handleTUICommand(line, firstCmd, fields, m, eng); handled {
				refreshBanner()
				return false
			}
			out, quit := runtime.ExecuteSlash(ctx, eng, line, &m.PendingImages)
			if quit {
				return requestQuit(eng, m)
			}
			syncModeFromEngine(m, eng)
			if (firstCmd == "/resume" || firstCmd == "/checkout" || firstCmd == "/fork") && len(fields) >= 2 {
				hydrateFromTree(eng, m)
			}
			refreshBanner()
			if out != "" {
				m.AppendEntry(RoleNotice, "", out)
			}
			return false
		}
		startTurn(line)
		return false
	case KeyRune:
		if k.Rune == '?' && m.Input.Len() == 0 && !m.CompOpen {
			m.AppendEntry(RoleNotice, "",
				i18n.T("快捷键速查：Ctrl+G 配置向导 · Shift+Tab/Ctrl+P 切换 Plan/Build · Shift+Enter 换行 · Ctrl+V 粘贴文本/贴图 · Ctrl+O 工具输出 · Ctrl+T 思考 · Ctrl+X 外部编辑器 · Alt+M 鼠标选区 · Esc 中止 · Ctrl+C×2 退出"))
			return false
		}
		m.StatusNote = ""
		m.Input.Insert(k.Rune)
		refreshComp()
	case KeyNewline:
		m.StatusNote = ""
		m.Input.InsertNewline()
		m.CloseCompletions()
	case KeyPaste:
		m.StatusNote = ""
		if paste := NormalizePasteText(k.Text); paste != "" {
			m.Input.InsertString(paste)
		}
		refreshComp()
	case KeyBackspace:
		m.Input.Backspace()
		refreshComp()
	case KeyDelete:
		m.Input.Delete()
		refreshComp()
	case KeyLeft:
		m.Input.MoveLeft()
	case KeyRight:
		m.Input.MoveRight()
	case KeyHome, KeyCtrlA:
		m.Input.MoveLineHome()
	case KeyEnd, KeyCtrlE:
		if m.ScrollOffset > 0 {
			m.ScrollOffset = 0
		} else {
			m.Input.MoveLineEnd()
		}
	case KeyCtrlK:
		m.Input.KillToEnd()
		refreshComp()
	case KeyCtrlU:
		m.Input.KillToStart()
		refreshComp()
	case KeyCtrlW:
		m.Input.KillWordBack()
		refreshComp()
	case KeyUp:
		if !m.Input.MoveLineUp() {
			m.Input.HistoryPrev()
		}
		m.CloseCompletions()
	case KeyDown:
		if !m.Input.MoveLineDown() {
			m.Input.HistoryNext()
		}
		m.CloseCompletions()
	}
	return false
}

func toggleMouseCapture(m *Model) {
	m.MouseCapture = !m.MouseCapture
	if m.MouseCapture {
		_, _ = os.Stdout.WriteString("\x1b[?1000h\x1b[?1006h")
		m.StatusNote = i18n.T("已开启鼠标滚轮捕获（Alt+M 可切回终端原生划选复制）")
	} else {
		_, _ = os.Stdout.WriteString("\x1b[?1000l\x1b[?1006l")
		m.StatusNote = i18n.T("已关闭鼠标捕获（可直接拖选复制文本，Alt+M 恢复滚轮）")
	}
}

func openExternalEditor(initial string) (string, bool, error) {
	ed := strings.TrimSpace(os.Getenv("VISUAL"))
	if ed == "" {
		ed = strings.TrimSpace(os.Getenv("EDITOR"))
	}
	if ed == "" {
		if goruntime.GOOS == "windows" {
			ed = "notepad"
		} else {
			ed = "vi"
		}
	}
	tmp, err := os.CreateTemp("", "forge-edit-*.md")
	if err != nil {
		return "", false, err
	}
	tmpPath := tmp.Name()
	_, _ = tmp.WriteString(initial)
	_ = tmp.Close()
	defer os.Remove(tmpPath)

	_, _ = os.Stdout.WriteString("\x1b[?25h\x1b[?1006l\x1b[?1000l\x1b[?1049l")
	parts := strings.Fields(ed)
	args := append(parts[1:], tmpPath)
	cmd := exec.Command(parts[0], args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	runErr := cmd.Run()
	_, _ = os.Stdout.WriteString("\x1b[?1049h\x1b[?2004h\x1b[?1000h\x1b[?1006h")
	if runErr != nil {
		return "", false, runErr
	}
	raw, err := os.ReadFile(tmpPath)
	if err != nil {
		return "", false, err
	}
	return strings.TrimRight(string(raw), "\r\n"), true, nil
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

func togglePlanBuild(eng *runtime.Engine, m *Model) {
	if m.Streaming {
		m.StatusNote = i18n.T("当前回合进行中，结束后再切换 Plan/Build 模式")
		return
	}
	if m.Mode == "" {
		m.Mode = eng.Cfg.Mode
	}
	if m.Mode == config.ModePlan {
		m.Mode = config.ModeBuild
		m.StatusNote = i18n.T("已切换到 Build 模式")
	} else {
		m.Mode = config.ModePlan
		m.StatusNote = i18n.T("已切换到 Plan（只读规划）模式")
	}
	eng.Cfg.Mode = m.Mode
	_ = eng.RebuildAgent()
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

func filterModelPicker(p *PickerState) {
	if p == nil || p.Kind != "model" {
		return
	}
	needle := strings.ToLower(strings.TrimSpace(p.Filter))
	p.Items = p.All[:0:0]
	for _, it := range p.All {
		if needle == "" || strings.Contains(strings.ToLower(it.ID), needle) ||
			strings.Contains(strings.ToLower(it.Detail), needle) {
			p.Items = append(p.Items, it)
		}
	}
	if p.Idx >= len(p.Items) {
		p.Idx = max(0, len(p.Items)-1)
	}
}
