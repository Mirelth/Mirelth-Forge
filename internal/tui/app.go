package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/mcpext"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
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
type toolEventMsg struct{ ev runtime.ToolEvent }
type toolDetailMsg struct{ name, detail string }
type shellLineMsg struct{ line string }
type quickShellDoneMsg struct{ cmd, out string }
type todoUpdateMsg struct{ items []tools.TodoItem }
type teamUpdateMsg struct{ snap team.BoardSnapshot }
type asyncReportDoneMsg struct {
	report string
	err    error
}
type setupTestDoneMsg struct {
	msg string
	err error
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

	cleanupTerm := enterTerminal(os.Stdout, func() {
		if restoreRaw != nil {
			restoreRaw()
		}
	})
	defer cleanupTerm.restoreOnPanic()
	configureMouseCapture(inFD, os.Stdout, true)

	w, h := GetSize(outFD)
	m := NewModel(w, h)
	m.Input = NewInputEditor()
	m.Input.LoadHistory(LoadPromptHistory(eng.Cfg.DataDir))
	m.suspendTerm = func() func() {
		if restoreRaw != nil {
			restoreRaw()
			restoreRaw = nil
		}
		return func() {
			if rr, rerr := EnableRaw(inFD, outFD); rerr == nil {
				restoreRaw = rr
			}
		}
	}
	m.Mode = eng.Cfg.Mode
	m.BaseApproval = eng.Cfg.Approval
	if m.BaseApproval == "" {
		m.BaseApproval = config.ApprovalWrites
	}
	if eng.Cfg.Mode == config.ModeAuto {
		m.AutoConfirmed = true
		m.BaseApproval = config.ApprovalWrites
	}
	m.Mono = strings.EqualFold(eng.Cfg.Theme, "mono")
	m.CompactStatus = eng.Cfg.StatuslineCompact
	if kb, kerr := LoadKeyBindings(eng.Cfg.DataDir); kerr != nil {
		m.Bindings = DefaultKeyBindings()
		m.AppendEntry(RoleNotice, "", i18n.T("加载 keybindings.json 失败，已回退默认快捷键：")+kerr.Error())
	} else {
		m.Bindings = kb
	}
	m.IntroActive = true
	m.IntroFrame = 0
	m.PendingImages = append(m.PendingImages, initialImages...)
	wantSetupOnStart := openSetup || config.NeedsOnboarding(eng.Cfg)
	if notice := mcpext.PendingProjectNotice(eng.Cfg); notice != "" {
		m.AppendEntry(RoleNotice, "", "[mcp] "+notice+i18n.T("（可用 /mcp-trust 信任）"))
	}
	if eng.MCP != nil {
		for _, st := range eng.MCP.Status {
			low := strings.ToLower(st)
			if strings.Contains(low, "fail") || strings.Contains(st, "失败") || strings.Contains(low, "error") {
				m.AppendEntry(RoleNotice, "", "[mcp] "+st)
			}
		}
	}
	if inotice := security.PendingInstructionsNotice(eng.Cfg); inotice != "" {
		m.AppendEntry(RoleNotice, "", "[instructions] "+inotice)
	}
	if hnotice := tools.PendingHooksNotice(eng.Cfg); hnotice != "" {
		m.AppendEntry(RoleNotice, "", "[hooks] "+hnotice)
	}
	if wnotice := security.PendingWASMNotice(eng.Cfg.DataDir, filepath.Join(eng.Cfg.Cwd, ".forge", "wasm")); wnotice != "" {
		m.AppendEntry(RoleNotice, "", "[wasm] "+wnotice)
	}
	countPendingDigest := func() int {
		entries, derr := team.NewDigestStore(eng.Cfg.DataDir).List()
		if derr != nil {
			return 0
		}
		n := 0
		for _, e := range entries {
			if strings.EqualFold(e.Status, "pending") {
				n++
			}
		}
		return n
	}
	pendingDigestCount := countPendingDigest()
	if pendingDigestCount > 0 {
		m.AppendEntry(RoleNotice, "", fmt.Sprintf(i18n.T("[digest] 当前有 %d 条待审 Morning Digest 项（输入 /digest 查看并审批或回滚）"), pendingDigestCount))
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
		} else if info, ok := eng.ProgressResumeInfo(); ok {
			m.Banner = buildProgressResumeBanner(info)
		} else {
			m.Banner = nil
		}
	}
	refreshBanner()

	loopCtx, loopCancel := context.WithCancel(ctx)
	defer loopCancel()

	attachSetupAsync := func(s *SetupState) {
		if s == nil {
			return
		}
		s.AsyncTest = func(testCfg config.Config) {
			go func() {
				msg, terr := testSetupConnection(testCfg)
				select {
				case msgCh <- setupTestDoneMsg{msg: msg, err: terr}:
				case <-loopCtx.Done():
				}
			}()
		}
	}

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

	m.runQuickShell = func(cmdText string) {
		go func() {
			res := runtime.RunQuickShell(loopCtx, eng, cmdText)
			select {
			case msgCh <- quickShellDoneMsg{cmd: cmdText, out: res}:
			case <-loopCtx.Done():
			}
		}()
	}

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
	eng.SetOnToolEvent(func(ev runtime.ToolEvent) {
		select {
		case msgCh <- toolEventMsg{ev: ev}:
		case <-loopCtx.Done():
		}
	})
	defer eng.SetOnToolEvent(nil)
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

	// Keyboard reader goroutine (ReadConsoleInputW on Windows, VT stream elsewhere)
	go startInputReader(loopCtx, inFD, msgCh)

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
	var askUserQueue []askUserReqMsg
	dequeueApproval := func() {
		if m.Modal == nil && len(approvalQueue) > 0 {
			next := approvalQueue[0]
			approvalQueue = approvalQueue[1:]
			m.Modal = &ApprovalState{Prompt: next.prompt, Reply: next.reply, OpenedAt: time.Now()}
		}
		if m.Modal == nil && m.Picker == nil && m.Setup == nil && len(askUserQueue) > 0 {
			next := askUserQueue[0]
			askUserQueue = askUserQueue[1:]
			p := newAskUserPicker(next.req)
			askUserPending.Store(p, &pendingAskUser{msg: next, ui: tools.NewAskUserSession(next.req)})
			m.Picker = p
		}
	}
	startAsyncTeam := func(kind, prompt string) {
		m.AppendEntry(RoleUser, "", "/"+kind+" "+prompt)
		u := eng.UsageSnapshot()
		m.BeginTurn(u.InputTokens, u.OutputTokens, u.CostUSD)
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
		u := eng.UsageSnapshot()
		m.BeginTurn(u.InputTokens, u.OutputTokens, u.CostUSD)
		m.SetTurnBaseCacheRead(u.CacheReadTokens)
		m.StreamAnswer = ""
		m.StreamThought = ""
		m.ScrollOffset = 0
		m.StatusNote = ""
		imgs := append([]string(nil), m.PendingImages...)
		m.PendingImages = nil
		m.LastPrompt = prompt
		m.LastImages = append([]string(nil), imgs...)
		if displayUser {
			SavePromptHistory(eng.Cfg.DataDir, m.Input.History())
		}

		var tctx context.Context
		tctx, turnCancel = context.WithCancel(loopCtx)
		tctx = config.WithLiveStream(tctx, true)
		go func() {
			out, terr := eng.RunTurn(tctx, prompt, imgs,
				func(tok string) { stream.PushAnswer(tok) },
				func(th string) { stream.PushThought(th) },
				nil,
			)
			msgCh <- turnDoneMsg{out: out, err: terr}
		}()
	}
	startTurn := func(prompt string) {
		startTurnWithDisplay(prompt, true)
	}

	frames := &frameCache{}
	var lastTermTitle string
	lastProgState, lastProgPct := -1, -1
	renderFrame := func() {
		usage := eng.UsageSnapshot()
		_, branch, _ := eng.Tree.SnapshotMeta()
		cacheHitPct := 0
		hasCacheStats := false
		if usage.InputTokens > 0 && usage.CacheReadTokens > 0 {
			hasCacheStats = true
			cacheHitPct = min(100, (usage.CacheReadTokens*100)/usage.InputTokens)
		}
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
			MaxCostUSD:     eng.Cfg.MaxCostUSD,
			CacheHitPct:    cacheHitPct,
			HasCacheStats:  hasCacheStats,
			SensitiveRoute: eng.SensitiveRouteBadge(),
			Tainted:        eng.IsTainted(),
			PendingDigest:  pendingDigestCount,
			MouseOff:       !m.MouseCapture,
		}
		frame, _, _ := Render(m, meta)
		if m.Mono {
			frame = StripSGR(frame)
		}
		if !frames.Changed(frame) {
			return
		}
		_, _ = os.Stdout.WriteString(frame)
		title, pState, pPct := BuildTerminalTitleAndProgress(m, meta)
		if title != lastTermTitle {
			lastTermTitle = title
			_, _ = os.Stdout.WriteString(FormatOSC0Title(title))
		}
		if pState != lastProgState || pPct != lastProgPct {
			lastProgState, lastProgPct = pState, pPct
			_, _ = os.Stdout.WriteString(FormatOSC94Progress(pState, pPct))
		}
	}

	finishIntro := func() {
		if !m.IntroActive {
			return
		}
		m.IntroActive = false
		m.IntroFrame = introMaxFrames
		if wantSetupOnStart && m.Setup == nil {
			m.Setup = NewSetupState(eng.Cfg, !openSetup)
			attachSetupAsync(m.Setup)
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
	var pendingMsg tuiMsg

	for {
		var rawMsg tuiMsg
		if pendingMsg != nil {
			rawMsg = pendingMsg
			pendingMsg = nil
		} else {
			select {
			case <-ctx.Done():
				if turnCancel != nil {
					turnCancel()
				}
				return 0
			case rawMsg = <-msgCh:
			}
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
			planMode := m.Mode.IsReadOnly()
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
		case toolEventMsg:
			te := ev.ev
			switch te.Phase {
			case "call":
				m.AppendToolCallEvent(te.ToolCallID, te.Name, te.Detail)
			case "result":
				m.AppendToolResultEvent(te.ToolCallID, te.RawOutput)
			case "progress":
				// Progress marks one parallel tool as finished before the
				// ordered result batch; the card completes on its result event.
			case "delta":
				if note := formatToolDeltaStatus(te.Name, te.Detail); note != "" {
					m.StatusNote = note
				}
			case "notice":
				if strings.TrimSpace(te.Detail) != "" {
					m.AppendEntry(RoleNotice, "", te.Detail)
				}
			default:
				// Ignore unknown event phases.
			}
		case setupTestDoneMsg:
			immediateRender = true
			if m.Setup != nil {
				m.Setup.Testing = false
				if ev.err != nil {
					m.Setup.TestOK = false
					m.Setup.TestMsg = ev.err.Error()
				} else {
					m.Setup.TestOK = true
					m.Setup.TestMsg = ev.msg
				}
			}
		case toolDetailMsg:
			m.SetActiveToolDetail(ev.name, ev.detail)
		case shellLineMsg:
			if len(m.Entries) > 0 && m.Entries[len(m.Entries)-1].Role == RoleTool && m.Entries[len(m.Entries)-1].Live {
				m.AppendToolLine(ev.line)
			} else {
				m.AppendToolCall("shell")
				m.AppendToolLine(ev.line)
			}
		case quickShellDoneMsg:
			m.AppendEntry(RoleTool, "! "+ev.cmd, ev.out)
			m.StatusNote = i18n.T("本地命令输出已注入上下文")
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
			dur := time.Duration(0)
			if !m.TurnStartedAt.IsZero() {
				dur = time.Since(m.TurnStartedAt)
			}
			uAfter := eng.UsageSnapshot()
			stats := &TurnStats{
				Duration:     dur,
				InputTokens:  max(0, uAfter.InputTokens-m.TurnBaseInputTokens),
				OutputTokens: max(0, uAfter.OutputTokens-m.TurnBaseOutputTokens),
				CostUSD:      max(0.0, uAfter.CostUSD-m.TurnBaseCostUSD),
			}
			if ev.err != nil {
				m.AppendEntry(RoleError, "", ev.err.Error())
			} else if strings.TrimSpace(ev.report) != "" {
				m.AppendEntry(RoleAssistant, "", ev.report)
				e := &m.Entries[len(m.Entries)-1]
				e.TurnID = m.CurrentTurnID
				e.Stats = stats
			}
		case approvalReqMsg:
			immediateRender = true
			if m.Modal != nil {
				approvalQueue = append(approvalQueue, ev)
			} else {
				m.Modal = &ApprovalState{Prompt: ev.prompt, Reply: ev.reply, OpenedAt: time.Now()}
				if os.Getenv("FORGE_NO_BELL") != "1" {
					_, _ = os.Stdout.WriteString("\x07")
				}
			}
		case askUserReqMsg:
			immediateRender = true
			if m.Picker != nil || m.Modal != nil || m.Setup != nil {
				askUserQueue = append(askUserQueue, ev)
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
			for _, q := range askUserQueue {
				select {
				case q.reply <- askUserReply{resp: tools.AskUserResponse{SelectedIndex: -1}, err: errors.New("本轮已结束，未收到回答")}:
				default:
				}
			}
			askUserQueue = nil
			pendingDigestCount = countPendingDigest()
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
			dur := time.Duration(0)
			if !m.TurnStartedAt.IsZero() {
				dur = time.Since(m.TurnStartedAt)
			}
			uAfter := eng.UsageSnapshot()
			fallbackTools := 0
			if ev.out != nil {
				fallbackTools = ev.out.ToolCalls
			}
			toolCalls, readC, editC, cmdC, otherC, linesAdded, linesRemoved, thoughtLines := tallyTurnTraceStats(m.Entries, m.CurrentTurnID, thought, fallbackTools)
			stats := &TurnStats{
				Duration:        dur,
				InputTokens:     max(0, uAfter.InputTokens-m.TurnBaseInputTokens),
				OutputTokens:    max(0, uAfter.OutputTokens-m.TurnBaseOutputTokens),
				CacheReadTokens: max(0, uAfter.CacheReadTokens-m.TurnBaseCacheReadTokens),
				CostUSD:         max(0.0, uAfter.CostUSD-m.TurnBaseCostUSD),
				ToolCalls:       toolCalls,
				ReadTools:       readC,
				EditTools:       editC,
				CmdTools:        cmdC,
				OtherTools:      otherC,
				LinesAdded:      linesAdded,
				LinesRemoved:    linesRemoved,
				ThoughtLines:    thoughtLines,
			}
			if thought != "" {
				m.AppendEntry(RoleThought, "", thought)
				m.Entries[len(m.Entries)-1].TurnID = m.CurrentTurnID
			}
			if toolCalls > 0 || thoughtLines > 0 {
				m.FinishTurnTrace(m.CurrentTurnID, stats)
			}
			if strings.TrimSpace(ans) != "" {
				m.AppendEntry(RoleAssistant, "", ans)
				e := &m.Entries[len(m.Entries)-1]
				e.TurnID = m.CurrentTurnID
				e.Stats = stats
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
				uerr := runtime.FormatUserError(ev.err, eng.Cfg)
				if uerr.IsCancel {
					m.LastFailedPrompt = ""
					m.LastFailedImages = nil
					m.AppendEntry(RoleNotice, "", "⏹ "+uerr.Summary)
				} else {
					m.LastFailedPrompt = m.LastPrompt
					m.LastFailedImages = append([]string(nil), m.LastImages...)
					m.AppendEntry(RoleError, "", uerr.FormatString())
					m.Entries[len(m.Entries)-1].Retryable = uerr.Retryable
				}
			} else {
				m.LastFailedPrompt = ""
				m.LastFailedImages = nil
			}
			if dur >= 10*time.Second && os.Getenv("FORGE_NO_BELL") != "1" {
				_, _ = os.Stdout.WriteString("\x07")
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
				if m.Setup != nil && m.Setup.AsyncTest == nil {
					attachSetupAsync(m.Setup)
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
				// Hold non-coalescible event for the very next loop iteration so
				// FIFO ordering is preserved and msgCh backpressure never drops it.
				pendingMsg = nev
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
