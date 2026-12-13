package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
)

// idleCheckInterval is how often the TUI looks for finished background tasks
// and due cron prompts while no turn is running.
const idleCheckInterval = 900 * time.Millisecond

type idleTickMsg struct{}

// CanStartIdleTurn reports whether the TUI is free to auto-start a turn from
// idle notifications. A running turn, an open modal/picker/setup, the startup
// splash, a prompt the user is still typing, or image attachments waiting to be
// sent all block the idle path so it never steals the user's pending input.
func (m *Model) CanStartIdleTurn() bool {
	if m == nil {
		return false
	}
	return !m.Streaming &&
		!m.IntroActive &&
		m.Modal == nil &&
		m.Picker == nil &&
		m.Setup == nil &&
		len(m.PendingImages) == 0 &&
		m.Input != nil && m.Input.Len() == 0
}

// CanWakeIdle reports whether idle notifications may be drained and turned into
// a turn. Plan mode never auto-starts turns: a consumed one-shot cron task could
// not act, so its notification stays queued for a later Build-mode turn.
func CanWakeIdle(m *Model, planMode bool) bool {
	return !planMode && m.CanStartIdleTurn()
}

// IdleNoticeSummary counts the notification sources inside a drained
// <background-task-completed>/<scheduled-task> block and returns a transcript
// title plus a one-line summary. ok is false when the block carries neither.
func IdleNoticeSummary(block string) (title, summary string, ok bool) {
	background := strings.Count(block, "<background-task-completed>")
	cron := strings.Count(block, "<scheduled-task>")
	if background == 0 && cron == 0 {
		return "", "", false
	}
	var parts []string
	if background > 0 {
		parts = append(parts, fmt.Sprintf(i18n.T("后台任务完成 %d 项"), background))
	}
	if cron > 0 {
		parts = append(parts, fmt.Sprintf(i18n.T("定时任务到期 %d 项"), cron))
	}
	return i18n.T("⏰ 空闲唤醒"), strings.Join(parts, " · "), true
}

// IdleTurnDecision is what the event loop does with one drained notification
// block: Start=false means nothing is pending or the UI is busy.
type IdleTurnDecision struct {
	Start   bool
	Block   string
	Title   string
	Summary string
}

// DecideIdleTurn folds the UI/Plan gate and the notification summary into one
// pure decision so the idle path is testable without a terminal.
func DecideIdleTurn(m *Model, planMode bool, block string) IdleTurnDecision {
	if !CanWakeIdle(m, planMode) || strings.TrimSpace(block) == "" {
		return IdleTurnDecision{}
	}
	title, summary, ok := IdleNoticeSummary(block)
	if !ok {
		title, summary = i18n.T("⏰ 空闲唤醒"), ""
	}
	return IdleTurnDecision{Start: true, Block: block, Title: title, Summary: summary}
}
