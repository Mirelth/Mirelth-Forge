package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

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
		debouncing := !m.Modal.OpenedAt.IsZero() && time.Since(m.Modal.OpenedAt) < 250*time.Millisecond
		irreversible := m.Modal.Prompt.RiskLevel == "irreversible"
		suppressRemember := m.Modal.Prompt.SuppressRemember || m.Modal.Prompt.Rule == nil
		if k.Kind == KeyMouseLeftClick {
			if hit, ok := m.HitTest(k.MouseX, k.MouseY); ok && hit.Kind == HitApprovalChoice {
				switch hit.Text {
				case "y":
					if !debouncing {
						m.Modal.Reply <- tools.ChoiceYes
						m.Modal = nil
					}
				case "n", "esc":
					m.Modal.Reply <- tools.ChoiceNo
					m.Modal = nil
				case "a":
					if !debouncing && !suppressRemember {
						m.Modal.Reply <- tools.ChoiceAlways
						m.Modal = nil
					}
				case "s":
					if !debouncing && !suppressRemember {
						m.Modal.Reply <- tools.ChoicePersist
						m.Modal = nil
					}
				}
			}
			return false
		}
		pageStep := max(3, m.Height/4)
		switch k.Kind {
		case KeyRune:
			if debouncing {
				return false
			}
			switch strings.ToLower(string(k.Rune)) {
			case "y":
				m.Modal.Reply <- tools.ChoiceYes
				m.Modal = nil
			case "n":
				m.Modal.Reply <- tools.ChoiceNo
				m.Modal = nil
			case "a":
				if !suppressRemember {
					m.Modal.Reply <- tools.ChoiceAlways
					m.Modal = nil
				}
			case "s":
				if !suppressRemember {
					m.Modal.Reply <- tools.ChoicePersist
					m.Modal = nil
				}
			}
		case KeyEnter:
			if debouncing || irreversible {
				if irreversible {
					m.StatusNote = i18n.T("不可逆高危操作不能按 Enter 默认放行，请显式按 y 确认或按 n/Esc 拒绝")
				}
				return false
			}
			m.Modal.Reply <- tools.ChoiceYes
			m.Modal = nil
		case KeyEsc, KeyCtrlC:
			m.Modal.Reply <- tools.ChoiceNo
			m.Modal = nil
		case KeyUp, KeyMouseWheelUp:
			if m.Modal.Scroll > 0 {
				m.Modal.Scroll--
			}
		case KeyPgUp:
			m.Modal.Scroll = max(0, m.Modal.Scroll-pageStep)
		case KeyDown, KeyMouseWheelDown:
			m.Modal.Scroll++
		case KeyPgDn:
			m.Modal.Scroll += pageStep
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
		if k.Kind == KeyCtrlV {
			if txt, terr := readClipboardText(); terr == nil {
				k = KeyEvent{Kind: KeyPaste, Text: txt}
			} else {
				m.Setup.ErrMsg = terr.Error()
				return false
			}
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

	// 1.4 Mouse left-click dispatch via HitMap (buttons, fold toggles, todo bar, picker rows)
	if k.Kind == KeyMouseLeftClick {
		hit, ok := m.HitTest(k.MouseX, k.MouseY)
		if !ok {
			if m.MouseCapture && !m.MouseHintShown {
				m.MouseHintShown = true
				m.StatusNote = i18n.T("提示：按住 Shift 拖选，或按 Alt+M 切换终端原生划选")
			}
			return false
		}
		switch hit.Kind {
		case HitPickerItem:
			if m.Picker != nil && hit.ItemIdx >= 0 && hit.ItemIdx < len(m.Picker.Items) {
				m.Picker.Idx = hit.ItemIdx
				return handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyEnter}, turnCancel, startTurn, startAsyncTeam, refreshComp, refreshBanner)
			}
			return false
		case HitToggleTodoPanel:
			if m.Picker != nil && m.Picker.Kind == "todo" {
				m.Picker = nil
			} else if p := buildTodoPicker(m, eng); p != nil {
				m.CloseCompletions()
				m.Picker = p
			} else {
				m.StatusNote = i18n.T("当前没有活跃任务清单")
			}
			return false
		case HitScrollToBottom:
			m.ScrollOffset = 0
			return false
		case HitCompletionItem:
			if m.CompOpen && hit.ItemIdx >= 0 && hit.ItemIdx < len(m.CompItems) {
				m.CompIdx = hit.ItemIdx
				return handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyEnter}, turnCancel, startTurn, startAsyncTeam, refreshComp, refreshBanner)
			}
			return false
		case HitStatusMode:
			togglePlanBuild(eng, m)
			return false
		case HitStatusModel:
			if !m.Streaming {
				m.CloseCompletions()
				m.Picker = buildModelPicker(eng.Cfg)
			}
			return false
		case HitStatusThinking:
			if !m.Streaming {
				m.CloseCompletions()
				m.Picker = buildThinkingPicker(eng.Cfg)
			}
			return false
		case HitRemovePendingImage:
			if hit.ItemIdx >= 0 && hit.ItemIdx < len(m.PendingImages) {
				removed := filepath.Base(m.PendingImages[hit.ItemIdx])
				m.PendingImages = append(m.PendingImages[:hit.ItemIdx], m.PendingImages[hit.ItemIdx+1:]...)
				m.StatusNote = fmt.Sprintf(i18n.T("已移除图片：%s"), removed)
			}
			return false
		case HitQueueEdit:
			if len(m.QueuedPrompts) > 0 {
				m.Input.Set(m.QueuedPrompts[0])
				m.QueuedPrompts = m.QueuedPrompts[1:]
				m.StatusNote = i18n.T("已拉回队头追问到输入框")
			}
			return false
		case HitQueueClear:
			m.QueuedPrompts = nil
			m.StatusNote = i18n.T("已清空排队追问")
			return false
		case HitQuickCompact:
			if !m.Streaming {
				if out, _ := runtime.ExecuteSlash(ctx, eng, "/compact", &m.PendingImages); out != "" {
					m.AppendEntry(RoleNotice, "", out)
				}
			}
			return false
		case HitStarterPrompt:
			if hit.Text != "" {
				m.Input.Set(hit.Text)
			}
			return false
		case HitRetryTurn:
			if !m.Streaming && strings.TrimSpace(m.LastFailedPrompt) != "" {
				p := m.LastFailedPrompt
				m.PendingImages = append([]string(nil), m.LastFailedImages...)
				m.LastFailedPrompt = ""
				m.LastFailedImages = nil
				startTurn(p)
			}
			return false
		}
		if m.Picker != nil {
			return false
		}
		switch hit.Kind {
		case HitToggleTurnTrace:
			m.ToggleTurnTrace(hit.TurnID)
		case HitToggleThought:
			m.ToggleEntryThought(hit.EntryIdx)
		case HitToggleTool:
			m.ToggleEntryTool(hit.EntryIdx)
		case HitCopyText:
			CopyTextToClipboard(m, hit.Text, hit.Label)
		}
		return false
	}

	// 1.5 Picker modal (/tree or /resume interactive selector, ask_user prompt, colony hub)
	if m.Picker != nil {
		if m.Picker.Kind == "todo" && actionForKey(m, k.Kind) == "todo.panel" {
			m.Picker = nil
			return false
		}
		prevIdx := m.Picker.Idx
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
			if m.Picker.Kind == "auto_confirm" {
				m.StatusNote = i18n.T("已取消切换到 Auto 模式")
			}
			m.Picker = nil
		case KeyUp, KeyShiftTab, KeyMouseWheelUp:
			if m.Picker.Kind == "ask_user" {
				if pending := pendingAskFor(m); pending != nil {
					pending.ui.Prev()
					m.Picker.Idx = pending.ui.Index()
				}
			} else if len(m.Picker.Items) > 0 {
				m.Picker.Idx = (m.Picker.Idx - 1 + len(m.Picker.Items)) % len(m.Picker.Items)
			}
		case KeyDown, KeyTab, KeyMouseWheelDown:
			if m.Picker.Kind == "ask_user" {
				if pending := pendingAskFor(m); pending != nil {
					pending.ui.Next()
					m.Picker.Idx = pending.ui.Index()
				}
			} else if len(m.Picker.Items) > 0 {
				m.Picker.Idx = (m.Picker.Idx + 1) % len(m.Picker.Items)
			}
		case KeyLeft:
			if m.Picker.Kind != "ask_user" && len(m.Picker.Items) > 0 {
				m.Picker.Idx = (m.Picker.Idx - 1 + len(m.Picker.Items)) % len(m.Picker.Items)
			}
		case KeyRight:
			if m.Picker.Kind != "ask_user" && len(m.Picker.Items) > 0 {
				m.Picker.Idx = (m.Picker.Idx + 1) % len(m.Picker.Items)
			}
		case KeyPgUp:
			if m.Picker.Kind == "ask_user" {
				if len(m.Picker.Body) > 0 {
					m.Picker.BodyScroll = max(0, m.Picker.BodyScroll-6)
				} else if pending := pendingAskFor(m); pending != nil {
					pending.ui.Prev()
					m.Picker.Idx = pending.ui.Index()
				}
			} else if len(m.Picker.Items) > 0 {
				m.Picker.Idx = max(0, m.Picker.Idx-5)
			}
		case KeyPgDn:
			if m.Picker.Kind == "ask_user" {
				if len(m.Picker.Body) > 0 {
					m.Picker.BodyScroll += 6
				} else if pending := pendingAskFor(m); pending != nil {
					pending.ui.Next()
					m.Picker.Idx = pending.ui.Index()
				}
			} else if len(m.Picker.Items) > 0 {
				m.Picker.Idx = min(len(m.Picker.Items)-1, m.Picker.Idx+5)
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
				case "auto_confirm":
					if sel.ID == "confirm" {
						m.AutoConfirmed = true
						applyMode(eng, m, config.ModeAuto)
					} else {
						m.StatusNote = i18n.T("已取消切换到 Auto 模式")
					}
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
				case "progress_resume":
					applyProgressResumeAction(eng, m, sel.ID)
					refreshBanner()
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
				case "thinking":
					if out, _ := runtime.ExecuteSlash(ctx, eng, "/thinking "+sel.ID, &m.PendingImages); out != "" {
						m.AppendEntry(RoleNotice, "", out)
					}
					m.StatusNote = fmt.Sprintf(i18n.T("已切换思考强度为 %s"), sel.ID)
					refreshBanner()
				case "context":
					if out, _ := runtime.ExecuteSlash(ctx, eng, "/context "+sel.ID, &m.PendingImages); out != "" {
						m.AppendEntry(RoleNotice, "", out)
					}
					refreshBanner()
				case "skills":
					m.Input.Set(fmt.Sprintf(i18n.T("请使用 %s 技能："), sel.ID))
					m.StatusNote = fmt.Sprintf(i18n.T("✓ 已选用技能 %s（补充需求后按 Enter 发送，或直接回车执行）"), sel.ID)
				case "provider":
					if out, _ := runtime.ExecuteSlash(ctx, eng, "/provider "+sel.ID, &m.PendingImages); out != "" {
						m.AppendEntry(RoleNotice, "", out)
					}
					refreshBanner()
				case "tools":
					if out, _ := runtime.ExecuteSlash(ctx, eng, "/tools "+sel.ID, &m.PendingImages); out != "" {
						m.AppendEntry(RoleNotice, "", out)
					}
					refreshBanner()
				case "language":
					if out, _ := runtime.ExecuteSlash(ctx, eng, "/language "+sel.ID, &m.PendingImages); out != "" {
						m.AppendEntry(RoleNotice, "", out)
					}
					refreshBanner()
				case "theme":
					handleTUICommand("/theme "+sel.ID, "/theme", []string{"/theme", sel.ID}, m, eng)
					refreshBanner()
				case "statusline":
					handleTUICommand("/statusline "+sel.ID, "/statusline", []string{"/statusline", sel.ID}, m, eng)
					refreshBanner()
				case "digest":
					if out, _ := runtime.ExecuteSlash(ctx, eng, "/digest approve "+sel.ID, &m.PendingImages); out != "" {
						m.AppendEntry(RoleNotice, "", out)
					}
					refreshBanner()
				case "permissions":
					if out, _ := runtime.ExecuteSlash(ctx, eng, "/allow "+sel.ID+" --save", &m.PendingImages); out != "" {
						m.AppendEntry(RoleNotice, "", out)
					}
					refreshBanner()
				case "agents":
					if strings.HasPrefix(sel.ID, "preset:") {
						name := strings.TrimPrefix(sel.ID, "preset:")
						if out, _ := runtime.ExecuteSlash(ctx, eng, "/agent "+name, &m.PendingImages); out != "" {
							m.AppendEntry(RoleNotice, "", out)
						}
						syncModeFromEngine(m, eng)
						refreshBanner()
					} else if strings.HasPrefix(sel.ID, "role:") {
						name := strings.TrimPrefix(sel.ID, "role:")
						m.Input.Set(fmt.Sprintf(i18n.T("请派发 %s 子代理："), name))
						m.StatusNote = fmt.Sprintf(i18n.T("✓ 已选用子代理角色 %s（补充任务后按 Enter 发送）"), name)
					}
				case "checkpoints":
					if out, _ := runtime.ExecuteSlash(ctx, eng, "/undo "+sel.ID, &m.PendingImages); out != "" {
						m.AppendEntry(RoleNotice, "", out)
					}
					hydrateFromTree(eng, m)
					refreshBanner()
				case "history":
					m.Input.Set(sel.ID)
					m.StatusNote = i18n.T("已填入历史输入")
				case "find":
					if idx, err := strconv.Atoi(sel.ID); err == nil && idx >= 0 && idx < len(m.Entries) {
						m.SearchQuery = filter
						m.PendingScrollEntryIdx = idx
						m.StatusNote = i18n.T("已跳转到匹配项（Esc 清除高亮）")
					}
				case "rewind":
					if strings.HasPrefix(sel.ID, "snap:") {
						rest := strings.TrimPrefix(sel.ID, "snap:")
						parts := strings.SplitN(rest, "|", 2)
						if out, _ := runtime.ExecuteSlash(ctx, eng, "/undo "+parts[0], &m.PendingImages); out != "" {
							m.AppendEntry(RoleNotice, "", out)
						}
						hydrateFromTree(eng, m)
						if len(parts) == 2 && strings.TrimSpace(parts[1]) != "" {
							m.Input.Set(parts[1])
						}
					} else if strings.HasPrefix(sel.ID, "node:") {
						rest := strings.TrimPrefix(sel.ID, "node:")
						parts := strings.SplitN(rest, "|", 2)
						if parts[0] != "" && eng != nil && eng.Tree != nil {
							if err := eng.Tree.Checkout(parts[0]); err != nil {
								m.AppendEntry(RoleError, "", i18n.T("切换节点失败：")+err.Error())
							} else {
								_ = eng.RebuildAgent()
								_ = eng.SyncMemoryFromTree(ctx)
								hydrateFromTree(eng, m)
							}
						}
						if len(parts) == 2 && strings.TrimSpace(parts[1]) != "" {
							m.Input.Set(parts[1])
						}
					}
					refreshBanner()
				case "tasks":
					if out, _ := runtime.ExecuteSlash(ctx, eng, "/tasks output "+sel.ID, &m.PendingImages); out != "" {
						m.AppendEntry(RoleNotice, "", out)
					}
				case "todo":
					if len(m.Todos) == 0 && eng != nil && eng.Todos != nil {
						m.Todos = eng.Todos.List()
					}
					if idx, err := strconv.Atoi(sel.ID); err == nil && idx >= 0 && idx < len(m.Todos) {
						switch m.Todos[idx].Status {
						case "pending":
							m.Todos[idx].Status = "in_progress"
						case "in_progress":
							m.Todos[idx].Status = "done"
						default:
							m.Todos[idx].Status = "pending"
						}
						if eng != nil && eng.Todos != nil {
							eng.Todos.Set(m.Todos)
						}
					}
					if p := buildTodoPicker(m, eng); p != nil {
						p.Idx = min(prevIdx, len(p.Items)-1)
						m.Picker = p
					}
					return false
				case "colony_hub":
					if eng.TeamBoard != nil {
						if detail := formatColonyWorkerDetail(eng.TeamBoard.Snapshot(), sel.ID); detail != "" {
							m.AppendEntry(RoleNotice, "", detail)
						}
					}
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
			if (m.Picker.Kind == "model" || m.Picker.Kind == "skills" || m.Picker.Kind == "provider" || m.Picker.Kind == "agents" || m.Picker.Kind == "history" || m.Picker.Kind == "find") && len(m.Picker.Filter) > 0 {
				rs := []rune(m.Picker.Filter)
				m.Picker.Filter = string(rs[:len(rs)-1])
				filterModelPicker(m.Picker)
			}
			if m.Picker.Kind == "worktree" && len(m.Picker.Filter) > 0 {
				rs := []rune(m.Picker.Filter)
				m.Picker.Filter = string(rs[:len(rs)-1])
			}
		case KeyCtrlU:
			if m.Picker.Kind == "model" || m.Picker.Kind == "skills" || m.Picker.Kind == "provider" || m.Picker.Kind == "agents" || m.Picker.Kind == "worktree" || m.Picker.Kind == "history" || m.Picker.Kind == "find" {
				m.Picker.Filter = ""
				filterModelPicker(m.Picker)
			}
		case KeyCtrlV:
			if txt, terr := readClipboardText(); terr == nil {
				pasteIntoPicker(m, txt)
			} else {
				m.StatusNote = terr.Error()
			}
		case KeyPaste:
			pasteIntoPicker(m, k.Text)
			return false
		case KeyRune:
			if m.Picker.Kind == "ask_user" {
				if pending := pendingAskFor(m); pending != nil && pending.ui.TypeRune(k.Rune) {
					m.Picker.Filter = pending.ui.Text()
				}
				return false
			}
			if m.Picker.Kind == "model" || m.Picker.Kind == "skills" || m.Picker.Kind == "provider" || m.Picker.Kind == "agents" || m.Picker.Kind == "history" || m.Picker.Kind == "find" {
				m.Picker.Filter += string(k.Rune)
				filterModelPicker(m.Picker)
				return false
			}
			if m.Picker.Kind == "colony_hub" && len(m.Picker.Items) > 0 {
				sel := m.Picker.Items[m.Picker.Idx]
				switch k.Rune {
				case 'a', 'A':
					msg, _, err := eng.ApplyTeamWorkerPatch(ctx, sel.ID)
					if err != nil {
						m.AppendEntry(RoleError, "", i18n.T("合回失败：")+err.Error())
					} else if msg != "" {
						m.AppendEntry(RoleNotice, "", msg)
					}
					if p := buildColonyHubPicker(eng); p != nil {
						p.Idx = min(m.Picker.Idx, len(p.Items)-1)
						refreshColonyHubBody(p, eng.TeamBoard.Snapshot())
						m.Picker = p
					}
					return false
				case 's', 'S':
					m.Picker = nil
					m.Input.Set("/colony steer " + sel.ID + " ")
					m.StatusNote = fmt.Sprintf(i18n.T("输入纠偏指令后按 Enter 发送给 %s"), sel.ID)
					return false
				case 'r', 'R':
					if p := buildColonyHubPicker(eng); p != nil {
						p.Idx = min(m.Picker.Idx, len(p.Items)-1)
						refreshColonyHubBody(p, eng.TeamBoard.Snapshot())
						m.Picker = p
					}
					return false
				}
			}
			if m.Picker.Kind == "digest" && (k.Rune == 'r' || k.Rune == 'R') && len(m.Picker.Items) > 0 {
				sel := m.Picker.Items[m.Picker.Idx]
				if out, _ := runtime.ExecuteSlash(ctx, eng, "/digest rollback "+sel.ID, &m.PendingImages); out != "" {
					m.AppendEntry(RoleNotice, "", out)
				}
				m.Picker = buildDigestPicker(eng)
				return false
			}
			if m.Picker.Kind == "tasks" && (k.Rune == 'k' || k.Rune == 'K') && len(m.Picker.Items) > 0 {
				sel := m.Picker.Items[m.Picker.Idx]
				if out, _ := runtime.ExecuteSlash(ctx, eng, "/tasks kill "+sel.ID, &m.PendingImages); out != "" {
					m.AppendEntry(RoleNotice, "", out)
				}
				m.Picker = buildTasksPicker(eng)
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
		if m.Picker != nil && m.Picker.Kind == "colony_hub" && m.Picker.Idx != prevIdx && eng.TeamBoard != nil {
			refreshColonyHubBody(m.Picker, eng.TeamBoard.Snapshot())
		}
		return false
	}

	// 2. Global shortcuts (hard safety/clipboard keys stay fixed; action keys honor keybindings.json)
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
	case KeyCtrlV:
		if txt, terr := readClipboardText(); terr == nil {
			if paths, ok := ExtractDroppedImagePaths(txt); ok {
				m.PendingImages = append(m.PendingImages, paths...)
				m.StatusNote = fmt.Sprintf(i18n.T("已自动挂载 %d 张拖拽/粘贴图片"), len(paths))
				return false
			}
			if paste := NormalizePasteText(txt); paste != "" {
				folded, lines := m.Input.InsertLargePaste(paste)
				m.CloseCompletions()
				refreshComp()
				if folded {
					m.StatusNote = fmt.Sprintf(i18n.T("已折叠粘贴长文本（%d 行，发送时自动展开）"), lines)
				} else {
					m.StatusNote = fmt.Sprintf(i18n.T("已粘贴剪贴板文本（%d 行）"), lines)
				}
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
	case KeyPgUp, KeyMouseWheelUp:
		if k.Kind == KeyMouseWheelUp && m.CompOpen {
			m.CycleCompletion(-1)
			return false
		}
		m.ScrollBy(5)
		return false
	case KeyPgDn, KeyMouseWheelDown:
		if k.Kind == KeyMouseWheelDown && m.CompOpen {
			m.CycleCompletion(1)
			return false
		}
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
			if m.Banner.Kind == progressResumeKind {
				applyProgressResumeAction(eng, m, "ignore")
			} else {
				m.Banner = nil
			}
			return false
		}
		if m.SearchQuery != "" {
			m.SearchQuery = ""
			m.StatusNote = i18n.T("已清除搜索高亮")
			return false
		}
		if m.Input.Len() == 0 {
			if time.Since(m.LastEsc) < 700*time.Millisecond {
				m.LastEsc = time.Time{}
				if p := buildRewindPicker(m, eng); p != nil {
					m.Picker = p
				} else {
					m.StatusNote = i18n.T("当前没有可回溯的历史节点")
				}
				return false
			}
			m.LastEsc = time.Now()
			m.StatusNote = i18n.T("再按一次 Esc 打开回溯重编辑")
		}
		return false
	}
	if !(m.CompOpen && (k.Kind == KeyShiftTab || k.Kind == KeyTab)) {
		switch actionForKey(m, k.Kind) {
		case "mode.cycle":
			togglePlanBuild(eng, m)
			return false
		case "tools.toggle_defer":
			toggleDeferTools(eng, m)
			return false
		case "setup.open":
			if !m.Streaming {
				m.CloseCompletions()
				m.Setup = NewSetupState(eng.Cfg, false)
			}
			return false
		case "colony.hub":
			if p := buildColonyHubPicker(eng); p != nil {
				m.CloseCompletions()
				m.Picker = p
			} else {
				m.StatusNote = i18n.T("当前会话尚未启动 Colony 蚁群（用 /colony <任务> 启动）")
			}
			return false
		case "todo.panel":
			if p := buildTodoPicker(m, eng); p != nil {
				m.CloseCompletions()
				m.Picker = p
			} else {
				m.StatusNote = i18n.T("当前没有活跃任务清单")
			}
			return false
		case "trace.toggle":
			m.ToggleTraces()
			return false
		case "reply.copy":
			CopyLatestAssistantReply(m)
			return false
		case "history.search":
			if !m.Streaming {
				m.CloseCompletions()
				m.Picker = buildHistoryPicker(m)
			}
			return false
		case "transcript.find":
			m.CloseCompletions()
			m.Picker = buildFindPicker(m, "")
			return false
		case "model.cycle":
			cycleQuickModel(ctx, eng, m, refreshBanner)
			return false
		case "thoughts.toggle":
			m.ToggleThoughts()
			return false
		case "tool_output.toggle":
			m.ToggleToolOutput()
			return false
		case "screen.clear":
			m.ClearTranscript()
			m.StatusNote = i18n.T("已清屏（会话树保留）")
			return false
		case "mouse.toggle":
			toggleMouseCapture(m)
			return false
		case "editor.open":
			if !m.Streaming {
				if txt, ok, eerr := openExternalEditor(m, m.Input.Text()); eerr != nil {
					m.StatusNote = i18n.T("外部编辑器失败：") + eerr.Error()
				} else if ok {
					m.Input.Set(txt)
					m.StatusNote = i18n.T("已从外部编辑器载入内容")
				}
			}
			return false
		}
	}

	// 3. Completion popup navigation
	if m.CompOpen {
		switch k.Kind {
		case KeyUp, KeyLeft:
			m.CycleCompletion(-1)
			return false
		case KeyDown, KeyRight:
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
			var selected CompletionItem
			kind := m.CompKind
			if m.CompIdx >= 0 && m.CompIdx < len(m.CompItems) {
				selected = m.CompItems[m.CompIdx]
			}
			m.AcceptCompletion()
			if kind != "slash" || (selected.Label != selected.Insert && !isInstantPickerCommand(selected.Insert)) {
				return false
			}
		case KeyRune:
			if k.Rune == ' ' {
				m.AcceptCompletion()
				return false
			}
		}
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
		line := strings.TrimSpace(m.Input.ResolveText())
		m.Input.Clear()
		m.CloseCompletions()
		if line == "" {
			if !m.Streaming && m.Banner != nil && m.Banner.Kind == progressResumeKind {
				if info, ok := eng.ProgressResumeInfo(); ok {
					m.Picker = buildProgressResumePicker(info)
				} else {
					m.Banner = nil
				}
			}
			return false
		}
		if m.Streaming {
			m.Input.PushHistory(line)
			if strings.HasPrefix(line, "/") {
				fields := strings.Fields(line)
				firstCmd := strings.ToLower(fields[0])
				safeWhileStreaming := false
				switch firstCmd {
				case "/queue", "/cost", "/copy", "/mouse", "/find", "/help", "/hotkeys", "/todo", "/statusline", "/theme", "/digest", "/permissions", "/doctor":
					safeWhileStreaming = true
				case "/colony", "/team", "/ants", "/swarm":
					if len(fields) == 1 || strings.EqualFold(fields[1], "board") || strings.EqualFold(fields[1], "status") || strings.EqualFold(fields[1], "hub") {
						safeWhileStreaming = true
					}
				}
				if safeWhileStreaming {
					if firstCmd == "/todo" && len(fields) == 1 {
						if p := buildTodoPicker(m, eng); p != nil {
							m.Picker = p
							return false
						}
					}
					if firstCmd == "/mouse" {
						toggleMouseCapture(m)
						return false
					}
					if handleTUICommand(line, firstCmd, fields, m, eng) {
						refreshBanner()
						return false
					}
					out, quit := runtime.ExecuteSlash(ctx, eng, line, &m.PendingImages)
					if out != "" {
						m.AppendEntry(RoleNotice, "", out)
					}
					refreshBanner()
					return quit
				}
			}
			if eng.HasCancellableTool() {
				eng.InterruptToolAndSteer(line)
				m.AppendEntry(RoleNotice, "", i18n.T("⚡ 已中断当前命令并注入纠偏指令：")+line)
				m.StatusNote = i18n.T("⚡ 已中断当前命令并注入纠偏指令")
			} else {
				eng.Steer(line)
				m.AppendEntry(RoleNotice, "", i18n.T("⚡ 已注入实时纠偏指令：")+line)
				m.StatusNote = i18n.T("⚡ 已注入实时纠偏指令（将在当前工具完成后生效）")
			}
			return false
		}
		if strings.HasPrefix(line, "!") {
			m.Input.PushHistory(line)
			cmdText := strings.TrimSpace(strings.TrimPrefix(line, "!"))
			if cmdText != "" {
				m.AppendEntry(RoleUser, "", line)
				if m.runQuickShell != nil {
					m.StatusNote = i18n.T("正在执行本地命令...")
					m.runQuickShell(cmdText)
				} else {
					res := runtime.RunQuickShell(ctx, eng, cmdText)
					m.AppendEntry(RoleTool, "! "+cmdText, res)
					m.StatusNote = i18n.T("本地命令输出已注入上下文")
				}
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
				if txt, ok, eerr := openExternalEditor(m, ""); eerr != nil {
					m.AppendEntry(RoleError, "", i18n.T("外部编辑器失败：")+eerr.Error())
				} else if ok {
					m.Input.Set(txt)
					m.StatusNote = i18n.T("已从外部编辑器载入内容")
				}
				return false
			}
			if firstCmd == "/retry" {
				if strings.TrimSpace(m.LastFailedPrompt) == "" {
					m.StatusNote = i18n.T("当前没有可重试的失败请求")
					return false
				}
				p := m.LastFailedPrompt
				m.PendingImages = append([]string(nil), m.LastFailedImages...)
				m.LastFailedPrompt = ""
				m.LastFailedImages = nil
				startTurn(p)
				return false
			}
			if firstCmd == "/mouse" {
				toggleMouseCapture(m)
				return false
			}
			if (firstCmd == "/model" || firstCmd == "/models") && len(fields) == 1 {
				m.Picker = buildModelPicker(eng.Cfg)
				return false
			}
			if firstCmd == "/checkout" && len(fields) == 1 && eng.Tree != nil && eng.Tree.NodeCount() > 0 {
				m.Picker = buildTreePicker(eng.Tree)
				return false
			}
			if firstCmd == "/provider" && len(fields) == 1 {
				m.Picker = buildProviderPicker(eng.Cfg)
				return false
			}
			if firstCmd == "/tools" && len(fields) == 1 {
				if config.NormalizeToolProfile(eng.Cfg.ToolProfile) == config.ToolProfileMinimal {
					m.StatusNote = i18n.T("当前为 minimal 精简模式（仅 6 个核心工具），无需切换延迟加载")
					return false
				}
				m.Picker = buildToolsPicker(eng.Cfg)
				return false
			}
			if firstCmd == "/language" && len(fields) == 1 {
				m.Picker = buildLanguagePicker()
				return false
			}
			if firstCmd == "/theme" && len(fields) == 1 {
				m.Picker = buildThemePicker(m)
				return false
			}
			if firstCmd == "/statusline" && len(fields) == 1 {
				m.Picker = buildStatuslinePicker(m)
				return false
			}
			if (firstCmd == "/agents" || firstCmd == "/agent") && len(fields) == 1 {
				m.Picker = buildAgentsPicker(eng)
				return false
			}
			if firstCmd == "/checkpoints" && len(fields) == 1 {
				if p := buildCheckpointsPicker(eng); p != nil {
					m.Picker = p
					return false
				}
			}
			if firstCmd == "/tasks" && len(fields) == 1 {
				if p := buildTasksPicker(eng); p != nil {
					m.Picker = p
					return false
				}
			}
			if firstCmd == "/todo" && len(fields) == 1 {
				if p := buildTodoPicker(m, eng); p != nil {
					m.Picker = p
					return false
				}
			}
			if firstCmd == "/digest" && len(fields) == 1 {
				if p := buildDigestPicker(eng); p != nil {
					m.Picker = p
					return false
				}
			}
			if firstCmd == "/permissions" && (len(fields) == 1 || (len(fields) == 2 && strings.EqualFold(fields[1], "suggest"))) {
				if p := buildPermissionsPicker(eng); p != nil {
					m.Picker = p
					return false
				}
			}
			if firstCmd == "/thinking" && len(fields) == 1 {
				m.Picker = buildThinkingPicker(eng.Cfg)
				return false
			}
			if firstCmd == "/context" && len(fields) == 1 {
				m.Picker = buildContextPicker(eng.Cfg)
				return false
			}
			if firstCmd == "/skills" && len(fields) == 1 {
				if p := buildSkillsPicker(eng); p != nil {
					m.Picker = p
					return false
				}
			}
			if (firstCmd == "/resume" || firstCmd == "/sessions") && len(fields) == 1 {
				if p := buildResumePicker(eng); p != nil {
					m.Picker = p
					return false
				}
			}
			if firstCmd == "/team" || firstCmd == "/colony" || firstCmd == "/ants" || firstCmd == "/swarm" {
				if len(fields) == 1 || (len(fields) == 2 && strings.EqualFold(fields[1], "hub")) {
					if p := buildColonyHubPicker(eng); p != nil {
						m.Picker = p
						return false
					}
				}
				if len(fields) >= 2 && !strings.EqualFold(fields[1], "board") && !strings.EqualFold(fields[1], "status") && !strings.EqualFold(fields[1], "clear") && !strings.EqualFold(fields[1], "apply") && !strings.EqualFold(fields[1], "steer") && !strings.EqualFold(fields[1], "retry") && !strings.EqualFold(fields[1], "hub") {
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
				i18n.T("快捷键速查：Ctrl+G 配置向导 · Shift+Tab/Ctrl+P 切换模式 · Alt+A 蚁群面板 · Alt+T 任务面板 · Alt+E 轨迹折叠 · Alt+P 切模型 · Ctrl+Y 复制回复 · Ctrl+R 搜历史 · Ctrl+S 搜对话 · Ctrl+Z 撤销 · Ctrl+←/→ 按词移动 · Esc×2 回溯 · Ctrl+F 展开/延迟工具 · Shift+Enter 换行 · Ctrl+V 粘贴文本/贴图 · Ctrl+O 工具输出 · Ctrl+T 思考 · Ctrl+X 外部编辑器 · Alt+M 鼠标选区 · Esc 中止 · Ctrl+C×2 退出"))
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
		if paths, ok := ExtractDroppedImagePaths(k.Text); ok {
			m.PendingImages = append(m.PendingImages, paths...)
			m.StatusNote = fmt.Sprintf(i18n.T("已自动挂载 %d 张拖拽/粘贴图片"), len(paths))
			return false
		}
		if paste := NormalizePasteText(k.Text); paste != "" {
			if folded, lines := m.Input.InsertLargePaste(paste); folded {
				m.StatusNote = fmt.Sprintf(i18n.T("已折叠粘贴长文本（%d 行，发送时自动展开）"), lines)
			}
		}
		refreshComp()
	case KeyBackspace:
		if m.Input.Len() == 0 && len(m.PendingImages) > 0 {
			removed := filepath.Base(m.PendingImages[len(m.PendingImages)-1])
			m.PendingImages = m.PendingImages[:len(m.PendingImages)-1]
			m.StatusNote = fmt.Sprintf(i18n.T("已移除图片：%s"), removed)
			return false
		}
		m.Input.Backspace()
		refreshComp()
	case KeyCtrlLeft:
		m.Input.MoveWordLeft()
		refreshComp()
	case KeyCtrlRight:
		m.Input.MoveWordRight()
		refreshComp()
	case KeyCtrlZ:
		if m.Input.Undo() {
			m.StatusNote = i18n.T("已撤销")
		}
		refreshComp()
	case KeyDelete:
		m.Input.Delete()
		refreshComp()
	case KeyLeft:
		m.Input.MoveLeft()
		refreshComp()
	case KeyRight:
		m.Input.MoveRight()
		refreshComp()
	case KeyHome, KeyCtrlA:
		m.Input.MoveLineHome()
	case KeyEnd, KeyCtrlE:
		if m.Input.MoveLineEnd() {
			// Moved cursor to end of current input line first.
		} else if m.ScrollOffset > 0 {
			m.ScrollOffset = 0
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

func pasteIntoPicker(m *Model, raw string) {
	if m == nil || m.Picker == nil {
		return
	}
	clean := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", " "), "\n", " "))
	clean = strings.ReplaceAll(clean, "\r", " ")
	if clean == "" {
		return
	}
	if m.Picker.Kind == "ask_user" {
		if pending := pendingAskFor(m); pending != nil {
			for _, r := range clean {
				if !pending.ui.TypeRune(r) {
					break
				}
			}
			m.Picker.Filter = pending.ui.Text()
		}
		return
	}
	if m.Picker.Kind == "model" || m.Picker.Kind == "skills" || m.Picker.Kind == "provider" || m.Picker.Kind == "agents" || m.Picker.Kind == "worktree" || m.Picker.Kind == "history" || m.Picker.Kind == "find" {
		m.Picker.Filter += clean
		filterModelPicker(m.Picker)
	}
}

func isInstantPickerCommand(cmd string) bool {
	switch strings.ToLower(cmd) {
	case "/thinking", "/skills", "/model", "/models", "/context",
		"/resume", "/tree", "/checkout", "/worktree",
		"/provider", "/tools", "/language", "/theme", "/statusline",
		"/agents", "/agent", "/checkpoints", "/tasks", "/todo":
		return true
	}
	return false
}

func toggleMouseCapture(m *Model) {
	m.MouseCapture = !m.MouseCapture
	configureMouseCapture(int(os.Stdin.Fd()), os.Stdout, m.MouseCapture)
	if m.MouseCapture {
		m.StatusNote = i18n.T("已开启鼠标滚轮捕获（Alt+M 可切回终端原生划选复制）")
	} else {
		m.StatusNote = i18n.T("已关闭鼠标捕获（可直接拖选复制文本，Alt+M 恢复滚轮）")
	}
}

func openExternalEditor(m *Model, initial string) (string, bool, error) {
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

	var resume func()
	if m != nil && m.suspendTerm != nil {
		resume = m.suspendTerm()
	}
	_, _ = os.Stdout.WriteString(exitScreenSequence)
	parts := strings.Fields(ed)
	args := append(parts[1:], tmpPath)
	cmd := exec.Command(parts[0], args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	runErr := cmd.Run()
	if resume != nil {
		resume()
	}
	if m != nil && !m.MouseCapture {
		_, _ = os.Stdout.WriteString("\x1b[?1049h\x1b[?2004h")
	} else {
		_, _ = os.Stdout.WriteString(enterScreenSequence)
	}
	configureMouseCapture(int(os.Stdin.Fd()), os.Stdout, m == nil || m.MouseCapture)
	if runErr != nil {
		return "", false, runErr
	}
	raw, err := os.ReadFile(tmpPath)
	if err != nil {
		return "", false, err
	}
	return strings.TrimRight(string(raw), "\r\n"), true, nil
}
