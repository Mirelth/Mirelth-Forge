package ternui

import (
	"fmt"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/stencil-hq/tern/sdk/go/tern"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

// refreshProgressResume loads the active workspace progress banner payload for
// a fresh interactive session.
func (a *chatApp) refreshProgressResume() {
	if a == nil || a.eng == nil {
		return
	}
	info, ok := a.eng.ProgressResumeInfo()
	a.mu.Lock()
	if ok {
		cp := info
		a.progressResume = &cp
	} else {
		a.progressResume = nil
	}
	a.mu.Unlock()
}

// progressBannerCard renders the top-of-view banner with 继续 / 归档 / 忽略
// actions for an unarchived workspace progress ledger.
func (a *chatApp) progressBannerCard() ui.Card {
	info := a.progressResume
	metaParts := []string{}
	if info.Goal != "" {
		goal := info.Goal
		if r := []rune(goal); len(r) > 60 {
			goal = string(r[:60]) + "…"
		}
		metaParts = append(metaParts, i18n.T("目标: ")+goal)
	}
	if info.TodoCount > 0 {
		metaParts = append(metaParts, i18n.T("清单 %d/%d", info.DoneCount, info.TodoCount))
	}
	meta := strings.Join(metaParts, " · ")
	return ui.Card{
		Common: ui.Common{Key: "progress-resume"},
		Head:   ui.T(i18n.T("检测到上次未归档的工作区进度账本")),
		Meta:   ui.T(meta),
		Children: ui.Nodes(
			ui.Text{
				Common: ui.Common{Key: "progress-resume-summary"},
				Text:   strings.TrimSpace(info.Summary),
				Wrap:   ui.WrapWord,
			},
			ui.Buttons{
				Common: ui.Common{Key: "progress-resume-actions"},
				Size:   ui.SizeSM,
				Children: ui.Nodes(
					ui.Button{
						Common:  ui.Common{Key: "progress-continue", OnClick: func(*tern.Action) { a.handleProgressBannerAction("continue") }},
						Text:    i18n.T("继续"),
						Variant: ui.ButtonPrimary,
						Size:    ui.SizeSM,
					},
					ui.Button{
						Common:  ui.Common{Key: "progress-archive", OnClick: func(*tern.Action) { a.handleProgressBannerAction("archive") }},
						Text:    i18n.T("归档"),
						Variant: ui.ButtonQuiet,
						Size:    ui.SizeSM,
					},
					ui.Button{
						Common:  ui.Common{Key: "progress-ignore", OnClick: func(*tern.Action) { a.handleProgressBannerAction("ignore") }},
						Text:    i18n.T("忽略"),
						Variant: ui.ButtonQuiet,
						Size:    ui.SizeSM,
					},
				),
			},
		),
	}
}

func (a *chatApp) handleProgressBannerAction(action string) {
	if a == nil || a.eng == nil {
		return
	}
	var notice string
	tone := ui.ToneInfo
	switch action {
	case "continue":
		a.eng.AcceptProgressResume()
		notice = i18n.T("已继续上次进度账本，下一条消息将附带轻量续接提示")
		tone = ui.ToneSuccess
	case "archive":
		archivePath, err := a.eng.ArchiveWorkspaceProgress()
		if err != nil {
			notice = i18n.T("归档进度账本失败: ") + err.Error()
			tone = ui.ToneError
		} else {
			notice = i18n.T("已归档并移除活跃进度账本: ") + archivePath
			tone = ui.ToneSuccess
		}
	case "ignore":
		a.eng.IgnoreProgressResume()
		notice = i18n.T("已忽略本次进度续接提示（账本文件保留）")
		tone = ui.ToneMuted
	default:
		return
	}
	a.mu.Lock()
	a.progressResume = nil
	if a.eng.Todos != nil {
		a.todos = a.eng.Todos.List()
	}
	a.mu.Unlock()
	a.setNotice(notice, tone)
	a.render()
}

// handleProgressCommand implements /progress [show|edit|done|archive].
func (a *chatApp) handleProgressCommand(arg string) {
	if a == nil || a.eng == nil {
		return
	}
	out, err := a.eng.HandleProgressSlash(a.ctx, arg)
	if err != nil {
		a.setNotice(i18n.T("进度账本操作失败: ")+err.Error(), ui.ToneError)
		a.render()
		return
	}
	sub := "show"
	if fields := strings.Fields(arg); len(fields) > 0 {
		sub = strings.ToLower(fields[0])
	}
	a.mu.Lock()
	if _, ok := a.eng.ProgressResumeInfo(); !ok {
		a.progressResume = nil
	}
	if a.eng.Todos != nil {
		a.todos = a.eng.Todos.List()
	}
	showInline := sub == "show" || sub == "status" || sub == "edit"
	if showInline && strings.TrimSpace(out) != "" {
		a.seq++
		a.messages = append(a.messages, chatMessage{
			key:  fmt.Sprintf("m%d", a.seq),
			text: out,
		})
	}
	a.mu.Unlock()
	if showInline {
		a.render()
		return
	}
	tone := ui.ToneSuccess
	if strings.Contains(out, i18n.T("没有活跃")) || strings.Contains(out, i18n.T("用法")) {
		tone = ui.ToneWarning
	}
	a.setNotice(out, tone)
	a.render()
}
