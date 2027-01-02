package tui

import (
	"fmt"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"path/filepath"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	"time"
)

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// Render renders a complete synchronized full-screen terminal frame along with
// the 1-based cursor coordinates (row, col) in the prompt input box.
func Render(m *Model, meta HeaderMeta) (string, int, int) {
	w := m.Width
	h := m.Height
	if w < 20 {
		w = 20
	}
	if h < 12 {
		h = 12
	}

	m.HitRegions = m.HitRegions[:0]
	// 1. Bottom fixed area (optional modal/popup + optional live team panel + images + subtask + prompt + status bar)
	var bottomLines []string
	var pickerRows []pickerItemRow
	var compRows []pickerItemRow
	var approvalHS []lineHotspot
	var bottomHS []struct {
		rowOffset int
		hs        lineHotspot
	}
	pickerBase := -1
	compBase := -1
	approvalActionRow := -1
	todoRowOffset := -1
	maxInputRows := min(6, max(1, h/4))
	// Estimate lines needed for input + rules + footer + banners before sizing modals.
	fixedChrome := maxInputRows + 3 // top rule + bottom rule + footer
	if len(m.Todos) > 0 {
		fixedChrome++
	}
	if len(m.QueuedPrompts) > 0 {
		fixedChrome++
	}
	if len(m.PendingImages) > 0 {
		fixedChrome++
	}
	if m.Streaming {
		fixedChrome++
	}
	modalBudget := max(4, h-fixedChrome-2)

	if m.Modal != nil {
		var aLines []string
		aLines, approvalHS = renderApprovalBoxAnnotated(m, w, min(max(6, h/2), modalBudget))
		approvalActionRow = len(bottomLines) + len(aLines) - 1
		bottomLines = append(bottomLines, aLines...)
	} else if m.Setup != nil {
		sLines := renderSetupModal(m.Setup, w)
		if len(sLines) > modalBudget && modalBudget >= 4 {
			// Keep header + focused rows + footer visible on very short terminals.
			head := sLines[:1]
			tail := sLines[len(sLines)-1:]
			midBudget := max(1, modalBudget-2)
			mid := sLines[1 : len(sLines)-1]
			if len(mid) > midBudget {
				mid = mid[len(mid)-midBudget:]
			}
			sLines = append(append(head, mid...), tail...)
		}
		bottomLines = append(bottomLines, sLines...)
	} else if m.Picker != nil {
		pickerBase = len(bottomLines)
		var pLines []string
		pLines, pickerRows = renderPickerModalAnnotated(m.Picker, w)
		if len(pLines) > modalBudget && modalBudget >= 4 {
			pLines = append(pLines[:modalBudget-1], pLines[len(pLines)-1])
		}
		bottomLines = append(bottomLines, pLines...)
	} else if m.CompOpen && len(m.CompItems) > 0 {
		compBase = len(bottomLines)
		var cLines []string
		cLines, compRows = renderCompletionPopupAnnotated(m, w)
		if len(cLines) > modalBudget && modalBudget >= 3 {
			cLines = cLines[:modalBudget]
		}
		bottomLines = append(bottomLines, cLines...)
	} else if m.Team != nil && len(m.Team.Workers) > 0 && (m.Team.Status == team.StatusRunning || m.ShowTeamPanel) {
		tLines := renderTeamPanel(*m.Team, m.SpinnerIdx, w)
		if len(m.Team.Messages) > 0 {
			if drawer := RenderColonyDrawer(*m.Team, w); drawer != "" {
				if idx := strings.Index(drawer, "  Messages:"); idx >= 0 {
					tLines = append(tLines, strings.Split(drawer[idx:], "\n")...)
				}
			}
		}
		if len(tLines) > modalBudget && modalBudget >= 3 {
			tLines = tLines[:modalBudget]
		}
		bottomLines = append(bottomLines, tLines...)
	}
	if len(m.Todos) > 0 {
		todoRowOffset = len(bottomLines)
		bottomLines = append(bottomLines, renderTodoBar(m.Todos, w))
	}
	if meta.ContextPct >= 75 && !m.Streaming {
		cRow := len(bottomLines)
		cBtn := i18n.T("[一键压缩 /compact]")
		cPrefix := fmt.Sprintf(i18n.T(" \x1b[38;2;255;180;70m⚠ 上下文已用 %d%%\x1b[0m \x1b[90m·\x1b[0m "), meta.ContextPct)
		cs := DisplayWidth(StripANSI(cPrefix)) + 1
		ce := cs + DisplayWidth(cBtn) - 1
		bottomLines = append(bottomLines, TruncateVisual(cPrefix+"\x1b[38;2;120;175;255m"+cBtn+"\x1b[0m", w))
		bottomHS = append(bottomHS, struct {
			rowOffset int
			hs        lineHotspot
		}{rowOffset: cRow, hs: lineHotspot{ColStart: cs, ColEnd: ce, Kind: HitQuickCompact}})
	}
	if len(m.QueuedPrompts) > 0 {
		qRow := len(bottomLines)
		editBtn := i18n.T("[编辑]")
		clearBtn := i18n.T("[清空]")
		qLeft := fmt.Sprintf(i18n.T(" \x1b[38;2;255;180;70m⏳ 已排队 %d 条追问\x1b[0m \x1b[90m(%s)\x1b[0m "),
			len(m.QueuedPrompts), TruncateVisual(m.QueuedPrompts[0], max(12, w-46)))
		qLeftW := DisplayWidth(StripANSI(qLeft))
		editCS := qLeftW + 1
		editCE := editCS + DisplayWidth(editBtn) - 1
		clearCS := editCE + 2
		clearCE := clearCS + DisplayWidth(clearBtn) - 1
		qLine := qLeft + "\x1b[38;2;120;175;255m" + editBtn + "\x1b[0m \x1b[38;2;235;130;130m" + clearBtn + "\x1b[0m"
		if clearCE <= w {
			bottomHS = append(bottomHS,
				struct {
					rowOffset int
					hs        lineHotspot
				}{rowOffset: qRow, hs: lineHotspot{ColStart: editCS, ColEnd: editCE, Kind: HitQueueEdit}},
				struct {
					rowOffset int
					hs        lineHotspot
				}{rowOffset: qRow, hs: lineHotspot{ColStart: clearCS, ColEnd: clearCE, Kind: HitQueueClear}},
			)
		}
		bottomLines = append(bottomLines, TruncateVisual(qLine, w))
	}
	if len(m.PendingImages) > 0 {
		iRow := len(bottomLines)
		var ib strings.Builder
		prefix := fmt.Sprintf(i18n.T(" \x1b[35m🖼 待发送图片 (%d):\x1b[0m "), len(m.PendingImages))
		ib.WriteString(prefix)
		col := DisplayWidth(StripANSI(prefix)) + 1
		for idx, p := range m.PendingImages {
			if idx > 0 {
				ib.WriteString("  ")
				col += 2
			}
			name := filepath.Base(p)
			chip := name + " "
			ib.WriteString(chip)
			col += DisplayWidth(chip)
			xBtn := "[×]"
			xW := DisplayWidth(xBtn)
			if col+xW-1 <= w {
				bottomHS = append(bottomHS, struct {
					rowOffset int
					hs        lineHotspot
				}{rowOffset: iRow, hs: lineHotspot{ColStart: col, ColEnd: col + xW - 1, Kind: HitRemovePendingImage, ItemIdx: idx}})
			}
			ib.WriteString("\x1b[38;2;235;130;130m" + xBtn + "\x1b[0m")
			col += xW
		}
		bottomLines = append(bottomLines, TruncateVisual(ib.String(), w))
	}
	if m.Streaming {
		sp := spinnerFrames[m.SpinnerIdx%len(spinnerFrames)]
		if sub := RenderNestedSubtaskBar(m, sp, w); sub != "" {
			bottomLines = append(bottomLines, sub)
		}
	}

	modeColor := "\x1b[1;38;2;255;156;54m" // warm amber for build
	switch meta.Mode {
	case config.ModePlan:
		modeColor = "\x1b[1;38;2;64;214;178m" // mint cyan for plan
	case config.ModeAsk:
		modeColor = "\x1b[1;38;2;92;156;255m" // sky blue for ask
	case config.ModeAuto:
		modeColor = "\x1b[1;38;2;255;105;97m" // coral red-orange for auto
	}
	thinking := meta.ThinkingEffort
	if thinking == "" {
		thinking = config.ThinkingMedium
	}
	ctxLabel := config.FormatContextLength(meta.ContextLength)
	ctxUsage := ctxLabel
	if meta.ContextTokens > 0 {
		pctColor := "\x1b[38;2;140;148;164m"
		if meta.ContextPct >= 80 {
			pctColor = "\x1b[38;2;255;110;110m"
		} else if meta.ContextPct >= 60 {
			pctColor = "\x1b[38;2;255;180;70m"
		}
		ctxUsage = fmt.Sprintf("%s%s/%s (%d%%)\x1b[0m", pctColor, config.FormatContextLength(meta.ContextTokens), ctxLabel, meta.ContextPct)
	}
	costPart := ""
	if meta.CostUSD > 0 {
		costColor := "\x1b[38;2;140;210;160m"
		if meta.MaxCostUSD > 0 {
			pct := (meta.CostUSD / meta.MaxCostUSD) * 100
			if pct >= 100 {
				costColor = "\x1b[38;2;255;110;110m"
			} else if pct >= 80 {
				costColor = "\x1b[38;2;255;180;70m"
			}
			costPart = fmt.Sprintf(" \x1b[90m·\x1b[0m %s$%.4f/$%.2f (%.0f%%)\x1b[0m", costColor, meta.CostUSD, meta.MaxCostUSD, pct)
		} else {
			costPart = fmt.Sprintf(" \x1b[90m·\x1b[0m %s$%.4f\x1b[0m", costColor, meta.CostUSD)
		}
	}
	cachePart := ""
	if meta.HasCacheStats {
		cachePart = fmt.Sprintf(" \x1b[90m·\x1b[0m \x1b[38;2;140;148;164mcache %d%%\x1b[0m", meta.CacheHitPct)
	}
	safetyBadges := ""
	if meta.SensitiveRoute != "" {
		safetyBadges += fmt.Sprintf(" \x1b[1;38;2;64;214;178m[%s]\x1b[0m", meta.SensitiveRoute)
	}
	if meta.Tainted {
		safetyBadges += " \x1b[1;38;2;235;130;255m[TAINTED]\x1b[0m"
	}
	digestPart := ""
	if meta.PendingDigest > 0 {
		digestPart = fmt.Sprintf(" \x1b[90m·\x1b[0m \x1b[38;2;255;180;70mDigest(%d)\x1b[0m", meta.PendingDigest)
	}

	// Two-tier chrome: OMP-style embedded top divider carries mode/model/safety/thinking/ctx/cache/cost.
	// On narrow terminals, progressively shed thinking/cost/cache/digest before truncating mode/model/safety.
	rule := "\x1b[38;2;68;74;86m" + strings.Repeat("─", w) + "\x1b[0m"
	ruleLeft := fmt.Sprintf("\x1b[38;2;68;74;86m─\x1b[0m %s▸▸ %s\x1b[0m \x1b[90m·\x1b[0m \x1b[38;2;120;185;255m%s\x1b[0m%s ", modeColor, meta.Mode, meta.Model, safetyBadges)
	var ruleRight string
	if m.CompactStatus {
		ruleRight = fmt.Sprintf(" %s%s \x1b[38;2;68;74;86m─\x1b[0m", ctxUsage, digestPart)
	} else {
		tiers := []string{
			fmt.Sprintf(" \x1b[38;2;140;148;164m%s · %s%s%s%s \x1b[38;2;68;74;86m─\x1b[0m", thinking, ctxUsage, cachePart, costPart, digestPart),
			fmt.Sprintf(" \x1b[38;2;140;148;164m%s%s%s \x1b[38;2;68;74;86m─\x1b[0m", ctxUsage, cachePart, costPart),
			fmt.Sprintf(" \x1b[38;2;140;148;164m%s%s \x1b[38;2;68;74;86m─\x1b[0m", ctxUsage, digestPart),
			fmt.Sprintf(" %s \x1b[38;2;68;74;86m─\x1b[0m", ctxUsage),
		}
		lw := DisplayWidth(StripANSI(ruleLeft))
		ruleRight = tiers[len(tiers)-1]
		for _, cand := range tiers {
			if lw+DisplayWidth(StripANSI(cand))+2 <= w {
				ruleRight = cand
				break
			}
		}
	}
	topRuleIdx := len(bottomLines)
	bottomLines = append(bottomLines, joinRuleLeftRight(ruleLeft, ruleRight, w))

	// agy-inspired clean prompt area: supports multiline input (up to 6 visible lines)
	promptPrefix := "> "
	promptPrefixStyled := "\x1b[1;38;2;92;156;255m> \x1b[0m"
	contPrefixStyled := "\x1b[90m· \x1b[0m"
	prefixW := DisplayWidth(promptPrefix)
	availInputW := max(8, w-prefixW-1)
	rawLines := m.Input.Lines()
	curLine, curCol := m.Input.CursorLineCol()
	startLine := 0
	if len(rawLines) > maxInputRows {
		if curLine >= maxInputRows {
			startLine = curLine - maxInputRows + 1
		}
		if startLine+maxInputRows > len(rawLines) {
			startLine = len(rawLines) - maxInputRows
		}
	}
	endLine := min(len(rawLines), startLine+maxInputRows)
	cursorRelCol := 0
	cursorLineOffsetFromEnd := 0

	if m.Input.Len() == 0 && m.Streaming && m.Setup == nil && m.Modal == nil {
		placeholder := i18n.T("推理中… 直接输入按 Enter 实时纠偏（运行中命令将被中断）· /queue 排队 · Esc 中止本轮")
		inputLine := promptPrefixStyled + "\x1b[38;2;104;112;128m" + TruncateVisual(placeholder, availInputW) + "\x1b[0m"
		bottomLines = append(bottomLines, TruncateVisual(inputLine, w))
		cursorLineOffsetFromEnd = 0
	} else if m.Input.Len() == 0 && !m.Streaming && m.Setup == nil && m.Modal == nil {
		placeholder := fmt.Sprintf(i18n.T("%s 模式：输入问题、@文件 或 /setup 配置环境（Shift+Tab 切换 · Shift+Enter 换行 · Ctrl+V 贴图）"), strings.ToUpper(string(meta.Mode)))
		switch meta.Mode {
		case config.ModePlan:
			placeholder = i18n.T("PLAN 只读规划模式：分析与制定方案，拦截写入（Shift+Tab 切换）")
		case config.ModeAsk:
			placeholder = i18n.T("ASK 纯问答只读模式：仅解答与检索，拦截写入（Shift+Tab 切换）")
		case config.ModeAuto:
			placeholder = i18n.T("AUTO 全自动模式：自动放行写入与命令，保留快照（Shift+Tab 切换）")
		}
		inputLine := promptPrefixStyled + "\x1b[38;2;104;112;128m" + TruncateVisual(placeholder, availInputW) + "\x1b[0m"
		bottomLines = append(bottomLines, TruncateVisual(inputLine, w))
		cursorLineOffsetFromEnd = 0
	} else {
		for li := startLine; li < endLine; li++ {
			pfx := contPrefixStyled
			if li == 0 {
				pfx = promptPrefixStyled
			}
			cInLine := 0
			if li == curLine {
				cInLine = curCol
			}
			visLine, relCol := sliceVisibleInput(rawLines[li], cInLine, availInputW)
			if li == curLine {
				cursorRelCol = relCol
				cursorLineOffsetFromEnd = (endLine - 1) - li
			}
			bottomLines = append(bottomLines, TruncateVisual(pfx+visLine, w))
		}
	}
	inputRowIdxFromBottom := 2 + cursorLineOffsetFromEnd // bottom rule + footer line are below inputLines
	bottomLines = append(bottomLines, rule)

	// Bottom status bar (left shortcuts / streaming spinner; right mode · model · thinking · ctx)
	leftStatus := i18n.T(" \x1b[38;2;120;128;145m? 快捷键 · /setup · Tab 补全\x1b[0m")
	if m.StatusNote != "" {
		leftStatus = fmt.Sprintf(" \x1b[38;2;92;156;255m%s\x1b[0m", m.StatusNote)
	}
	if m.Streaming {
		sp := spinnerFrames[m.SpinnerIdx%len(spinnerFrames)]
		leftStatus = RenderLiveStatusLeft(m, sp)
	} else if m.Setup != nil {
		leftStatus = i18n.T(" \x1b[38;2;255;162;54m配置向导中\x1b[0m \x1b[90m(↑/↓ 选择 · ←/→ 切换 · Enter 保存 · Esc 取消)\x1b[0m")
	}

	// The status bar always states the isolation level actually in effect, so a
	// degraded host (jobobject-only / unsupported) is never shown as sandboxed.
	sandboxBadge := security.SandboxStatusLabel()
	mouseCue := ""
	if meta.MouseOff {
		mouseCue = "\x1b[38;2;255;180;70m[MOUSE:OFF]\x1b[0m \x1b[90m·\x1b[0m "
	} else if w >= 72 {
		mouseCue = "\x1b[90mAlt+M 划选 · \x1b[0m"
	}
	rightStatus := fmt.Sprintf("%s\x1b[38;2;140;148;164msb:%s\x1b[0m ", mouseCue, sandboxBadge)

	footer := joinLeftRight(leftStatus, rightStatus, w)
	bottomLines = append(bottomLines, footer)

	// Narrow terminals degrade by truncation instead of overflowing the screen.
	for i := range bottomLines {
		bottomLines[i] = TruncateVisual(bottomLines[i], w)
	}

	// 2. Main transcript viewport (starts with Hero Logo Banner like agy!)
	bodyHeight := max(1, h-len(bottomLines))
	contentW := max(20, w-2)
	if w >= 40 && m.lastBodyTotal > bodyHeight {
		contentW = max(20, w-3)
	}
	bodyLines, pendingScrollRow := buildTranscriptLines(m, meta, contentW)

	total := len(bodyLines)
	if m.PendingScrollEntryIdx >= 0 {
		if pendingScrollRow >= 0 {
			targetEnd := pendingScrollRow + bodyHeight/2
			if targetEnd > total {
				targetEnd = total
			}
			m.ScrollOffset = max(0, total-targetEnd)
		}
		m.PendingScrollEntryIdx = -1
	} else if m.ScrollOffset > 0 && m.lastBodyTotal > 0 {
		if total > m.lastBodyTotal {
			m.ScrollOffset += total - m.lastBodyTotal
		} else if total < m.lastBodyTotal {
			m.ScrollOffset = max(0, m.ScrollOffset-(m.lastBodyTotal-total))
		}
	}
	m.lastBodyTotal = total

	maxScroll := max(0, total-bodyHeight)
	if m.ScrollOffset > maxScroll {
		m.ScrollOffset = maxScroll
	}
	end := total - m.ScrollOffset
	if end < 0 {
		end = 0
	}
	start := max(0, end-bodyHeight)
	showSB := total > bodyHeight && w >= 40
	lineBudget := w - 1
	if showSB {
		lineBudget = w - 2
	}
	thumbH := 1
	thumbTop := 0
	if showSB && total > 0 {
		thumbH = max(1, (bodyHeight*bodyHeight)/total)
		if maxScroll > 0 {
			thumbTop = (start * (bodyHeight - thumbH)) / maxScroll
		}
	}

	visible := make([]string, 0, bodyHeight)
	for rIdx, l := range bodyLines[start:end] {
		txt := l.Text
		if m.SearchQuery != "" {
			txt = HighlightSearchTerm(txt, m.SearchQuery)
		}
		vis := " " + TruncateVisual(txt, lineBudget)
		if showSB {
			pad := max(0, w-1-DisplayWidth(StripANSI(vis)))
			track := "\x1b[38;2;56;62;74m│\x1b[0m"
			if rIdx >= thumbTop && rIdx < thumbTop+thumbH {
				track = "\x1b[38;2;120;132;152m┃\x1b[0m"
			}
			vis = vis + strings.Repeat(" ", pad) + track
		}
		visible = append(visible, vis)
		row := rIdx + 1
		if m.ScrollOffset > 0 && row == len(bodyLines[start:end]) {
			continue
		}
		for _, hs := range l.Hotspots {
			cs, ce := hs.ColStart, hs.ColEnd
			if cs > 0 {
				cs++
				ce++
				if cs > w {
					continue
				}
				if ce > w {
					ce = w
				}
			}
			m.HitRegions = append(m.HitRegions, HitRegion{
				Row:      row,
				ColStart: cs,
				ColEnd:   ce,
				Kind:     hs.Kind,
				EntryIdx: hs.EntryIdx,
				TurnID:   hs.TurnID,
				ItemIdx:  hs.ItemIdx,
				Text:     hs.Text,
				Label:    hs.Label,
			})
		}
	}
	if m.ScrollOffset > 0 && len(visible) > 0 {
		ind := fmt.Sprintf(i18n.T("\x1b[43;30m ↓ 还有 %d 行（点击 / End / PgDn 回到最新） \x1b[0m"), m.ScrollOffset)
		vis := " " + TruncateVisual(ind, lineBudget)
		if showSB {
			pad := max(0, w-1-DisplayWidth(StripANSI(vis)))
			vis = vis + strings.Repeat(" ", pad) + "\x1b[38;2;56;62;74m│\x1b[0m"
		}
		visible[len(visible)-1] = vis
		m.HitRegions = append(m.HitRegions, HitRegion{
			Row:  len(visible),
			Kind: HitScrollToBottom,
		})
	}
	for len(visible) < bodyHeight {
		rowIdx := len(visible)
		if showSB {
			track := "\x1b[38;2;56;62;74m│\x1b[0m"
			if rowIdx >= thumbTop && rowIdx < thumbTop+thumbH {
				track = "\x1b[38;2;120;132;152m┃\x1b[0m"
			}
			visible = append(visible, strings.Repeat(" ", max(0, w-1))+track)
		} else {
			visible = append(visible, "")
		}
	}

	bottomStartRow := len(visible) + 1
	if approvalActionRow >= 0 {
		for _, hs := range approvalHS {
			m.HitRegions = append(m.HitRegions, HitRegion{
				Row:      bottomStartRow + approvalActionRow,
				ColStart: hs.ColStart,
				ColEnd:   hs.ColEnd,
				Kind:     hs.Kind,
				Text:     hs.Text,
			})
		}
	}
	if compBase >= 0 {
		for _, cr := range compRows {
			m.HitRegions = append(m.HitRegions, HitRegion{
				Row:     bottomStartRow + compBase + cr.rowOffset,
				Kind:    HitCompletionItem,
				ItemIdx: cr.itemIdx,
			})
		}
	}
	if pickerBase >= 0 {
		for _, pr := range pickerRows {
			m.HitRegions = append(m.HitRegions, HitRegion{
				Row:     bottomStartRow + pickerBase + pr.rowOffset,
				Kind:    HitPickerItem,
				ItemIdx: pr.itemIdx,
			})
		}
	}
	if todoRowOffset >= 0 {
		m.HitRegions = append(m.HitRegions, HitRegion{
			Row:  bottomStartRow + todoRowOffset,
			Kind: HitToggleTodoPanel,
		})
	}
	for _, bhs := range bottomHS {
		m.HitRegions = append(m.HitRegions, HitRegion{
			Row:      bottomStartRow + bhs.rowOffset,
			ColStart: bhs.hs.ColStart,
			ColEnd:   bhs.hs.ColEnd,
			Kind:     bhs.hs.Kind,
			ItemIdx:  bhs.hs.ItemIdx,
		})
	}
	// Clickable top-rule badges (mode / model / thinking)
	topRuleRow := bottomStartRow + topRuleIdx
	plainTopRule := StripANSI(bottomLines[topRuleIdx])
	addRuleBadge := func(tok string, kind HitKind) {
		if tok == "" {
			return
		}
		if idx := strings.LastIndex(plainTopRule, tok); idx >= 0 {
			cs := DisplayWidth(plainTopRule[:idx]) + 1
			ce := cs + DisplayWidth(tok) - 1
			m.HitRegions = append(m.HitRegions, HitRegion{
				Row:      topRuleRow,
				ColStart: cs,
				ColEnd:   ce,
				Kind:     kind,
			})
		}
	}
	addRuleBadge(string(meta.Mode), HitStatusMode)
	addRuleBadge(meta.Model, HitStatusModel)
	if !m.CompactStatus {
		addRuleBadge(string(thinking), HitStatusThinking)
	}

	// 3. Assemble full frame
	var allLines []string
	allLines = append(allLines, visible...)
	allLines = append(allLines, bottomLines...)

	if len(allLines) > h {
		allLines = allLines[:h]
	}

	var frame strings.Builder
	frame.WriteString("\x1b[?2026h\x1b[H")
	for i, line := range allLines {
		frame.WriteString(line)
		frame.WriteString("\x1b[K")
		if i < len(allLines)-1 {
			frame.WriteString("\r\n")
		}
	}
	cursorRow := len(allLines) - inputRowIdxFromBottom
	cursorCol := prefixW + cursorRelCol + 1
	if cursorCol > w {
		cursorCol = w
	}
	if cursorRow < 1 {
		cursorRow = 1
	}
	if m.Setup != nil || m.Modal != nil || m.Picker != nil || m.IntroActive {
		// Hide text cursor while modal/wizard/intro splash is active
		frame.WriteString("\x1b[?25l\x1b[?2026l")
	} else {
		frame.WriteString(fmt.Sprintf("\x1b[%d;%dH\x1b[?25h\x1b[?2026l", cursorRow, cursorCol))
	}
	return frame.String(), cursorRow, cursorCol
}

func joinRuleLeftRight(left, right string, width int) string {
	lw := DisplayWidth(StripANSI(left))
	rw := DisplayWidth(StripANSI(right))
	if lw+rw+2 <= width {
		return left + "\x1b[38;2;68;74;86m" + strings.Repeat("─", width-lw-rw) + "\x1b[0m" + right
	}
	if width > rw+6 {
		availLeft := width - rw - 1
		tLeft := left
		if lw > availLeft {
			tLeft = TruncateVisual(left, max(1, availLeft-1)) + "\x1b[90m…\x1b[0m"
		}
		pad := max(1, width-DisplayWidth(StripANSI(tLeft))-rw)
		return tLeft + strings.Repeat(" ", pad) + right
	}
	return TruncateVisual(left, width)
}

func joinLeftRight(left, right string, width int) string {
	lw := DisplayWidth(StripANSI(left))
	rw := DisplayWidth(StripANSI(right))
	if lw+rw+1 >= width {
		// Preserve right status badge when terminal is narrow
		availLeft := max(0, width-rw-1)
		if availLeft == 0 {
			return TruncateVisual(right, width)
		}
		tLeft := ""
		if strings.Contains(left, " · ") {
			hasReset := strings.HasSuffix(left, "\x1b[0m")
			parts := strings.Split(left, " · ")
			for k := len(parts) - 1; k >= 1; k-- {
				cand := strings.Join(parts[:k], " · ")
				if hasReset && !strings.HasSuffix(cand, "\x1b[0m") {
					cand += "\x1b[0m"
				}
				if DisplayWidth(StripANSI(cand)) <= availLeft {
					tLeft = cand
					break
				}
			}
		}
		if tLeft == "" {
			if availLeft >= 2 && lw > availLeft {
				hasReset := strings.HasSuffix(left, "\x1b[0m")
				tLeft = TruncateVisual(left, availLeft-1) + "…"
				if hasReset && !strings.HasSuffix(tLeft, "\x1b[0m") {
					tLeft += "\x1b[0m"
				}
			} else {
				tLeft = TruncateVisual(left, availLeft)
			}
		}
		pad := max(1, width-DisplayWidth(StripANSI(tLeft))-rw)
		return tLeft + strings.Repeat(" ", pad) + right
	}
	return left + strings.Repeat(" ", width-lw-rw) + right
}

func buildTranscriptLines(m *Model, meta HeaderMeta, contentW int) ([]transcriptLine, int) {
	var lines []transcriptLine
	pendingScrollRow := -1
	addText := func(s string) {
		lines = append(lines, transcriptLine{Text: s})
	}

	// Top hero banner (TrueColor pixel logo + metadata, animated on startup)
	addText("")
	lines = append(lines, plainLines(renderHeroBanner(meta, contentW, m.IntroFrame, m.IntroActive))...)
	addText("")

	// Optional agy-style left-accented announcement / onboarding tip card
	if m.Banner != nil && !m.IntroActive {
		accent := "\x1b[38;2;255;140;46m┃\x1b[0m "
		addText(accent + "\x1b[1;37m" + m.Banner.Title + "\x1b[0m")
		for _, bl := range WrapText(m.Banner.Body, max(20, contentW-4)) {
			addText(accent + "\x1b[38;2;205;212;224m" + bl + "\x1b[0m")
		}
		if m.Banner.Hint != "" {
			addText(accent + "\x1b[90m" + m.Banner.Hint + "\x1b[0m")
		}
		addText("")
	} else if len(m.Entries) == 0 && !m.Streaming && !m.IntroActive && contentW >= 36 {
		addText("\x1b[90m  " + i18n.T("快速开始（点击填入输入框）：") + "\x1b[0m")
		starters := []string{
			i18n.T("帮我分析这个项目的目录结构和核心入口"),
			i18n.T("检查当前 Git 改动并做一次代码审查"),
			i18n.T("运行测试并定位失败原因"),
		}
		for _, st := range starters {
			lines = append(lines, transcriptLine{
				Text: "  \x1b[38;2;92;156;255m▸\x1b[0m \x1b[38;2;185;193;208m" + st + "\x1b[0m",
				Hotspots: []lineHotspot{{
					Kind: HitStarterPrompt,
					Text: st,
				}},
			})
		}
		addText("")
	}

	sp := spinnerFrames[m.SpinnerIdx%len(spinnerFrames)]
	liveSummaryPlaced := false
	emitLiveSummary := func() {
		if liveSummaryPlaced || !m.Streaming {
			return
		}
		if sum := RenderLiveTurnSummaryLine(m, sp, contentW); sum != "" {
			addText(sum)
			liveSummaryPlaced = true
		}
	}

	for idx := range m.Entries {
		if idx == m.PendingScrollEntryIdx {
			pendingScrollRow = len(lines)
		}
		e := &m.Entries[idx]
		isActiveTurnEntry := m.Streaming && e.TurnID > 0 && e.TurnID == m.CurrentTurnID
		turnCollapsed := m.IsTurnTraceCollapsed(e.TurnID)
		if turnCollapsed && (e.Role == RoleTool || e.Role == RoleThought) && e.TurnID > 0 && !isActiveTurnEntry {
			continue
		}
		if isActiveTurnEntry && (e.Role == RoleTool || e.Role == RoleThought) {
			emitLiveSummary()
		}
		thoughtExp := m.IsThoughtExpanded(e)
		toolExp := m.IsToolExpanded(e)
		isLiveTool := e.Role == RoleTool && e.Live
		if !isLiveTool && e.cachedTLines != nil && e.cachedW == contentW &&
			e.cachedThoughts == m.ShowThoughts && e.cachedToolOut == m.ShowToolOutput &&
			e.cachedTraces == m.CollapseTraces && e.cachedTurnCollapsed == turnCollapsed &&
			e.cachedThoughtExp == thoughtExp && e.cachedToolExp == toolExp {
			lines = append(lines, e.cachedTLines...)
			continue
		}
		var entryLines []transcriptLine
		switch e.Role {
		case RoleTurnSummary:
			if line := RenderTurnSummaryLine(e.Stats, turnCollapsed, contentW); line != "" {
				entryLines = append(entryLines, transcriptLine{
					Text: line,
					Hotspots: []lineHotspot{{
						Kind:   HitToggleTurnTrace,
						TurnID: e.TurnID,
					}},
				})
			}
		case RoleUser:
			entryLines = append(entryLines, transcriptLine{Text: ""})
			for i, l := range WrapText(e.Body, max(10, contentW-4)) {
				if i == 0 {
					entryLines = append(entryLines, transcriptLine{Text: "\x1b[1;38;2;92;156;255m> \x1b[0m\x1b[1;38;2;120;175;255m" + l + "\x1b[0m"})
				} else {
					entryLines = append(entryLines, transcriptLine{Text: "  \x1b[1;38;2;120;175;255m" + l + "\x1b[0m"})
				}
			}
		case RoleThought:
			if strings.TrimSpace(e.Body) == "" {
				e.cachedTLines = nil
				continue
			}
			rawLines := strings.Split(strings.TrimRight(e.Body, "\n"), "\n")
			if !thoughtExp {
				entryLines = append(entryLines, transcriptLine{
					Text: fmt.Sprintf(i18n.T("\x1b[90m  └ ▸ 思考过程（%d 行，点击或按 Ctrl+T 展开）\x1b[0m"), len(rawLines)),
					Hotspots: []lineHotspot{{
						Kind:     HitToggleThought,
						EntryIdx: idx,
					}},
				})
			} else {
				hdr := i18n.T("\x1b[90m  └ ▾ 思考过程：\x1b[0m")
				hs := []lineHotspot{{Kind: HitToggleThought, EntryIdx: idx}}
				if contentW >= 28 {
					btn := i18n.T("[复制]")
					btnW := DisplayWidth(btn)
					gap := "  "
					cs := DisplayWidth(StripANSI(hdr)) + len(gap) + 1
					ce := cs + btnW - 1
					if ce <= contentW {
						hdr += gap + "\x1b[38;2;120;175;255m" + btn + "\x1b[0m"
						hs = append(hs, lineHotspot{
							ColStart: cs,
							ColEnd:   ce,
							Kind:     HitCopyText,
							Text:     e.Body,
							Label:    i18n.T("思考过程"),
						})
					}
				}
				entryLines = append(entryLines, transcriptLine{Text: TruncateVisual(hdr, contentW), Hotspots: hs})
				for _, l := range WrapText(e.Body, max(10, contentW-6)) {
					entryLines = append(entryLines, transcriptLine{Text: "\x1b[90m    │ " + l + "\x1b[0m"})
				}
			}
		case RoleTool:
			entryLines = append(entryLines, renderToolEntryAnnotated(idx, *e, contentW, toolExp, meta.Cwd, !m.Mono)...)
		case RoleAssistant:
			entryLines = append(entryLines, RenderMarkdownAnnotated(e.Body, contentW)...)
			if footer, ok := RenderTurnStatsFooterAnnotated(e.Stats, e.Body, contentW); ok {
				entryLines = append(entryLines, footer)
			}
		case RoleNotice, RoleSystem:
			for i, l := range WrapText(e.Body, max(16, contentW-4)) {
				prefix := "  "
				if i == 0 {
					prefix = "\x1b[90m  └ \x1b[0m"
				}
				entryLines = append(entryLines, transcriptLine{Text: prefix + "\x1b[38;2;165;173;188m" + l + "\x1b[0m"})
			}
		case RoleError:
			errLines := WrapText("\x1b[31m  ✗ "+e.Body+"\x1b[0m", contentW)
			placedRetry := false
			for i, l := range errLines {
				if i == len(errLines)-1 && e.Retryable && contentW >= 24 {
					btn := i18n.T("[重试]")
					btnW := DisplayWidth(btn)
					lw := DisplayWidth(StripANSI(l))
					if lw+1+btnW <= contentW {
						cs := lw + 2
						ce := cs + btnW - 1
						entryLines = append(entryLines, transcriptLine{
							Text: l + " \x1b[38;2;120;175;255m" + btn + "\x1b[0m",
							Hotspots: []lineHotspot{{
								ColStart: cs,
								ColEnd:   ce,
								Kind:     HitRetryTurn,
							}},
						})
						placedRetry = true
						continue
					}
				}
				entryLines = append(entryLines, transcriptLine{Text: l})
			}
			if e.Retryable && !placedRetry {
				btn := i18n.T("[重试]")
				btnW := DisplayWidth(btn)
				entryLines = append(entryLines, transcriptLine{
					Text: "    \x1b[38;2;120;175;255m" + btn + "\x1b[0m",
					Hotspots: []lineHotspot{{
						ColStart: 5,
						ColEnd:   4 + btnW,
						Kind:     HitRetryTurn,
					}},
				})
			}
		}
		e.cachedTLines = entryLines
		e.cachedW = contentW
		e.cachedThoughts = m.ShowThoughts
		e.cachedToolOut = m.ShowToolOutput
		e.cachedTraces = m.CollapseTraces
		e.cachedTurnCollapsed = turnCollapsed
		e.cachedThoughtExp = thoughtExp
		e.cachedToolExp = toolExp
		lines = append(lines, entryLines...)
	}

	if m.Streaming {
		if m.StreamThought != "" {
			emitLiveSummary()
			tLines := strings.Split(strings.TrimRight(m.StreamThought, "\n"), "\n")
			if !m.ShowThoughts {
				lines = append(lines, transcriptLine{
					Text: fmt.Sprintf(i18n.T("\x1b[90m  └ ▸ 正在思考（%d 行，Ctrl+T 展开）\x1b[0m"), len(tLines)),
					Hotspots: []lineHotspot{{
						ColStart: 1,
						ColEnd:   max(1, contentW),
						Kind:     HitToggleThought,
						EntryIdx: -1,
					}},
				})
			} else {
				for _, l := range WrapText(m.StreamThought, max(10, contentW-6)) {
					addText("\x1b[90m    │ " + l + "\x1b[0m")
				}
			}
		}
		if m.StreamAnswer != "" {
			needRender := m.streamAnsCacheLen != len(m.StreamAnswer) || m.streamAnsCacheW != contentW || len(m.streamAnsCacheLines) == 0
			// Throttle full markdown re-parses during streaming: reuse the last
			// rendered lines for up to 50ms while the answer only grows, so a
			// long stream stays O(N) instead of re-parsing on every delta.
			if needRender && len(m.streamAnsCacheLines) > 0 && m.streamAnsCacheW == contentW &&
				len(m.StreamAnswer) > m.streamAnsCacheLen && time.Since(m.streamAnsCacheAt) < 50*time.Millisecond {
				needRender = false
			}
			if needRender {
				rendered := RenderMarkdownAnnotated(m.StreamAnswer, contentW)
				m.streamAnsCacheLines = make([]string, len(rendered))
				for i, rl := range rendered {
					m.streamAnsCacheLines[i] = rl.Text
				}
				m.streamAnsCacheLen = len(m.StreamAnswer)
				m.streamAnsCacheW = contentW
				m.streamAnsCacheAt = time.Now()
				lines = append(lines, rendered...)
			} else {
				for _, cached := range m.streamAnsCacheLines {
					addText(cached)
				}
			}
		} else {
			addText(" " + RenderLiveStatusLeft(m, sp))
		}
	}
	return lines, pendingScrollRow
}

func isBashTool(title string) bool {
	low := strings.ToLower(strings.TrimSpace(title))
	return low == "bash" || low == "shell" || low == "run_command" || strings.HasPrefix(low, "! ")
}

func toolCommandText(e Entry) string {
	if c := strings.TrimSpace(e.Command); c != "" {
		return c
	}
	if strings.HasPrefix(strings.TrimSpace(e.Title), "! ") {
		return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(e.Title), "! "))
	}
	return ""
}

// renderToolEntryAnnotated renders one tool call with optional rounded Bash
// command card, per-call duration, diff/line summary, OSC 8 file links, and click-to-fold hotspots.
func renderToolEntryAnnotated(entryIdx int, e Entry, contentW int, expanded bool, cwd string, linkFiles bool) []transcriptLine {
	title := strings.TrimSpace(e.Title)
	if title == "" {
		title = i18n.T("工具")
	}
	raw := splitOutputLines(e.Body)
	lineCount := len(raw)
	foldable := lineCount > toolFoldThreshold
	isDiff := LooksLikeDiff(e.Body)

	metaTail := ""
	if !e.Live && e.Duration > 0 {
		metaTail += fmt.Sprintf(" \x1b[90m· %s\x1b[0m", FormatDuration(e.Duration))
	}
	if summary := ToolOutputSummary(e.Body); summary != "" {
		metaTail += " \x1b[90m· " + summary + "\x1b[0m"
	}
	if e.Live {
		liveLabel := fmt.Sprintf(i18n.T(" \x1b[38;2;255;162;54m⟳ 实时输出 %d 行\x1b[0m"), lineCount)
		if metaTail != "" {
			liveLabel = " \x1b[90m·\x1b[0m" + liveLabel
		}
		if !e.StartedAt.IsZero() {
			if td := time.Since(e.StartedAt); td >= time.Second {
				liveLabel += fmt.Sprintf(" \x1b[38;2;255;180;70m(%s)\x1b[0m", FormatDuration(td))
			}
		}
		metaTail += liveLabel
	} else {
		if e.Incomplete {
			metaTail += i18n.T(" \x1b[90m· 无结果（已中止）\x1b[0m")
		}
		switch {
		case foldable && !expanded:
			metaTail += i18n.T(" \x1b[90m· 已折叠\x1b[0m \x1b[38;2;255;180;70mCtrl+O 展开\x1b[0m")
		case foldable && expanded:
			metaTail += i18n.T(" \x1b[90m· 已展开 Ctrl+O 收起\x1b[0m")
		}
	}

	foldMarker := func(s string) []lineHotspot {
		if !foldable {
			return nil
		}
		plain := StripANSI(s)
		if strings.Contains(plain, "⋯ ") && strings.Contains(plain, "Ctrl+O") {
			return []lineHotspot{{Kind: HitToggleTool, EntryIdx: entryIdx}}
		}
		return nil
	}

	if isBashTool(title) {
		if cmd := toolCommandText(e); cmd != "" && contentW >= 40 {
			copyPayload := "$ " + cmd
			if e.Body != "" {
				copyPayload += "\n" + e.Body
			}
			leftHeader := "  \x1b[38;2;64;214;178m╭─ ⚙ " + title + "\x1b[0m" + metaTail
			leftW := DisplayWidth(StripANSI(leftHeader))
			btn := i18n.T("[复制]")
			btnW := DisplayWidth(btn)
			var hdrHS []lineHotspot
			if foldable {
				hdrHS = append(hdrHS, lineHotspot{Kind: HitToggleTool, EntryIdx: entryIdx})
			}
			var topText string
			if leftW+btnW+4 <= contentW {
				dashCount := max(1, contentW-leftW-btnW-3)
				colStart := leftW + dashCount + 3
				colEnd := colStart + btnW - 1
				topText = leftHeader + " \x1b[90m" + strings.Repeat("─", dashCount) + " \x1b[38;2;120;175;255m" + btn + "\x1b[0m"
				hdrHS = append(hdrHS, lineHotspot{
					ColStart: colStart,
					ColEnd:   colEnd,
					Kind:     HitCopyText,
					Text:     copyPayload,
					Label:    title,
				})
			} else {
				topText = TruncateVisual(leftHeader, contentW)
			}
			out := []transcriptLine{{Text: topText, Hotspots: hdrHS}}
			cmdStyled := HighlightCodeLine(cmd, "sh")
			cmdWrap := WrapText(cmdStyled, max(10, contentW-6))
			for ci, cl := range cmdWrap {
				pfx := "  \x1b[90m│ \x1b[0m\x1b[38;2;64;214;178m$\x1b[0m "
				if ci > 0 {
					pfx = "  \x1b[90m│   \x1b[0m"
				}
				out = append(out, transcriptLine{Text: pfx + cl})
			}
			if lineCount > 0 {
				gutter := "  \x1b[90m│ \x1b[0m"
				bodyW := max(8, contentW-4)
				var bodyLines []string
				if isDiff {
					bodyLines = RenderDiffView(e.Body, bodyW, expanded)
				} else {
					styled := make([]string, len(raw))
					for i, l := range raw {
						styled[i] = "\x1b[38;2;150;158;172m" + l + "\x1b[0m"
					}
					bodyLines = foldStyledLines(styled, bodyW, expanded)
				}
				for _, l := range bodyLines {
					out = append(out, transcriptLine{Text: gutter + l, Hotspots: foldMarker(l)})
				}
			}
			out = append(out, transcriptLine{Text: "  \x1b[90m╰" + strings.Repeat("─", max(4, contentW-3)) + "\x1b[0m"})
			return out
		}
	}

	header := "\x1b[38;2;64;214;178m  ⚙ " + title + "\x1b[0m"
	if !isBashTool(title) && strings.TrimSpace(e.Command) != "" {
		cmdDisp := strings.TrimSpace(e.Command)
		if linkFiles {
			cmdDisp = WrapFileHyperlink(cmdDisp, cwd, cmdDisp)
		}
		header += " \x1b[90m· " + cmdDisp + "\x1b[0m"
	}
	header += metaTail
	var hdrHS []lineHotspot
	if foldable {
		hdrHS = append(hdrHS, lineHotspot{Kind: HitToggleTool, EntryIdx: entryIdx})
	}
	out := []transcriptLine{{Text: TruncateVisual(header, contentW), Hotspots: hdrHS}}
	if lineCount == 0 {
		return out
	}

	gutter := "\x1b[90m  │ \x1b[0m"
	bodyW := max(8, contentW-4)
	var bodyLines []string
	if isDiff {
		bodyLines = RenderDiffView(e.Body, bodyW, expanded)
	} else {
		styled := make([]string, len(raw))
		for i, l := range raw {
			styled[i] = "\x1b[38;2;150;158;172m" + l + "\x1b[0m"
		}
		bodyLines = foldStyledLines(styled, bodyW, expanded)
	}
	for _, l := range bodyLines {
		out = append(out, transcriptLine{Text: gutter + l, Hotspots: foldMarker(l)})
	}
	return out
}

func renderTodoBar(items []tools.TodoItem, w int) string {
	done := 0
	activeText := ""
	for _, it := range items {
		if it.Status == "done" {
			done++
		} else if it.Status == "in_progress" && activeText == "" {
			activeText = it.Content
		}
	}
	if activeText == "" {
		if done == len(items) {
			activeText = i18n.T("全部步骤已完成")
		} else {
			for _, it := range items {
				if it.Status != "done" {
					activeText = it.Content
					break
				}
			}
		}
	}
	line := fmt.Sprintf(i18n.T(" \x1b[38;2;64;214;178m☑ [%d/%d]\x1b[0m \x1b[38;2;205;212;224m%s\x1b[0m \x1b[90m(Alt+T 面板 · /todo)\x1b[0m"), done, len(items), activeText)
	return TruncateVisual(line, w)
}

type pickerItemRow struct {
	rowOffset int
	itemIdx   int
}

func renderPickerModal(p *PickerState, w int) []string {
	lines, _ := renderPickerModalAnnotated(p, w)
	return lines
}

func renderPickerModalAnnotated(p *PickerState, w int) ([]string, []pickerItemRow) {
	var out []string
	var itemRows []pickerItemRow
	header := fmt.Sprintf("\x1b[38;2;92;156;255;1m┌─ %s \x1b[0m\x1b[90m(%s)\x1b[0m", p.Title, p.Hint)
	out = append(out, TruncateVisual(header, w))
	if len(p.Body) > 0 {
		bodyW := max(16, w-4)
		var wrapped []string
		for _, line := range p.Body {
			wl := WrapText(line, bodyW)
			if len(wl) == 0 {
				wrapped = append(wrapped, "")
			} else {
				wrapped = append(wrapped, wl...)
			}
		}
		const maxBodyView = 12
		if len(wrapped) > maxBodyView {
			maxScroll := len(wrapped) - maxBodyView
			if p.BodyScroll < 0 {
				p.BodyScroll = 0
			}
			if p.BodyScroll > maxScroll {
				p.BodyScroll = maxScroll
			}
			end := p.BodyScroll + maxBodyView
			for _, line := range wrapped[p.BodyScroll:end] {
				out = append(out, TruncateVisual("\x1b[90m│ \x1b[0m"+line, w))
			}
			out = append(out, TruncateVisual(fmt.Sprintf(i18n.T("\x1b[90m│ (计划 %d-%d / 共 %d 行，PgUp/PgDn 滚动)\x1b[0m"), p.BodyScroll+1, end, len(wrapped)), w))
		} else {
			for _, line := range wrapped {
				out = append(out, TruncateVisual("\x1b[90m│ \x1b[0m"+line, w))
			}
		}
		out = append(out, i18n.T("\x1b[90m│\x1b[0m"))
	}
	if p.Filter != "" {
		label := i18n.T("\x1b[90m│ 筛选: \x1b[0m")
		if p.Kind == "ask_user" {
			label = i18n.T("\x1b[90m│ 回答: \x1b[0m")
		}
		out = append(out, TruncateVisual(label+p.Filter, w))
	}
	maxItems := min(len(p.Items), 10)
	start := 0
	if p.Idx >= maxItems {
		start = p.Idx - maxItems + 1
	}
	end := min(len(p.Items), start+maxItems)
	for i := start; i < end; i++ {
		it := p.Items[i]
		marker := "  "
		styleStart, styleEnd := "\x1b[37m", "\x1b[0m"
		if i == p.Idx {
			marker = "\x1b[38;2;92;156;255m▸ \x1b[0m"
			styleStart, styleEnd = "\x1b[1;38;2;92;156;255m", "\x1b[0m"
		}
		line := fmt.Sprintf("\x1b[90m│ \x1b[0m%s%s%s%s \x1b[90m%s\x1b[0m", marker, styleStart, it.Label, styleEnd, it.Detail)
		itemRows = append(itemRows, pickerItemRow{rowOffset: len(out), itemIdx: i})
		out = append(out, TruncateVisual(line, w))
	}
	if len(p.Items) == 0 {
		out = append(out, i18n.T("\x1b[90m│  (空列表)\x1b[0m"))
	}
	if p.Kind == "todo" {
		out = append(out, i18n.T("\x1b[90m└─ ↑/↓/点击 切换 · Esc 关闭\x1b[0m"))
	} else if len(p.Items) > 10 {
		out = append(out, TruncateVisual(fmt.Sprintf(i18n.T("\x1b[90m└─ %d/%d · ↑/↓/PgUp/PgDn 选择 · Enter 确认 · Esc 关闭\x1b[0m"), p.Idx+1, len(p.Items)), w))
	} else {
		out = append(out, i18n.T("\x1b[90m└─ ↑/↓ 选择 · Enter 确认 · Esc 关闭\x1b[0m"))
	}
	return out, itemRows
}

func renderCompletionPopup(m *Model, w int) []string {
	lines, _ := renderCompletionPopupAnnotated(m, w)
	return lines
}

func renderCompletionPopupAnnotated(m *Model, w int) ([]string, []pickerItemRow) {
	var out []string
	var rows []pickerItemRow
	total := len(m.CompItems)
	header := fmt.Sprintf(i18n.T("\x1b[90m┌─ 自动补全 %d/%d（↑/↓/←/→ 选择 · Tab 填充 · Enter 确认 · Esc 关闭）\x1b[0m"), m.CompIdx+1, total)
	out = append(out, TruncateVisual(header, w))
	const maxVisible = 8
	start := 0
	if total > maxVisible {
		start = m.CompIdx - maxVisible/2
		if start < 0 {
			start = 0
		}
		if start+maxVisible > total {
			start = total - maxVisible
		}
	}
	end := min(total, start+maxVisible)
	labelW := min(30, max(18, w/3))
	for i := start; i < end; i++ {
		it := m.CompItems[i]
		marker := "  "
		styleStart, styleEnd := "\x1b[37m", "\x1b[0m"
		if i == m.CompIdx {
			marker = "\x1b[38;2;92;156;255m▸ \x1b[0m"
			styleStart, styleEnd = "\x1b[1;38;2;92;156;255m", "\x1b[0m"
		}
		pad := strings.Repeat(" ", max(1, labelW-DisplayWidth(it.Label)))
		line := fmt.Sprintf("\x1b[90m│ \x1b[0m%s%s%s%s%s\x1b[90m%s\x1b[0m",
			marker, styleStart, it.Label, styleEnd, pad, it.Detail)
		rows = append(rows, pickerItemRow{rowOffset: len(out), itemIdx: i})
		out = append(out, TruncateVisual(line, w))
	}
	return out, rows
}

func renderTeamPanel(snap team.BoardSnapshot, spinnerIdx int, w int) []string {
	cardW := max(28, w-2)
	innerW := cardW - 4
	narrow := w < 56
	border := "\x1b[38;2;64;214;178m"
	dim := "\x1b[90m"
	reset := "\x1b[0m"

	kindLabel := i18n.T("Colony 蚁群")
	switch snap.Kind {
	case "subagents":
		kindLabel = i18n.T("并行子代理")
	case "debate":
		kindLabel = i18n.T("多代理辩论")
	}
	headerText := fmt.Sprintf(i18n.T(" %s · %d/%d 完成 · %s "), kindLabel, snap.DoneCount(), len(snap.Workers), snap.Goal)
	headerVis := TruncateVisual(headerText, max(16, cardW-6))
	topFill := max(1, cardW-3-DisplayWidth(headerVis))

	var out []string
	out = append(out, " "+border+"╭─\x1b[1;38;2;64;214;178m"+headerVis+reset+border+strings.Repeat("─", topFill)+"╮"+reset)

	maxWorkers := min(len(snap.Workers), 6)
	for i := 0; i < maxWorkers; i++ {
		wk := snap.Workers[i]
		icon := "\x1b[90m○\x1b[0m"
		switch wk.Status {
		case team.StatusRunning:
			icon = "\x1b[38;2;92;156;255m" + spinnerFrames[spinnerIdx%len(spinnerFrames)] + "\x1b[0m"
		case team.StatusCompleted:
			icon = "\x1b[32m✓\x1b[0m"
		case team.StatusFailed:
			icon = "\x1b[31m✗\x1b[0m"
		case team.StatusCancelled:
			icon = "\x1b[90m⊘\x1b[0m"
		}
		roleBadge := wk.Role
		if !wk.ReadOnly && wk.WorktreePath != "" {
			roleBadge += "·wt"
		}
		durStr := ""
		if wk.Duration > 0 {
			durStr = fmt.Sprintf("%.1fs", wk.Duration.Seconds())
		} else if wk.Status == team.StatusRunning && !wk.StartedAt.IsZero() {
			durStr = fmt.Sprintf("%.1fs…", time.Since(wk.StartedAt).Seconds())
		}
		detail := wk.Summary
		if detail == "" && wk.Error != "" {
			detail = "\x1b[31m" + wk.Error + "\x1b[0m"
		}
		if detail == "" {
			detail = wk.Task
		}
		line := fmt.Sprintf("%s \x1b[1;37m%s\x1b[0m \x1b[38;2;255;162;54m[%s]\x1b[0m \x1b[90m%s %s\x1b[0m %s",
			icon, PadRight(wk.Name, 13), PadRight(roleBadge, 10), PadRight(wk.Model, 12), PadRight(durStr, 6), detail)
		if narrow {
			line = fmt.Sprintf("%s \x1b[1;37m%s\x1b[0m %s", icon, TruncateVisual(wk.Name, max(8, innerW-16)), detail)
		}
		vis := TruncateVisual(line, innerW)
		pad := max(0, innerW-DisplayWidth(StripANSI(vis)))
		out = append(out, " "+border+"│ "+reset+vis+strings.Repeat(" ", pad)+border+" │"+reset)
	}

	hint := i18n.T(" /colony board 查看完整消息板 · Esc 隐藏面板 ")
	if snap.Status == team.StatusRunning {
		hint = i18n.T(" 并行调度中 · Esc 中止 · /colony board 查看消息板 ")
	}
	botFill := max(1, cardW-3-DisplayWidth(hint))
	if botFill <= 1 {
		out = append(out, " "+border+"╰"+strings.Repeat("─", cardW-2)+"╯"+reset)
	} else {
		out = append(out, " "+border+"╰─"+dim+hint+reset+border+strings.Repeat("─", botFill)+"╯"+reset)
	}
	return out
}

func renderApprovalBox(m *Model, w int, maxRows int) []string {
	lines, _ := renderApprovalBoxAnnotated(m, w, maxRows)
	return lines
}

func renderApprovalBoxAnnotated(m *Model, w int, maxRows int) ([]string, []lineHotspot) {
	req := m.Modal.Prompt
	innerW := max(20, w-4)
	isIrrev := req.RiskLevel == "irreversible"
	isTaint := req.RiskLevel == "tainted"
	suppressRemember := req.SuppressRemember || req.Rule == nil

	borderColor := "\x1b[33m"
	headerColor := "\x1b[33;1m"
	headerText := fmt.Sprintf(i18n.T("┌─ ⚠ 需要授权：%s %s "), req.ToolName, req.Detail)
	if isIrrev {
		borderColor = "\x1b[31m"
		headerColor = "\x1b[31;1m"
		headerText = fmt.Sprintf(i18n.T("┌─ ⛔ 不可逆高危操作（请按 y 确认，Enter 不默认放行）：%s %s "), req.ToolName, req.Detail)
	} else if isTaint {
		borderColor = "\x1b[35m"
		headerColor = "\x1b[35;1m"
		headerText = fmt.Sprintf(i18n.T("┌─ ⚠ 污点安全升级：%s %s "), req.ToolName, req.Detail)
	}
	var out []string
	out = append(out, TruncateVisual(headerColor+headerText+"\x1b[0m", w))

	if req.Preview != "" {
		rawLines := splitOutputLines(req.Preview)
		previewIsDiff := LooksLikeDiffPreview(req.Preview)
		var previewLines []string
		if previewIsDiff {
			previewLines = rawLines
		} else {
			for _, rl := range rawLines {
				wrapped := WrapText(rl, innerW)
				if len(wrapped) == 0 {
					previewLines = append(previewLines, "")
				} else {
					previewLines = append(previewLines, wrapped...)
				}
			}
		}
		avail := max(3, maxRows-3)
		start := m.Modal.Scroll
		if start > max(0, len(previewLines)-avail) {
			start = max(0, len(previewLines)-avail)
			m.Modal.Scroll = start
		}
		end := min(len(previewLines), start+avail)
		for _, pl := range previewLines[start:end] {
			if previewIsDiff {
				out = append(out, TruncateVisual(borderColor+"│ \x1b[0m"+RenderDiffLine(pl, innerW), w))
				continue
			}
			out = append(out, TruncateVisual(borderColor+"│ \x1b[0m"+pl, w))
		}
		if len(previewLines) > avail {
			out = append(out, TruncateVisual(fmt.Sprintf(i18n.T("%s│ \x1b[90m(显示 %d-%d / 共 %d 行，↑/↓ 或 PgUp/PgDn 滚动预览)\x1b[0m"), borderColor, start+1, end, len(previewLines)), w))
		}
	}

	var actions string
	var ruleHint string
	if suppressRemember {
		actions = fmt.Sprintf(i18n.T("%s└─ [y] 仅本次允许  [n] 拒绝  [Esc] 取消\x1b[0m"), borderColor)
	} else {
		ruleHint = fmt.Sprintf(i18n.T("a 本会话允许 %s"), req.Rule.Label)
		saveHint := i18n.T("  [s] 持久化")
		actions = fmt.Sprintf(i18n.T("%s└─ [y] 允许  [n] 拒绝  [%s]%s  [Esc] 取消\x1b[0m"), borderColor, ruleHint, saveHint)
	}
	plainAct := StripANSI(actions)
	var hs []lineHotspot
	addAct := func(tok, key string) {
		if idx := strings.Index(plainAct, tok); idx >= 0 {
			cs := DisplayWidth(plainAct[:idx]) + 1
			ce := cs + DisplayWidth(tok) - 1
			if ce <= w {
				hs = append(hs, lineHotspot{ColStart: cs, ColEnd: ce, Kind: HitApprovalChoice, Text: key})
			}
		}
	}
	addAct("[y]", "y")
	addAct("[n]", "n")
	if !suppressRemember {
		addAct("["+ruleHint+"]", "a")
		addAct("[s]", "s")
	}
	addAct("[Esc]", "esc")
	out = append(out, TruncateVisual(actions, w))
	return out, hs
}

func sliceVisibleInput(text string, cursorRune int, maxCols int) (string, int) {
	rs := []rune(text)
	if cursorRune < 0 {
		cursorRune = 0
	}
	if cursorRune > len(rs) {
		cursorRune = len(rs)
	}
	// Walk backwards from cursor to determine left-most visible rune index.
	start := cursorRune
	wLeft := 0
	for start > 0 {
		rw := RuneWidth(rs[start-1])
		if wLeft+rw > maxCols-2 {
			break
		}
		wLeft += rw
		start--
	}
	var vis strings.Builder
	totalW := 0
	for i := start; i < len(rs); i++ {
		rw := RuneWidth(rs[i])
		if totalW+rw > maxCols {
			break
		}
		vis.WriteRune(rs[i])
		totalW += rw
	}
	return vis.String(), wLeft
}

// StripSGR removes ANSI SGR color sequences while keeping cursor/erase codes,
// so mono mode stays fully usable.
func StripSGR(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] == ';' || (s[j] >= '0' && s[j] <= '9')) {
				j++
			}
			if j < len(s) && s[j] == 'm' {
				i = j + 1
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}
