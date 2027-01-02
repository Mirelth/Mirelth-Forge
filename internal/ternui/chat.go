package ternui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	"github.com/stencil-hq/tern/sdk/go/tern"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

type chatMessage struct {
	key       string
	user      bool
	text      string
	reasoning string
	streaming bool
	tools     []chatTool
}

type chatTool struct {
	key      string
	name     string
	target   string
	output   string
	status   ui.RunState
	start    time.Time
	took     time.Duration
	expanded bool
	hasState bool
}

type pendingPermission struct {
	prompt tools.ApprovalPrompt
	reply  chan tools.ApprovalChoice
}

// askUserReply mirrors internal/tui's suspended ask_user reply: the response
// plus the error reported to the tool call. Cancellation carries
// SelectedIndex -1 together with an error, matching tools.AskUserSession.Cancel.
type askUserReply struct {
	resp tools.AskUserResponse
	err  error
}

type pendingQuestion struct {
	req     tools.AskUserRequest
	answers map[string]any
	reply   chan askUserReply
}

type chatAttachment struct {
	id     string
	name   string
	path   string
	mime   string
	size   int64
	blobID string
	temp   bool
}

type chatApp struct {
	mu                sync.Mutex
	ctx               context.Context
	runCancel         context.CancelFunc
	sess              *tern.Session
	sf                *tern.Surface
	oscOut            io.Writer
	eng               *runtime.Engine
	version           string
	worktreeBranch    string
	messages          []chatMessage
	tools             []chatTool
	agents            []team.WorkerState
	todos             []tools.TodoItem
	attachments       []chatAttachment
	tempFiles         []string
	draft             []rune
	cursor            int
	undoStack         []draftSnap
	busy              bool
	showThinking      bool
	showTree          bool
	selectedNode      string
	notice            string
	noticeTone        ui.Tone
	perm              *pendingPermission
	ask               *pendingQuestion
	activePicker      string // "", "model", or "mode"
	pickerQuery       string
	hostShowsCheckout bool
	holdEnabled       bool
	holding           bool
	voiceCmd          *exec.Cmd
	quitRequested     bool
	turnCancel        context.CancelFunc
	lastCtrlC         time.Time
	seq               int
	closed            bool
	renderPending     bool
	renderTimer       *time.Timer
	clip              *clipboardDecoder
	progressResume    *runtime.ProgressResumeInfo

	ghostMu   sync.Mutex
	ghostKey  string
	ghostVal  string
	ghostExp  time.Time
	digestMu  sync.Mutex
	digestVal int
	digestExp time.Time
	voiceBusy bool
}

// RunChat launches Forge's native Go TSP interactive chat surface.
// worktreeBranch names the git worktree branch when Forge was started with
// -w (empty otherwise) and shows up in the dock status bar.
// Returns (false, 0) when TSP is unavailable so callers can fall back to the
// classic ANSI TUI without printing any error.
func RunChat(ctx context.Context, cfg config.Config, initialPrompt string, images []string, version string, openSetup bool, worktreeBranch string) (ran bool, exitCode int) {
	sess, err := Connect(ctx, version, tern.FeatureSend, tern.FeatureEdit, tern.FeatureUndo)
	if err != nil {
		if errors.Is(err, tern.ErrUnsupported) {
			return false, 0
		}
		fmt.Fprintf(os.Stderr, "tern surface connect failed: %v\n", err)
		return false, 0
	}
	defer sess.Close()
	return true, runChatSession(ctx, sess, os.Stdout, cfg, initialPrompt, images, version, openSetup, worktreeBranch)
}

func runChatSession(
	ctx context.Context,
	sess *tern.Session,
	oscOut io.Writer,
	cfg config.Config,
	initialPrompt string,
	images []string,
	version string,
	openSetup bool,
	worktreeBranch string,
) int {
	sf, err := sess.Open(tern.SurfaceOptions{
		Mode:  tern.Inline,
		Title: "Forge",
		Font:  tern.FontSans,
		Chat:  true,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "tern surface open failed: %v\n", err)
		return 1
	}

	// Enable OSC 5522 paste events so Tern activates the + attachment menu,
	// file drag-drop, and clipboard image pastes (matching omp).
	if oscOut != nil {
		_, _ = io.WriteString(oscOut, "\x1b[?5522h")
		defer func() { _, _ = io.WriteString(oscOut, "\x1b[?5522l") }()
	}

	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()

	app := &chatApp{
		ctx:            runCtx,
		runCancel:      runCancel,
		sess:           sess,
		sf:             sf,
		oscOut:         oscOut,
		version:        version,
		worktreeBranch: worktreeBranch,
		showThinking:   false,
		holdEnabled:    sess.Caps().HasFeature("hold"),
		clip:           newClipboardDecoder(),
	}
	defer app.cleanupTempAttachments()

	eng, err := runtime.NewEngine(runCtx, cfg, runtime.EngineOptions{
		AllowUnconfigured: true,
		Confirm:           app.confirmTool,
		AskUser:           app.askUser,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Forge engine init failed: %v\n", err)
		return 1
	}
	defer eng.Close()
	app.eng = eng

	if eng.Todos != nil {
		app.todos = eng.Todos.List()
		eng.Todos.SetOnUpdate(func(items []tools.TodoItem) {
			app.mu.Lock()
			app.todos = append([]tools.TodoItem(nil), items...)
			app.mu.Unlock()
			app.render()
		})
		defer eng.Todos.SetOnUpdate(nil)
	}

	eng.SetOnToolDetail(func(name, detail string) {
		app.mu.Lock()
		if t := app.findRunningToolLocked(name); t != nil {
			t.target = detail
		}
		app.mu.Unlock()
		app.render()
	})
	defer eng.SetOnToolDetail(nil)

	if eng.TeamBoard != nil {
		eng.TeamBoard.SetOnUpdate(func(snap team.BoardSnapshot) {
			app.mu.Lock()
			app.agents = append([]team.WorkerState(nil), snap.Workers...)
			app.mu.Unlock()
			app.render()
		})
		defer eng.TeamBoard.SetOnUpdate(nil)
	}

	if eng.Guard != nil {
		eng.Guard.OnShellOutput = func(line string) {
			app.mu.Lock()
			if t := app.findRunningToolLocked(""); t != nil {
				if t.output != "" {
					t.output += "\n"
				}
				t.output += line
				if len(t.output) > 4000 {
					t.output = t.output[len(t.output)-4000:]
				}
			}
			app.mu.Unlock()
			app.render()
		}
	}

	// Restore recent messages from resumed session so the surface matches state.
	app.loadMessagesFromTree()
	app.refreshProgressResume()
	if openSetup || config.NeedsOnboarding(eng.Cfg) {
		hint := config.Warning(eng.Cfg)
		if hint == "" {
			hint = i18n.T("运行 `forge --setup --no-surface` 启动交互配置向导，或设置 FORGE_API_KEY / ANTHROPIC_API_KEY；离线体验可用 `--provider demo`。")
		} else {
			hint += i18n.T("（亦可用 `forge --setup --no-surface` 打开向导）")
		}
		app.setNotice(hint, ui.ToneWarning)
	}
	app.emitStatus(StatusReport{State: StateIdle, Model: eng.Cfg.Model})
	app.emitResume()
	app.render()
	_ = sf.Focus("dock.ed")

	if strings.TrimSpace(initialPrompt) != "" {
		app.submitPrompt(strings.TrimSpace(initialPrompt), images)
	}

	runErr := sess.Run(runCtx, func(in tern.Input) error {
		switch ev := in.(type) {
		case tern.Key:
			if !app.handleKey(ev) {
				return tern.ErrStop
			}
			app.render()
		case *tern.Checkout:
			app.mu.Lock()
			app.hostShowsCheckout = ev.Shown
			app.mu.Unlock()
			app.render()
		case tern.Clipboard:
			app.handleClipboard(ev)
		case *tern.UnknownEvent:
			if key, on, ok := parseHoldEvent(ev); ok {
				app.handleHold(key, on)
			}
		}
		return nil
	})

	app.mu.Lock()
	app.closed = true
	quitOK := app.quitRequested
	cancel := app.turnCancel
	if app.perm != nil {
		select {
		case app.perm.reply <- tools.ChoiceNo:
		default:
		}
		app.perm = nil
	}
	if app.ask != nil {
		select {
		case app.ask.reply <- askUserReply{
			resp: tools.AskUserResponse{SelectedIndex: -1},
			err:  errors.New(i18n.T("本轮已结束，未收到回答")),
		}:
		default:
		}
		app.ask = nil
	}
	app.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if quitOK {
		return 0
	}
	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		return 1
	}
	return 0
}

func (a *chatApp) loadMessagesFromTree() {
	if a.eng == nil || a.eng.Tree == nil {
		return
	}
	path := a.eng.Tree.ActiveContextPath()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.messages = nil
	a.tools = nil
	for _, n := range path {
		if n == nil || (n.Role != "user" && n.Role != "assistant") {
			continue
		}
		a.seq++
		a.messages = append(a.messages, chatMessage{
			key:       fmt.Sprintf("m%d", a.seq),
			user:      n.Role == "user",
			text:      n.Content,
			reasoning: n.Reasoning,
		})
	}
}

func (a *chatApp) emitStatus(r StatusReport) {
	if r.Model == "" && a.eng != nil {
		r.Model = a.eng.Cfg.Model
	}
	EmitStatus(a.oscOut, r)
}

func (a *chatApp) emitResume() {
	if a.eng == nil || a.eng.Tree == nil {
		return
	}
	sid, _, _ := a.eng.Tree.SnapshotMeta()
	EmitResume(a.oscOut, sid, a.eng.Cfg.Cwd)
}

func (a *chatApp) setNotice(msg string, tone ui.Tone) {
	a.mu.Lock()
	a.notice = msg
	a.noticeTone = tone
	a.mu.Unlock()
}

func (a *chatApp) confirmTool(req tools.ApprovalPrompt) tools.ApprovalChoice {
	reply := make(chan tools.ApprovalChoice, 1)
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return tools.ChoiceNo
	}
	a.perm = &pendingPermission{prompt: req, reply: reply}
	a.mu.Unlock()

	a.emitStatus(StatusReport{
		State:   StateBlocked,
		Blocker: BlockerPermission,
		Msg:     fmt.Sprintf("%s %s", req.ToolName, req.Detail),
	})
	a.render()

	select {
	case choice := <-reply:
		a.mu.Lock()
		a.perm = nil
		a.mu.Unlock()
		a.emitStatus(StatusReport{State: StateWorking, Msg: req.ToolName})
		a.render()
		return choice
	case <-a.ctx.Done():
		a.mu.Lock()
		a.perm = nil
		a.mu.Unlock()
		return tools.ChoiceNo
	}
}

func (a *chatApp) resolvePermission(choice tools.ApprovalChoice) {
	a.mu.Lock()
	p := a.perm
	a.mu.Unlock()
	if p == nil {
		return
	}
	select {
	case p.reply <- choice:
	default:
	}
}

func (a *chatApp) askUser(ctx context.Context, req tools.AskUserRequest) (tools.AskUserResponse, error) {
	reply := make(chan askUserReply, 1)
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return tools.AskUserResponse{SelectedIndex: -1}, errors.New(i18n.T("本轮已结束，未收到回答"))
	}
	a.ask = &pendingQuestion{req: req, answers: map[string]any{}, reply: reply}
	a.mu.Unlock()

	a.emitStatus(StatusReport{
		State:   StateBlocked,
		Blocker: BlockerQuestion,
		Msg:     req.Question,
	})
	a.render()

	select {
	case r := <-reply:
		a.mu.Lock()
		a.ask = nil
		a.mu.Unlock()
		a.emitStatus(StatusReport{State: StateWorking})
		a.render()
		return r.resp, r.err
	case <-ctx.Done():
		a.mu.Lock()
		a.ask = nil
		a.mu.Unlock()
		return tools.AskUserResponse{SelectedIndex: -1}, ctx.Err()
	}
}

func (a *chatApp) resolveAsk(r askUserReply) {
	a.mu.Lock()
	q := a.ask
	a.mu.Unlock()
	if q == nil {
		return
	}
	select {
	case q.reply <- r:
	default:
	}
}

func (a *chatApp) submitPrompt(prompt string, images []string) {
	a.mu.Lock()
	if a.busy {
		a.mu.Unlock()
		return
	}
	turnCtx, turnCancel := context.WithCancel(a.ctx)
	if len(a.attachments) > 0 {
		merged := make([]string, 0, len(images)+len(a.attachments))
		merged = append(merged, images...)
		for _, att := range a.attachments {
			if att.path != "" {
				merged = append(merged, att.path)
			}
		}
		images = merged
		a.attachments = nil
	}
	a.busy = true
	a.turnCancel = turnCancel
	a.notice = ""
	a.progressResume = nil
	a.seq++
	userKey := fmt.Sprintf("m%d", a.seq)
	a.seq++
	asstKey := fmt.Sprintf("m%d", a.seq)
	a.messages = append(a.messages,
		chatMessage{key: userKey, user: true, text: prompt},
		chatMessage{key: asstKey, user: false, streaming: true},
	)
	asstIdx := len(a.messages) - 1
	a.mu.Unlock()

	a.emitStatus(StatusReport{State: StateWorking, Msg: prompt})
	a.render()

	go func() {
		defer turnCancel()
		scheduleRender := func() {
			a.mu.Lock()
			if a.renderPending {
				a.mu.Unlock()
				return
			}
			a.renderPending = true
			a.renderTimer = time.AfterFunc(33*time.Millisecond, func() {
				a.mu.Lock()
				a.renderPending = false
				closed := a.closed
				a.mu.Unlock()
				if !closed {
					a.render()
				}
			})
			a.mu.Unlock()
		}
		out, err := a.eng.RunTurn(
			config.WithLiveStream(turnCtx, true),
			prompt,
			images,
			func(tok string) {
				a.mu.Lock()
				if asstIdx < len(a.messages) && a.messages[asstIdx].key == asstKey {
					a.messages[asstIdx].text += tok
				}
				a.mu.Unlock()
				scheduleRender()
			},
			func(th string) {
				a.mu.Lock()
				if asstIdx < len(a.messages) && a.messages[asstIdx].key == asstKey {
					a.messages[asstIdx].reasoning += th
				}
				a.mu.Unlock()
				scheduleRender()
			},
			func(kind, detail string) {
				a.mu.Lock()
				a.handleToolEventLocked(asstIdx, asstKey, kind, detail)
				a.mu.Unlock()
				scheduleRender()
			},
		)

		a.mu.Lock()
		if a.renderTimer != nil {
			a.renderTimer.Stop()
			a.renderTimer = nil
		}
		a.renderPending = false
		a.busy = false
		a.turnCancel = nil
		if asstIdx < len(a.messages) && a.messages[asstIdx].key == asstKey {
			a.messages[asstIdx].streaming = false
			if out != nil && strings.TrimSpace(a.messages[asstIdx].text) == "" && strings.TrimSpace(out.Answer) != "" {
				a.messages[asstIdx].text = out.Answer
			}
			if err != nil && !errors.Is(err, context.Canceled) {
				uerr := runtime.FormatUserError(err, a.eng.Cfg)
				a.messages[asstIdx].text += i18n.T("\n\n> 错误：") + uerr.FormatString()
			}
		}
		a.mu.Unlock()

		st := a.eng.UsageSnapshot()
		totalTok := uint64(max(st.InputTokens+st.OutputTokens, 0))
		if err != nil && !errors.Is(err, context.Canceled) {
			a.emitStatus(StatusReport{State: StateError, Msg: err.Error(), Tokens: totalTok})
		} else {
			a.emitStatus(StatusReport{State: StateDone, Msg: "Turn finished", Tokens: totalTok})
		}
		a.emitResume()
		a.render()
	}()
}
