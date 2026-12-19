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

	// 1. Bottom fixed area (optional modal/popup + optional live team panel + images + prompt + status bar)
	var bottomLines []string
	if m.Modal != nil {
		bottomLines = append(bottomLines, renderApprovalBox(m, w, max(6, h/2))...)
	} else if m.Setup != nil {
		bottomLines = append(bottomLines, renderSetupModal(m.Setup, w)...)
	} else if m.Picker != nil {
		bottomLines = append(bottomLines, renderPickerModal(m.Picker, w)...)
	} else if m.CompOpen && len(m.CompItems) > 0 {
		bottomLines = append(bottomLines, renderCompletionPopup(m, w)...)
	} else if m.Team != nil && len(m.Team.Workers) > 0 && (m.Team.Status == team.StatusRunning || m.ShowTeamPanel) {
		bottomLines = append(bottomLines, renderTeamPanel(*m.Team, m.SpinnerIdx, w)...)
	}
	if len(m.Todos) > 0 {
		bottomLines = append(bottomLines, renderTodoBar(m.Todos, w))
	}
	if len(m.QueuedPrompts) > 0 {
		qLine := fmt.Sprintf(i18n.T(" \x1b[38;2;255;180;70m⏳ 已排队 %d 条追问\x1b[0m \x1b[90m(本轮结束后自动发送；下一条: %s)\x1b[0m"),
			len(m.QueuedPrompts), TruncateVisual(m.QueuedPrompts[0], max(16, w-42)))
		bottomLines = append(bottomLines, TruncateVisual(qLine, w))
	}
	if len(m.PendingImages) > 0 {
		names := make([]string, 0, len(m.PendingImages))
		for _, p := range m.PendingImages {
			names = append(names, filepath.Base(p))
		}
		imgLine := fmt.Sprintf(i18n.T(" \x1b[35m🖼 待发送图片 (%d):\x1b[0m %s"), len(names), strings.Join(names, ", "))
		bottomLines = append(bottomLines, TruncateVisual(imgLine, w))
	}

	rule := "\x1b[38;2;68;74;86m" + strings.Repeat("─", w) + "\x1b[0m"
	bottomLines = append(bottomLines, rule)

	// agy-inspired clean prompt area: supports multiline input (up to 6 visible lines)
	promptPrefix := "> "
	promptPrefixStyled := "\x1b[1;38;2;92;156;255m> \x1b[0m"
	contPrefixStyled := "\x1b[90m· \x1b[0m"
	prefixW := DisplayWidth(promptPrefix)
	availInputW := max(8, w-prefixW-1)
	rawLines := m.Input.Lines()
	curLine, curCol := m.Input.CursorLineCol()
	maxInputRows := 6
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

	if m.Input.Len() == 0 && !m.Streaming && m.Setup == nil && m.Modal == nil {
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
		leftStatus = fmt.Sprintf(i18n.T(" \x1b[38;2;92;156;255m%s\x1b[0m \x1b[38;2;190;198;212mSynth 推理/工具执行中...\x1b[0m \x1b[90m(直接输入回车可实时纠偏 · Esc 中止)\x1b[0m"), sp)
	} else if m.Setup != nil {
		leftStatus = i18n.T(" \x1b[38;2;255;162;54m配置向导中\x1b[0m \x1b[90m(↑/↓ 选择 · ←/→ 切换 · Enter 保存 · Esc 取消)\x1b[0m")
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
		costPart = fmt.Sprintf(" \x1b[90m·\x1b[0m \x1b[38;2;140;210;160m$%.4f\x1b[0m", meta.CostUSD)
	}
	// The status bar always states the isolation level actually in effect, so a
	// degraded host (jobobject-only / unsupported) is never shown as sandboxed.
	// It leads the right-side badge group so narrow terminals keep it visible.
	sandboxBadge := security.SandboxStatusLabel()
	var rightStatus string
	if m.CompactStatus {
		rightStatus = fmt.Sprintf("\x1b[38;2;140;148;164msb:%s\x1b[0m \x1b[90m·\x1b[0m %s%s\x1b[0m \x1b[90m·\x1b[0m \x1b[38;2;185;193;208m%s\x1b[0m \x1b[90m·\x1b[0m %s ",
			sandboxBadge, modeColor, meta.Mode, meta.Model, ctxUsage)
	} else {
		rightStatus = fmt.Sprintf("\x1b[38;2;140;148;164msb:%s\x1b[0m \x1b[90m·\x1b[0m %s%s\x1b[0m \x1b[90m·\x1b[0m \x1b[38;2;185;193;208m%s\x1b[0m \x1b[90m·\x1b[0m \x1b[38;2;140;148;164m%s · %s%s ",
			sandboxBadge, modeColor, meta.Mode, meta.Model, thinking, ctxUsage, costPart)
	}

	footer := joinLeftRight(leftStatus, rightStatus, w)
	bottomLines = append(bottomLines, footer)

	// Narrow terminals degrade by truncation instead of overflowing the screen.
	for i := range bottomLines {
		bottomLines[i] = TruncateVisual(bottomLines[i], w)
	}

	// 2. Main transcript viewport (starts with Hero Logo Banner like agy!)
	bodyHeight := max(1, h-len(bottomLines))
	bodyLines := buildTranscriptLines(m, meta, max(20, w-2))

	total := len(bodyLines)
	maxScroll := max(0, total-bodyHeight)
	if m.ScrollOffset > maxScroll {
		m.ScrollOffset = maxScroll
	}
	end := total - m.ScrollOffset
	if end < 0 {
		end = 0
	}
	start := max(0, end-bodyHeight)
	visible := make([]string, 0, bodyHeight)
	for _, l := range bodyLines[start:end] {
		visible = append(visible, " "+TruncateVisual(l, w-1))
	}
	if m.ScrollOffset > 0 && len(visible) > 0 {
		ind := fmt.Sprintf(i18n.T("\x1b[43;30m ↓ 还有 %d 行（End / PgDn 回到最新） \x1b[0m"), m.ScrollOffset)
		visible[len(visible)-1] = " " + TruncateVisual(ind, w-1)
	}
	for len(visible) < bodyHeight {
		visible = append(visible, "")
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

func buildTranscriptLines(m *Model, meta HeaderMeta, contentW int) []string {
	var lines []string

	// Top hero banner (TrueColor pixel logo + metadata, animated on startup)
	lines = append(lines, "")
	lines = append(lines, renderHeroBanner(meta, contentW, m.IntroFrame, m.IntroActive)...)
	lines = append(lines, "")

	// Optional agy-style left-accented announcement / onboarding tip card
	if m.Banner != nil && !m.IntroActive {
		accent := "\x1b[38;2;255;140;46m┃\x1b[0m "
		lines = append(lines, accent+"\x1b[1;37m"+m.Banner.Title+"\x1b[0m")
		for _, bl := range WrapText(m.Banner.Body, max(20, contentW-4)) {
			lines = append(lines, accent+"\x1b[38;2;205;212;224m"+bl+"\x1b[0m")
		}
		if m.Banner.Hint != "" {
			lines = append(lines, accent+"\x1b[90m"+m.Banner.Hint+"\x1b[0m")
		}
		lines = append(lines, "")
	}

	for idx := range m.Entries {
		e := &m.Entries[idx]
		if e.cachedLines != nil && e.cachedW == contentW && e.cachedThoughts == m.ShowThoughts && e.cachedToolOut == m.ShowToolOutput {
			lines = append(lines, e.cachedLines...)
			continue
		}
		var entryLines []string
		switch e.Role {
		case RoleUser:
			entryLines = append(entryLines, "")
			for i, l := range WrapText(e.Body, max(10, contentW-4)) {
				if i == 0 {
					entryLines = append(entryLines, "\x1b[1;38;2;92;156;255m> \x1b[0m\x1b[1;38;2;120;175;255m"+l+"\x1b[0m")
				} else {
					entryLines = append(entryLines, "  \x1b[1;38;2;120;175;255m"+l+"\x1b[0m")
				}
			}
		case RoleThought:
			if strings.TrimSpace(e.Body) == "" {
				e.cachedLines = nil
				continue
			}
			rawLines := strings.Split(strings.TrimRight(e.Body, "\n"), "\n")
			if !m.ShowThoughts {
				entryLines = append(entryLines, fmt.Sprintf(i18n.T("\x1b[90m  └ ▸ 思考过程（%d 行，按 Ctrl+T 展开）\x1b[0m"), len(rawLines)))
			} else {
				entryLines = append(entryLines, i18n.T("\x1b[90m  └ ▾ 思考过程：\x1b[0m"))
				for _, l := range WrapText(e.Body, max(10, contentW-6)) {
					entryLines = append(entryLines, "\x1b[90m    │ "+l+"\x1b[0m")
				}
			}
		case RoleTool:
			entryLines = append(entryLines, renderToolEntry(*e, contentW, m.ShowToolOutput)...)
		case RoleAssistant:
			entryLines = append(entryLines, RenderMarkdown(e.Body, contentW)...)
		case RoleNotice, RoleSystem:
			for i, l := range WrapText(e.Body, max(16, contentW-4)) {
				prefix := "  "
				if i == 0 {
					prefix = "\x1b[90m  └ \x1b[0m"
				}
				entryLines = append(entryLines, prefix+"\x1b[38;2;165;173;188m"+l+"\x1b[0m")
			}
		case RoleError:
			for _, l := range WrapText("\x1b[31m  ✗ "+e.Body+"\x1b[0m", contentW) {
				entryLines = append(entryLines, l)
			}
		}
		e.cachedLines = entryLines
		e.cachedW = contentW
		e.cachedThoughts = m.ShowThoughts
		e.cachedToolOut = m.ShowToolOutput
		lines = append(lines, entryLines...)
	}

	if m.Streaming {
		if m.StreamThought != "" {
			tLines := strings.Split(strings.TrimRight(m.StreamThought, "\n"), "\n")
			if !m.ShowThoughts {
				lines = append(lines, fmt.Sprintf(i18n.T("\x1b[90m  └ ▸ 正在思考（%d 行，Ctrl+T 展开）\x1b[0m"), len(tLines)))
			} else {
				for _, l := range WrapText(m.StreamThought, max(10, contentW-6)) {
					lines = append(lines, "\x1b[90m    │ "+l+"\x1b[0m")
				}
			}
		}
		if m.StreamAnswer != "" {
			lines = append(lines, RenderMarkdown(m.StreamAnswer, contentW)...)
		} else {
			sp := spinnerFrames[m.SpinnerIdx%len(spinnerFrames)]
			lines = append(lines, fmt.Sprintf(i18n.T("\x1b[38;2;92;156;255m  %s\x1b[0m \x1b[90m等待模型响应...\x1b[0m"), sp))
		}
	}
	return lines
}

// renderToolEntry renders one tool call with its output. Long bodies are folded
// to a one-line summary plus head/tail context until Ctrl+O expands them;
// unified-diff bodies use the colored review view.
func renderToolEntry(e Entry, contentW int, expanded bool) []string {
	title := strings.TrimSpace(e.Title)
	if title == "" {
		title = i18n.T("工具")
	}
	raw := splitOutputLines(e.Body)
	lineCount := len(raw)
	foldable := lineCount > toolFoldThreshold

	header := "\x1b[38;2;64;214;178m  ⚙ " + title + "\x1b[0m"
	if summary := ToolOutputSummary(e.Body); summary != "" {
		header += " \x1b[90m· " + summary + "\x1b[0m"
	}
	if e.Live {
		header += fmt.Sprintf(i18n.T(" \x1b[38;2;255;162;54m⟳ 实时输出 %d 行\x1b[0m"), lineCount)
	} else {
		if e.Incomplete {
			header += i18n.T(" \x1b[90m· 无结果（已中止）\x1b[0m")
		}
		switch {
		case foldable && !expanded:
			header += i18n.T(" \x1b[90m· 已折叠\x1b[0m \x1b[38;2;255;180;70mCtrl+O 展开\x1b[0m")
		case foldable && expanded:
			header += i18n.T(" \x1b[90m· 已展开 Ctrl+O 收起\x1b[0m")
		}
	}
	out := []string{TruncateVisual(header, contentW)}
	if lineCount == 0 {
		return out
	}

	isDiff := LooksLikeDiff(e.Body)
	gutter := "\x1b[90m  │ \x1b[0m"
	bodyW := max(8, contentW-4)
	if isDiff {
		for _, l := range RenderDiffView(e.Body, bodyW, expanded) {
			out = append(out, gutter+l)
		}
		return out
	}
	styled := make([]string, len(raw))
	for i, l := range raw {
		styled[i] = "\x1b[38;2;150;158;172m" + l + "\x1b[0m"
	}
	for _, l := range foldStyledLines(styled, bodyW, expanded) {
		out = append(out, gutter+l)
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
	line := fmt.Sprintf(i18n.T(" \x1b[38;2;64;214;178m☑ [%d/%d]\x1b[0m \x1b[38;2;205;212;224m%s\x1b[0m \x1b[90m(/todo 查看全部)\x1b[0m"), done, len(items), activeText)
	return TruncateVisual(line, w)
}

func renderPickerModal(p *PickerState, w int) []string {
	var out []string
	header := fmt.Sprintf("\x1b[38;2;92;156;255;1m┌─ %s \x1b[0m\x1b[90m(%s)\x1b[0m", p.Title, p.Hint)
	out = append(out, TruncateVisual(header, w))
	if len(p.Body) > 0 {
		for _, line := range p.Body {
			out = append(out, TruncateVisual("\x1b[90m│ \x1b[0m"+line, w))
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
		out = append(out, TruncateVisual(line, w))
	}
	if len(p.Items) == 0 {
		out = append(out, i18n.T("\x1b[90m│  (空列表)\x1b[0m"))
	}
	if len(p.Items) > 10 {
		out = append(out, TruncateVisual(fmt.Sprintf(i18n.T("\x1b[90m└─ %d/%d · ↑/↓/PgUp/PgDn 选择 · Enter 确认 · Esc 关闭\x1b[0m"), p.Idx+1, len(p.Items)), w))
	} else {
		out = append(out, i18n.T("\x1b[90m└─ ↑/↓ 选择 · Enter 确认 · Esc 关闭\x1b[0m"))
	}
	return out
}

func renderCompletionPopup(m *Model, w int) []string {
	var out []string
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
		out = append(out, TruncateVisual(line, w))
	}
	return out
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
		line := fmt.Sprintf("%s \x1b[1;37m%-13s\x1b[0m \x1b[38;2;255;162;54m[%-10s]\x1b[0m \x1b[90m%-12s %-6s\x1b[0m %s",
			icon, wk.Name, roleBadge, wk.Model, durStr, detail)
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
	req := m.Modal.Prompt
	innerW := max(20, w-4)
	var out []string
	out = append(out, TruncateVisual(fmt.Sprintf(i18n.T("\x1b[33;1m┌─ ⚠ 需要授权：%s %s \x1b[0m"), req.ToolName, req.Detail), w))

	if req.Preview != "" {
		previewLines := splitOutputLines(req.Preview)
		previewIsDiff := LooksLikeDiffPreview(req.Preview)
		avail := max(3, maxRows-3)
		start := m.Modal.Scroll
		if start > max(0, len(previewLines)-avail) {
			start = max(0, len(previewLines)-avail)
			m.Modal.Scroll = start
		}
		end := min(len(previewLines), start+avail)
		for _, pl := range previewLines[start:end] {
			if previewIsDiff {
				out = append(out, TruncateVisual("\x1b[33m│ \x1b[0m"+RenderDiffLine(pl, innerW), w))
				continue
			}
			out = append(out, TruncateVisual("\x1b[33m│ \x1b[0m"+TruncateVisual(pl, innerW), w))
		}
		if len(previewLines) > avail {
			out = append(out, TruncateVisual(fmt.Sprintf(i18n.T("\x1b[33m│ \x1b[90m(显示 %d-%d / 共 %d 行，↑/↓ 滚动预览)\x1b[0m"), start+1, end, len(previewLines)), w))
		}
	}

	ruleHint := i18n.T("a 本次不记忆")
	saveHint := ""
	if req.Rule != nil {
		ruleHint = fmt.Sprintf(i18n.T("a 本会话允许 %s"), req.Rule.Label)
		saveHint = i18n.T("  [s] 持久化")
	}
	actions := fmt.Sprintf(i18n.T("\x1b[33m└─ [y] 允许  [n] 拒绝  [%s]%s  [Esc] 取消\x1b[0m"), ruleHint, saveHint)
	out = append(out, TruncateVisual(actions, w))
	return out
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
