package tui

import (
	"fmt"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
)

const progressResumeKind = "progress_resume"

func buildProgressResumeBanner(info runtime.ProgressResumeInfo) *BannerCard {
	var bodyParts []string
	var metaParts []string
	if info.Goal != "" {
		goal := info.Goal
		if r := []rune(goal); len(r) > 60 {
			goal = string(r[:60]) + "…"
		}
		metaParts = append(metaParts, fmt.Sprintf(i18n.T("目标: %s"), goal))
	}
	if info.TodoCount > 0 {
		metaParts = append(metaParts, fmt.Sprintf(i18n.T("清单 %d/%d"), info.DoneCount, info.TodoCount))
	}
	if len(metaParts) > 0 {
		bodyParts = append(bodyParts, strings.Join(metaParts, " · "))
	}
	if s := strings.TrimSpace(info.Summary); s != "" {
		bodyParts = append(bodyParts, s)
	}
	return &BannerCard{
		Kind:  progressResumeKind,
		Title: i18n.T("检测到上次未归档的工作区进度账本"),
		Body:  strings.Join(bodyParts, "\n"),
		Hint:  i18n.T("空输入按 Enter 选择继续/归档/忽略 · Esc 忽略"),
	}
}

func buildProgressResumePicker(info runtime.ProgressResumeInfo) *PickerState {
	title := i18n.T("工作区进度账本续接")
	if info.Goal != "" {
		goal := info.Goal
		if r := []rune(goal); len(r) > 48 {
			goal = string(r[:48]) + "…"
		}
		title = fmt.Sprintf(i18n.T("工作区进度账本：%s"), goal)
	}
	return &PickerState{
		Kind:  progressResumeKind,
		Title: title,
		Hint:  i18n.T("↑/↓ 选择 · Enter 确认 · Esc 取消"),
		Items: []PickerItem{
			{
				ID:     "continue",
				Label:  i18n.T("继续上次进度"),
				Detail: i18n.T("下一条消息将附带轻量续接提示"),
			},
			{
				ID:     "archive",
				Label:  i18n.T("归档并移除活跃账本"),
				Detail: i18n.T("保存历史快照，避免干扰新任务"),
			},
			{
				ID:     "ignore",
				Label:  i18n.T("仅本次忽略"),
				Detail: i18n.T("隐藏横幅并保留账本文件"),
			},
		},
	}
}

func applyProgressResumeAction(eng *runtime.Engine, m *Model, action string) {
	if eng == nil || m == nil {
		return
	}
	switch action {
	case "continue":
		eng.AcceptProgressResume()
		m.StatusNote = i18n.T("已继续上次进度账本，下一条消息将附带轻量续接提示")
	case "archive":
		archivePath, err := eng.ArchiveWorkspaceProgress()
		if err != nil {
			m.StatusNote = i18n.T("归档进度账本失败: ") + err.Error()
		} else {
			m.StatusNote = i18n.T("已归档并移除活跃进度账本: ") + archivePath
		}
	case "ignore":
		eng.IgnoreProgressResume()
		m.StatusNote = i18n.T("已忽略本次进度续接提示（账本文件保留）")
	default:
		return
	}
	m.Banner = nil
	if eng.Todos != nil {
		m.Todos = eng.Todos.List()
	}
}
