package ternui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	"github.com/stencil-hq/tern/sdk/go/tern"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

func (a *chatApp) handleKey(k tern.Key) bool {
	// Quick keyboard approval when a permission prompt is active.
	a.mu.Lock()
	hasPerm := a.perm != nil
	hasAsk := a.ask != nil
	showTree := a.showTree
	hasPicker := a.activePicker != ""
	a.mu.Unlock()

	if hasPicker && k.Is("escape") {
		a.mu.Lock()
		a.activePicker = ""
		a.pickerQuery = ""
		a.mu.Unlock()
		return true
	}

	if hasPerm {
		a.mu.Lock()
		irrev := a.perm != nil && a.perm.prompt.RiskLevel == "irreversible"
		suppressRemember := a.perm != nil && (a.perm.prompt.SuppressRemember || a.perm.prompt.Rule == nil)
		a.mu.Unlock()
		switch {
		case k.Is("y"):
			a.resolvePermission(tools.ChoiceYes)
			return true
		case k.Is("enter"):
			if irrev {
				a.setNotice(i18n.T("不可逆高危操作不能按 Enter 默认放行，请显式按 y 确认或按 n/Esc 拒绝"), ui.ToneWarning)
				return true
			}
			a.resolvePermission(tools.ChoiceYes)
			return true
		case k.Is("a"):
			if !suppressRemember {
				a.resolvePermission(tools.ChoiceAlways)
			}
			return true
		case k.Is("n"), k.Is("escape"):
			a.resolvePermission(tools.ChoiceNo)
			return true
		}
	}

	if showTree && k.Is("escape") {
		a.mu.Lock()
		a.showTree = false
		a.mu.Unlock()
		return true
	}

	switch {
	case k.Is("ctrl+d"):
		return false
	case k.Is("ctrl+c"):
		a.mu.Lock()
		cancel := a.turnCancel
		busy := a.busy
		last := a.lastCtrlC
		now := time.Now()
		a.lastCtrlC = now
		a.mu.Unlock()
		if busy && cancel != nil {
			cancel()
			a.setNotice(i18n.T("已请求中止当前回合"), ui.ToneWarning)
			return true
		}
		if !last.IsZero() && now.Sub(last) < 1500*time.Millisecond {
			return false
		}
		a.setNotice(i18n.T("再按一次 Ctrl+C 或 Ctrl+D 退出"), ui.ToneMuted)
		return true
	case k.Is("ctrl+p"):
		a.toggleBuildPlan()
		return true
	case k.Is("ctrl+t"):
		a.mu.Lock()
		a.showThinking = !a.showThinking
		a.mu.Unlock()
		return true
	case k.Is("enter"):
		a.mu.Lock()
		text := string(a.draft)
		a.draft, a.cursor = nil, 0
		a.mu.Unlock()
		if hasAsk {
			if strings.TrimSpace(text) != "" {
				a.resolveAsk(askUserReply{resp: tools.AskUserResponse{Answer: strings.TrimSpace(text), SelectedIndex: -1, FreeText: true}})
			}
			return true
		}
		a.handleSubmit(text)
		a.mu.Lock()
		quit := a.quitRequested
		a.mu.Unlock()
		return !quit
	case k.Is("escape"):
		if hasAsk {
			a.resolveAsk(askUserReply{
				resp: tools.AskUserResponse{SelectedIndex: -1},
				err:  errors.New(i18n.T("用户取消了提问")),
			})
			return true
		}
		return true
	case k.Is("backspace"):
		a.mu.Lock()
		if a.cursor > 0 {
			a.draft = append(a.draft[:a.cursor-1], a.draft[a.cursor:]...)
			a.cursor--
		}
		a.mu.Unlock()
	case k.Is("delete"):
		a.mu.Lock()
		if a.cursor < len(a.draft) {
			a.draft = append(a.draft[:a.cursor], a.draft[a.cursor+1:]...)
		}
		a.mu.Unlock()
	case k.Is("left"):
		a.mu.Lock()
		a.cursor = max(a.cursor-1, 0)
		a.mu.Unlock()
	case k.Is("right"):
		a.mu.Lock()
		a.cursor = min(a.cursor+1, len(a.draft))
		a.mu.Unlock()
	case k.Is("home"), k.Is("ctrl+a"):
		a.mu.Lock()
		a.cursor = 0
		a.mu.Unlock()
	case k.Is("end"), k.Is("ctrl+e"):
		a.mu.Lock()
		a.cursor = len(a.draft)
		a.mu.Unlock()
	case k.Is("tab"):
		a.mu.Lock()
		draft := string(a.draft)
		cwd := a.completionCwd()
		a.mu.Unlock()
		if ghost := a.cachedCompletionGhost(draft, cwd); ghost != "" {
			a.mu.Lock()
			if string(a.draft) == draft {
				r := []rune(ghost)
				a.draft = append(a.draft[:a.cursor], append(r, a.draft[a.cursor:]...)...)
				a.cursor += len(r)
			}
			a.mu.Unlock()
		}
	case k.Name == "paste" || k.Text != "" && !k.Ctrl && !k.Alt && !k.Meta:
		a.mu.Lock()
		r := []rune(k.Text)
		a.draft = append(a.draft[:a.cursor], append(r, a.draft[a.cursor:]...)...)
		a.cursor += len(r)
		a.mu.Unlock()
	}
	return true
}

func (a *chatApp) toggleBuildPlan() {
	next := config.ModePlan
	if a.eng.Cfg.Mode == config.ModePlan {
		next = config.ModeBuild
	}
	a.switchMode(next)
}

func (a *chatApp) switchMode(next config.Mode) {
	if !next.IsValid() {
		a.setNotice(i18n.T("无效模式，支持 build / plan / ask / auto"), ui.ToneWarning)
		return
	}
	a.mu.Lock()
	busy := a.busy
	a.mu.Unlock()
	if busy {
		a.setNotice(i18n.T("回合进行中，无法切换模式"), ui.ToneWarning)
		return
	}
	a.eng.SwitchMode(next)
	_ = a.eng.RebuildAgent()
	a.setNotice(i18n.T("已切换至 %s 模式", next), ui.ToneInfo)
	a.render()
}

func (a *chatApp) handleSubmit(raw string) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return
	}
	if strings.HasPrefix(text, "/") {
		a.handleSlash(text)
		return
	}
	a.mu.Lock()
	busy := a.busy
	a.mu.Unlock()
	if busy {
		// Live mid-turn steering (interrupt cancellable running tool if active).
		if a.eng.HasCancellableTool() {
			a.eng.InterruptToolAndSteer(text)
			a.setNotice(i18n.T("⚡ 已中断当前命令并注入纠偏指令"), ui.ToneWarning)
		} else {
			a.eng.Steer(text)
			a.setNotice(i18n.T("⚡ 已注入实时纠偏指令（将在当前工具完成后生效）"), ui.ToneInfo)
		}
		a.render()
		return
	}
	a.submitPrompt(text, nil)
}

func (a *chatApp) handleSlash(line string) {
	parts := strings.Fields(line)
	cmd := strings.ToLower(parts[0])
	arg := strings.TrimSpace(strings.TrimPrefix(line, parts[0]))
	switch cmd {
	case "/quit", "/exit":
		a.requestQuit()
		return
	case "/thinking":
		if arg == "" {
			a.cycleThinkingEffort()
		} else if level, ok := config.ParseThinkingEffort(strings.ToLower(arg)); !ok {
			a.setNotice(i18n.T("无效思考强度，支持 off / low / medium / high"), ui.ToneWarning)
		} else {
			a.setThinkingEffort(level)
		}
		return
	case "/clear":
		a.mu.Lock()
		a.messages = nil
		a.tools = nil
		a.agents = nil
		a.showTree = false
		a.mu.Unlock()
		a.setNotice(i18n.T("已清空屏幕显示（会话历史已保留；如需新建空会话请用 /new）"), ui.ToneInfo)
	case "/new":
		a.eng.Tree = session.NewTree(a.eng.Cfg.Cwd)
		_ = a.eng.RebuildAgent()
		a.mu.Lock()
		a.messages = nil
		a.tools = nil
		a.agents = nil
		a.showTree = false
		a.mu.Unlock()
		a.emitResume()
		a.setNotice(i18n.T("已新建空会话"), ui.ToneInfo)
	case "/mode":
		if arg == "" {
			a.toggleBuildPlan()
		} else {
			a.switchMode(config.Mode(strings.ToLower(arg)))
		}
	case "/model":
		a.mu.Lock()
		busy := a.busy
		a.mu.Unlock()
		if busy {
			a.setNotice(i18n.T("回合进行中，无法切换模型"), ui.ToneWarning)
			return
		}
		if arg == "" {
			a.setNotice(i18n.T("当前模型: %s（用法: /model <模型名>）", a.eng.Cfg.Model), ui.ToneInfo)
		} else if err := a.eng.SetProviderAndModel("", arg); err != nil {
			a.setNotice(i18n.T("切换模型失败: ")+err.Error(), ui.ToneError)
		} else {
			a.setNotice(i18n.T("已切换模型至 %s", a.eng.Cfg.Model), ui.ToneSuccess)
			a.emitStatus(StatusReport{State: StateIdle, Model: a.eng.Cfg.Model})
		}
	case "/tree":
		a.mu.Lock()
		a.showTree = !a.showTree
		a.mu.Unlock()
	case "/fork":
		name := arg
		if name == "" {
			name = fmt.Sprintf("branch-%d", time.Now().Unix()%10000)
		}
		if err := a.eng.Tree.Fork(name, ""); err != nil {
			a.setNotice(i18n.T("创建分支失败: ")+err.Error(), ui.ToneError)
		} else {
			_ = a.eng.Tree.Save(a.eng.Cfg.DataDir)
			a.setNotice(i18n.T("已创建并切换分支: ")+name, ui.ToneSuccess)
			a.emitResume()
		}
	case "/checkout":
		if arg == "" {
			a.setNotice(i18n.T("用法: /checkout <分支名或节点ID>"), ui.ToneWarning)
		} else if err := a.eng.Tree.Checkout(arg); err != nil {
			a.setNotice(i18n.T("切换失败: ")+err.Error(), ui.ToneError)
		} else {
			a.loadMessagesFromTree()
			a.setNotice(i18n.T("已切换至 ")+arg, ui.ToneSuccess)
			a.emitResume()
		}
	case "/help":
		a.setNotice(i18n.T("命令: /mode [build|plan|ask|auto] · /model <名> · /thinking [off|low|medium|high] · /compact · /cost · /diff · /undo · /colony · /digest · /permissions · /doctor · /progress · /tree · /fork · /checkout · /clear · /new · /exit · Ctrl+P 切模式 · Ctrl+T 展开思考"), ui.ToneInfo)
	case "/progress":
		a.handleProgressCommand(arg)
		return
	default:
		// Delegate all other slash commands to the shared runtime handler
		// instead of accidentally sending "/cmd" to the LLM as a chat prompt.
		var pendingImages []string
		out, quit := runtime.ExecuteSlash(a.ctx, a.eng, line, &pendingImages)
		if quit {
			a.requestQuit()
			return
		}
		if out != "" {
			if strings.Contains(out, i18n.T("未知命令")) || strings.Contains(out, "Unknown command") {
				a.setNotice(out+i18n.T("（输入 /help 查看可用命令）"), ui.ToneWarning)
			} else {
				a.setNotice(out, ui.ToneInfo)
			}
		} else {
			a.setNotice(i18n.T("未知命令: ")+cmd+i18n.T("（输入 /help 查看可用命令）"), ui.ToneWarning)
		}
	}
	a.render()
}

func (a *chatApp) requestQuit() {
	a.mu.Lock()
	a.quitRequested = true
	cancel := a.runCancel
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *chatApp) pushUndoLocked() {
	cp := append([]rune(nil), a.draft...)
	a.undoStack = append(a.undoStack, draftSnap{text: cp, cursor: a.cursor})
	if len(a.undoStack) > maxUndoSnapshots {
		a.undoStack = a.undoStack[len(a.undoStack)-maxUndoSnapshots:]
	}
}

func (a *chatApp) setThinkingEffort(level config.ThinkingEffort) {
	if a.eng == nil {
		return
	}
	a.mu.Lock()
	busy := a.busy
	a.mu.Unlock()
	if busy {
		a.setNotice(i18n.T("回合进行中，无法切换思考强度"), ui.ToneWarning)
		return
	}
	a.eng.Cfg.ThinkingEffort = level
	_ = a.eng.RebuildAgent()
	a.setNotice(i18n.T("已切换思考强度至 %s", string(level)), ui.ToneInfo)
	a.render()
}

func (a *chatApp) cycleThinkingEffort() {
	if a.eng == nil {
		return
	}
	next := nextThinkingEffort(a.eng.Cfg.ThinkingEffort)
	a.setThinkingEffort(next)
}

func (a *chatApp) handleClipboard(pkt tern.Clipboard) {
	if a.clip == nil {
		return
	}
	replySeq, item := a.clip.feed(pkt)
	if replySeq != "" && a.oscOut != nil {
		_, _ = io.WriteString(a.oscOut, replySeq)
	}
	if item == nil {
		return
	}
	if item.Text != "" {
		a.mu.Lock()
		a.pushUndoLocked()
		r := []rune(item.Text)
		a.draft = append(a.draft[:a.cursor], append(r, a.draft[a.cursor:]...)...)
		a.cursor += len(r)
		a.mu.Unlock()
		a.render()
		return
	}
	if len(item.Paths) > 0 {
		a.mu.Lock()
		for _, p := range item.Paths {
			a.seq++
			var size int64
			if st, err := os.Stat(p); err == nil {
				size = st.Size()
			}
			a.attachments = append(a.attachments, chatAttachment{
				id:   fmt.Sprintf("att-%d", a.seq),
				name: filepath.Base(p),
				path: p,
				size: size,
			})
		}
		a.mu.Unlock()
		a.render()
		return
	}
	if len(item.Data) > 0 && strings.HasPrefix(strings.ToLower(item.MIME), "image/") {
		tmpPath, err := writeTempAttachment(item.Data, item.MIME)
		if err != nil {
			a.setNotice(i18n.T("保存粘贴图片失败: ")+err.Error(), ui.ToneError)
			a.render()
			return
		}
		blobID := ""
		if a.sess != nil && len(item.Data) <= tern.MaxBlob {
			if id, berr := a.sess.Blob(item.Data, item.MIME); berr == nil {
				blobID = id
			}
		}
		a.mu.Lock()
		a.seq++
		a.tempFiles = append(a.tempFiles, tmpPath)
		a.attachments = append(a.attachments, chatAttachment{
			id:     fmt.Sprintf("att-%d", a.seq),
			name:   filepath.Base(tmpPath),
			path:   tmpPath,
			mime:   item.MIME,
			size:   int64(len(item.Data)),
			blobID: blobID,
			temp:   true,
		})
		a.mu.Unlock()
		a.render()
	}
}

func (a *chatApp) removeAttachment(id string) {
	a.mu.Lock()
	kept := a.attachments[:0]
	for _, att := range a.attachments {
		if att.id == id {
			continue
		}
		kept = append(kept, att)
	}
	a.attachments = kept
	a.mu.Unlock()
	a.render()
}

func (a *chatApp) cleanupTempAttachments() {
	a.mu.Lock()
	files := a.tempFiles
	a.tempFiles = nil
	a.mu.Unlock()
	for _, f := range files {
		_ = os.Remove(f)
	}
}

func (a *chatApp) handleHold(key string, on bool) {
	if key != "space" {
		return
	}
	a.mu.Lock()
	a.holding = on
	if on && len(a.draft) > 0 && a.cursor > 0 && a.draft[a.cursor-1] == ' ' {
		a.draft = append(a.draft[:a.cursor-1], a.draft[a.cursor:]...)
		a.cursor--
	}
	a.mu.Unlock()

	voiceCmd := strings.TrimSpace(os.Getenv("FORGE_VOICE_CMD"))
	if on {
		if voiceCmd == "" {
			a.setNotice(i18n.T("按住 Space（可设置 FORGE_VOICE_CMD 接入语音转写）"), ui.ToneMuted)
			a.render()
			return
		}
		a.setNotice(i18n.T("按住 Space 录音中…（松开结束）"), ui.ToneAccent)
		a.render()
		return
	}
	if voiceCmd == "" {
		a.setNotice("", ui.ToneMuted)
		a.render()
		return
	}
	a.mu.Lock()
	if a.voiceBusy {
		a.mu.Unlock()
		return
	}
	a.voiceBusy = true
	a.mu.Unlock()
	a.setNotice(i18n.T("语音识别中…"), ui.ToneMuted)
	a.render()
	go func() {
		defer func() {
			a.mu.Lock()
			a.voiceBusy = false
			a.mu.Unlock()
		}()
		base := a.ctx
		if base == nil {
			base = context.Background()
		}
		vctx, cancel := context.WithTimeout(base, 15*time.Second)
		defer cancel()
		cmd := voiceCommand(vctx, goruntime.GOOS, voiceCmd)
		out, err := cmd.Output()
		if err != nil {
			a.setNotice(i18n.T("语音命令执行失败: ")+err.Error(), ui.ToneError)
		} else if txt := strings.TrimSpace(string(out)); txt != "" {
			a.mu.Lock()
			if !a.closed {
				a.pushUndoLocked()
				r := []rune(txt)
				a.draft = append(a.draft[:a.cursor], append(r, a.draft[a.cursor:]...)...)
				a.cursor += len(r)
			}
			a.mu.Unlock()
			a.setNotice(i18n.T("已插入语音转写文本"), ui.ToneSuccess)
		} else {
			a.setNotice("", ui.ToneMuted)
		}
		a.render()
	}()
}
