package tui

import (
	"fmt"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
)

// HitKind identifies an interactive screen hotspot registered during Render.
type HitKind int

const (
	HitToggleTurnTrace HitKind = iota + 1
	HitToggleThought
	HitToggleTool
	HitCopyText
	HitToggleTodoPanel
	HitPickerItem
	HitScrollToBottom
	HitCompletionItem
	HitApprovalChoice
	HitStatusMode
	HitStatusModel
	HitStatusThinking
	HitRetryTurn
	HitRemovePendingImage
	HitQueueEdit
	HitQueueClear
	HitQuickCompact
	HitStarterPrompt
)

// HitRegion represents a clickable 1-based screen region. ColStart == 0 means
// the entire row is clickable.
type HitRegion struct {
	Row      int
	ColStart int
	ColEnd   int
	Kind     HitKind
	EntryIdx int
	TurnID   int
	ItemIdx  int
	Text     string
	Label    string
}

// lineHotspot is a transcript-relative hotspot attached to a single rendered line.
type lineHotspot struct {
	ColStart int // 1-based relative to content column; 0 = full row
	ColEnd   int
	Kind     HitKind
	EntryIdx int
	TurnID   int
	ItemIdx  int
	Text     string
	Label    string
}

type transcriptLine struct {
	Text     string
	Hotspots []lineHotspot
}

func plainLines(lines []string) []transcriptLine {
	out := make([]transcriptLine, len(lines))
	for i, s := range lines {
		out[i] = transcriptLine{Text: s}
	}
	return out
}

func extractTexts(lines []transcriptLine) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = l.Text
	}
	return out
}

// HitTest resolves a 1-based (col, row) click coordinate to the most specific
// registered HitRegion. Column-bounded buttons (e.g. [复制]) take precedence
// over full-row toggle regions on the same row.
func (m *Model) HitTest(col, row int) (HitRegion, bool) {
	if m == nil || row <= 0 {
		return HitRegion{}, false
	}
	var fullRow *HitRegion
	for i := range m.HitRegions {
		r := &m.HitRegions[i]
		if r.Row != row {
			continue
		}
		if r.ColStart > 0 {
			if col >= r.ColStart && col <= r.ColEnd {
				return *r, true
			}
			continue
		}
		if fullRow == nil {
			fullRow = r
		}
	}
	if fullRow != nil {
		return *fullRow, true
	}
	return HitRegion{}, false
}

// CopyTextToClipboard writes arbitrary text (code block, reply, thought, bash
// card) to the system clipboard and records concise feedback in StatusNote.
func CopyTextToClipboard(m *Model, text, label string) {
	if text == "" {
		return
	}
	if err := writeClipboardText(text); err != nil {
		m.StatusNote = err.Error()
		return
	}
	lines := PasteLineCount(strings.ReplaceAll(text, "\r\n", "\n"))
	if strings.TrimSpace(label) == "" {
		label = i18n.T("内容")
	}
	m.StatusNote = fmt.Sprintf(i18n.T("✓ 已复制 %s（%d 行）"), label, lines)
}
