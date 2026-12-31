package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
)

// FormatDuration formats a duration concisely for live timers, tool headers,
// and turn summaries.
func FormatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	mins := int(d / time.Minute)
	secs := int((d % time.Minute) / time.Second)
	return fmt.Sprintf(i18n.T("%d分 %02d秒"), mins, secs)
}

// FormatCompactTokens formats token counts using compact K/M suffixes.
func FormatCompactTokens(n int) string {
	if n < 0 {
		n = 0
	}
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1000:
		return fmt.Sprintf("%.1fK", float64(n)/1000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

// FormatCostBrief formats a per-turn USD cost concisely.
func FormatCostBrief(usd float64) string {
	switch {
	case usd <= 0:
		return ""
	case usd < 0.01:
		return "<$0.01"
	case usd < 1:
		return fmt.Sprintf("$%.3f", usd)
	default:
		return fmt.Sprintf("$%.2f", usd)
	}
}

func classifyToolCategory(title string) string {
	low := strings.ToLower(strings.TrimSpace(title))
	switch {
	case strings.HasPrefix(low, "read"), strings.HasPrefix(low, "list"), strings.HasPrefix(low, "glob"),
		strings.HasPrefix(low, "grep"), strings.HasPrefix(low, "search"), strings.HasPrefix(low, "find"),
		strings.HasPrefix(low, "inspect"), strings.HasPrefix(low, "view"):
		return "read"
	case strings.HasPrefix(low, "edit"), strings.HasPrefix(low, "write"), strings.HasPrefix(low, "apply"),
		strings.HasPrefix(low, "multi_edit"), strings.HasPrefix(low, "delete"), strings.HasPrefix(low, "patch"),
		strings.HasPrefix(low, "replace"):
		return "edit"
	case strings.HasPrefix(low, "bash"), strings.HasPrefix(low, "shell"), strings.HasPrefix(low, "run"),
		strings.HasPrefix(low, "exec"), strings.HasPrefix(low, "!"):
		return "cmd"
	default:
		return "other"
	}
}

func tallyTurnTraceStats(entries []Entry, turnID int, streamThought string, fallbackToolCalls int) (tools, readC, editC, cmdC, otherC, added, removed, thoughtLines int) {
	if turnID > 0 {
		for _, e := range entries {
			if e.TurnID != turnID {
				continue
			}
			switch e.Role {
			case RoleTool:
				tools++
				switch classifyToolCategory(e.Title) {
				case "read":
					readC++
				case "edit":
					editC++
				case "cmd":
					cmdC++
				default:
					otherC++
				}
				if LooksLikeDiff(e.Body) {
					a, r := DiffStats(e.Body)
					added += a
					removed += r
				}
			case RoleThought:
				if t := strings.TrimSpace(e.Body); t != "" {
					thoughtLines += len(strings.Split(strings.TrimRight(t, "\n"), "\n"))
				}
			}
		}
	}
	if fallbackToolCalls > tools {
		otherC += fallbackToolCalls - tools
		tools = fallbackToolCalls
	}
	if t := strings.TrimSpace(streamThought); t != "" {
		thoughtLines += len(strings.Split(strings.TrimRight(t, "\n"), "\n"))
	}
	return
}

// FormatToolCategorySummary formats per-category tool counts concisely.
func FormatToolCategorySummary(stats *TurnStats) string {
	if stats == nil {
		return ""
	}
	var cats []string
	if stats.ReadTools > 0 {
		cats = append(cats, fmt.Sprintf(i18n.T("读 %d"), stats.ReadTools))
	}
	if stats.EditTools > 0 {
		cats = append(cats, fmt.Sprintf(i18n.T("改 %d"), stats.EditTools))
	}
	if stats.CmdTools > 0 {
		cats = append(cats, fmt.Sprintf(i18n.T("命令 %d"), stats.CmdTools))
	}
	if stats.OtherTools > 0 {
		cats = append(cats, fmt.Sprintf(i18n.T("其他 %d"), stats.OtherTools))
	}
	if len(cats) > 0 {
		return strings.Join(cats, " / ")
	}
	if stats.ToolCalls > 0 {
		return fmt.Sprintf(i18n.T("%d 次工具"), stats.ToolCalls)
	}
	return ""
}

// RenderTurnSummaryLine renders the collapsible trace header for one completed turn.
func RenderTurnSummaryLine(stats *TurnStats, collapsed bool, width int) string {
	if stats == nil {
		return ""
	}
	arrow := "▾"
	hint := i18n.T("Alt+E 收起轨迹")
	if collapsed {
		arrow = "▸"
		hint = i18n.T("Alt+E 展开轨迹")
	}
	var parts []string
	if stats.Duration > 0 {
		parts = append(parts, fmt.Sprintf(i18n.T("处理用时 %s"), FormatDuration(stats.Duration)))
	} else {
		parts = append(parts, i18n.T("本轮执行轨迹"))
	}
	if cat := FormatToolCategorySummary(stats); cat != "" {
		parts = append(parts, cat)
	}
	if stats.ThoughtLines > 0 {
		parts = append(parts, fmt.Sprintf(i18n.T("%d 行思考"), stats.ThoughtLines))
	}
	if stats.LinesAdded > 0 || stats.LinesRemoved > 0 {
		parts = append(parts, fmt.Sprintf("\x1b[32m+%d\x1b[0m \x1b[31m−%d\x1b[0m", stats.LinesAdded, stats.LinesRemoved))
	}
	parts = append(parts, "\x1b[38;2;255;180;70m"+hint+"\x1b[0m")
	line := "\x1b[38;2;150;158;172m  " + arrow + " " + strings.Join(parts, " \x1b[90m·\x1b[38;2;150;158;172m ") + "\x1b[0m"
	return TruncateVisual(line, max(12, width))
}

// RenderLiveTurnSummaryLine renders a real-time running summary header above
// the active turn's tools and thoughts. Returns "" if no trace activity exists yet.
func RenderLiveTurnSummaryLine(m *Model, spinner string, width int) string {
	if m == nil || !m.Streaming || m.CurrentTurnID <= 0 {
		return ""
	}
	tools, readC, editC, cmdC, otherC, added, removed, thoughtLines := tallyTurnTraceStats(m.Entries, m.CurrentTurnID, m.StreamThought, 0)
	if tools == 0 && thoughtLines == 0 {
		return ""
	}
	dur := time.Duration(0)
	if !m.TurnStartedAt.IsZero() {
		dur = time.Since(m.TurnStartedAt)
	}
	stats := &TurnStats{
		Duration:     dur,
		ToolCalls:    tools,
		ReadTools:    readC,
		EditTools:    editC,
		CmdTools:     cmdC,
		OtherTools:   otherC,
		LinesAdded:   added,
		LinesRemoved: removed,
		ThoughtLines: thoughtLines,
	}
	parts := []string{fmt.Sprintf(i18n.T("处理中 %s"), FormatDuration(dur))}
	if cat := FormatToolCategorySummary(stats); cat != "" {
		parts = append(parts, cat)
	}
	if added > 0 || removed > 0 {
		parts = append(parts, fmt.Sprintf("\x1b[32m+%d\x1b[0m \x1b[31m−%d\x1b[0m", added, removed))
	}
	line := fmt.Sprintf("  \x1b[38;2;92;156;255m%s\x1b[0m \x1b[38;2;180;188;204m%s\x1b[0m",
		spinner, strings.Join(parts, " \x1b[90m·\x1b[38;2;180;188;204m "))
	return TruncateVisual(line, max(12, width))
}

// FormatCacheBadge renders the cache hit percentage and appends a warning
// badge when a large prompt (>=8k tokens) suffers a low (<30%) cache hit rate.
func FormatCacheBadge(inputTokens, cacheReadTokens int) string {
	if inputTokens <= 0 {
		return ""
	}
	pct := min(100, (max(0, cacheReadTokens)*100)/inputTokens)
	if inputTokens >= 8000 && pct < 30 {
		return fmt.Sprintf("cache %d%% ⚠", pct)
	}
	if cacheReadTokens > 0 {
		return fmt.Sprintf("cache %d%%", pct)
	}
	return ""
}

// RenderTurnStatsFooterAnnotated renders the assistant reply footer with a
// clickable [复制] button ahead of the per-turn timing/token/cost metrics.
func RenderTurnStatsFooterAnnotated(stats *TurnStats, replyBody string, width int) (transcriptLine, bool) {
	var parts []string
	if stats != nil {
		if stats.Duration > 0 {
			parts = append(parts, "⏱ "+FormatDuration(stats.Duration))
		}
		totalTok := stats.InputTokens + stats.OutputTokens
		if totalTok > 0 {
			parts = append(parts, FormatCompactTokens(totalTok)+" tok")
		}
		if cost := FormatCostBrief(stats.CostUSD); cost != "" {
			parts = append(parts, cost)
		}
		if badge := FormatCacheBadge(stats.InputTokens, stats.CacheReadTokens); badge != "" {
			parts = append(parts, badge)
		}
		if stats.ToolCalls > 0 {
			parts = append(parts, fmt.Sprintf(i18n.T("%d 次工具"), stats.ToolCalls))
		}
	}
	canCopy := strings.TrimSpace(replyBody) != "" && width >= 26
	if !canCopy && len(parts) == 0 {
		return transcriptLine{}, false
	}
	var hotspots []lineHotspot
	prefix := "  "
	var text string
	if canCopy {
		btn := i18n.T("[复制]")
		btnW := DisplayWidth(btn)
		colStart := DisplayWidth(prefix) + 1
		colEnd := colStart + btnW - 1
		hotspots = append(hotspots, lineHotspot{
			ColStart: colStart,
			ColEnd:   colEnd,
			Kind:     HitCopyText,
			Text:     replyBody,
			Label:    i18n.T("回复"),
		})
		text = prefix + "\x1b[38;2;120;175;255m" + btn + "\x1b[0m"
		if len(parts) > 0 {
			text += " \x1b[90m· " + strings.Join(parts, " · ") + "\x1b[0m"
		}
	} else {
		text = prefix + "\x1b[90m" + strings.Join(parts, " · ") + "\x1b[0m"
	}
	return transcriptLine{
		Text:     TruncateVisual(text, max(12, width)),
		Hotspots: hotspots,
	}, true
}

// RenderNestedSubtaskBar renders a compact secondary line above the input box
// showing the active tool argument detail or running Colony worker while streaming.
func RenderNestedSubtaskBar(m *Model, spinner string, width int) string {
	if m == nil || !m.Streaming || width < 28 {
		return ""
	}
	if m.Team != nil && m.Team.Status == team.StatusRunning && !m.ShowTeamPanel {
		for _, wk := range m.Team.Workers {
			if wk.Status == team.StatusRunning {
				dur := ""
				if !wk.StartedAt.IsZero() {
					dur = "  " + FormatDuration(time.Since(wk.StartedAt))
				}
				pct := 0
				if len(m.Team.Workers) > 0 {
					pct = (m.Team.DoneCount() * 100) / len(m.Team.Workers)
				}
				task := strings.TrimSpace(wk.Task)
				if task == "" {
					task = wk.Role
				}
				avail := max(10, width-DisplayWidth(wk.Name)-DisplayWidth(dur)-18)
				line := fmt.Sprintf(" \x1b[90m└\x1b[0m \x1b[38;2;64;214;178m%s\x1b[0m \x1b[1;37m%s\x1b[0m\x1b[90m: %s%s · %d%%\x1b[0m",
					spinner, wk.Name, TruncateVisual(task, avail), dur, pct)
				return TruncateVisual(line, width)
			}
		}
	}
	if m.ActiveToolName != "" && m.ActiveToolDetail != "" {
		dur := ""
		if !m.ActiveToolStartedAt.IsZero() {
			dur = "  " + FormatDuration(time.Since(m.ActiveToolStartedAt))
		}
		avail := max(10, width-DisplayWidth(m.ActiveToolName)-DisplayWidth(dur)-10)
		line := fmt.Sprintf(" \x1b[90m└\x1b[0m \x1b[38;2;92;156;255m●\x1b[0m \x1b[38;2;64;214;178m%s\x1b[0m\x1b[90m: %s%s\x1b[0m",
			m.ActiveToolName, TruncateVisual(m.ActiveToolDetail, avail), dur)
		return TruncateVisual(line, width)
	}
	return ""
}

// RenderTurnStatsFooter renders the per-turn timing, token, cost, and tool footer
// placed beneath an assistant reply.
func RenderTurnStatsFooter(stats *TurnStats, width int) string {
	if stats == nil {
		return ""
	}
	var parts []string
	if stats.Duration > 0 {
		parts = append(parts, "⏱ "+FormatDuration(stats.Duration))
	}
	totalTok := stats.InputTokens + stats.OutputTokens
	if totalTok > 0 {
		parts = append(parts, FormatCompactTokens(totalTok)+" tok")
	}
	if cost := FormatCostBrief(stats.CostUSD); cost != "" {
		parts = append(parts, cost)
	}
	if badge := FormatCacheBadge(stats.InputTokens, stats.CacheReadTokens); badge != "" {
		parts = append(parts, badge)
	}
	if stats.ToolCalls > 0 {
		parts = append(parts, fmt.Sprintf(i18n.T("%d 次工具"), stats.ToolCalls))
	}
	if len(parts) == 0 {
		return ""
	}
	line := "  \x1b[90m" + strings.Join(parts, " · ") + "\x1b[0m"
	return TruncateVisual(line, max(12, width))
}

// HighlightSearchTerm highlights case-insensitive matches of query in visible
// non-ANSI segments of line without breaking escape sequences.
func HighlightSearchTerm(line, query string) string {
	q := strings.TrimSpace(query)
	if q == "" {
		return line
	}
	qLow := strings.ToLower(q)
	qRunes := []rune(qLow)
	if len(qRunes) == 0 {
		return line
	}
	const (
		hiStart = "\x1b[43;30;1m"
		hiEnd   = "\x1b[0m"
	)
	var out strings.Builder
	activeSGR := ""
	flushSeg := func(seg string) {
		if seg == "" {
			return
		}
		sr := []rune(seg)
		sl := []rune(strings.ToLower(seg))
		if len(sl) != len(sr) {
			out.WriteString(seg)
			return
		}
		for i := 0; i < len(sr); {
			if i+len(qRunes) <= len(sl) {
				matched := true
				for j := 0; j < len(qRunes); j++ {
					if sl[i+j] != qRunes[j] {
						matched = false
						break
					}
				}
				if matched {
					out.WriteString(hiStart)
					out.WriteString(string(sr[i : i+len(qRunes)]))
					out.WriteString(hiEnd)
					if activeSGR != "" {
						out.WriteString(activeSGR)
					}
					i += len(qRunes)
					continue
				}
			}
			out.WriteRune(sr[i])
			i++
		}
	}
	segStart := 0
	for i := 0; i < len(line); {
		if line[i] == 0x1b {
			if loc := ansiRegexp.FindStringIndex(line[i:]); loc != nil && loc[0] == 0 {
				flushSeg(line[segStart:i])
				seq := line[i : i+loc[1]]
				out.WriteString(seq)
				if seq == "\x1b[0m" || seq == "\x1b[m" {
					activeSGR = ""
				} else if strings.HasSuffix(seq, "m") {
					activeSGR += seq
				}
				i += loc[1]
				segStart = i
				continue
			}
		}
		i++
	}
	flushSeg(line[segStart:])
	return out.String()
}

// RenderLiveStatusLeft builds the streaming left status bar with a live elapsed
// timer, dynamic phase/tool label, optional todo progress, and abort hint.
// Segments are separated by " · " so joinLeftRight drops trailing segments cleanly.
func RenderLiveStatusLeft(m *Model, spinner string) string {
	phase := i18n.T("等待模型响应")
	if m.Team != nil && m.Team.Status == team.StatusRunning {
		phase = fmt.Sprintf(i18n.T("Colony 并行调度 (%d/%d)"), m.Team.DoneCount(), len(m.Team.Workers))
	} else if m.ActiveToolName != "" {
		phase = fmt.Sprintf(i18n.T("执行 %s"), m.ActiveToolName)
		if !m.ActiveToolStartedAt.IsZero() {
			if td := time.Since(m.ActiveToolStartedAt); td >= time.Second {
				phase += fmt.Sprintf(" (%s)", FormatDuration(td))
			}
		}
	} else if m.StreamAnswer != "" {
		phase = i18n.T("生成回复中")
	} else if m.StreamThought != "" {
		phase = i18n.T("深度思考中")
	}

	var first string
	if !m.TurnStartedAt.IsZero() {
		first = fmt.Sprintf(" \x1b[38;2;92;156;255m%s\x1b[0m \x1b[38;2;255;180;70m%s\x1b[0m \x1b[38;2;190;198;212m%s\x1b[0m",
			spinner, FormatDuration(time.Since(m.TurnStartedAt)), phase)
	} else {
		first = fmt.Sprintf(" \x1b[38;2;92;156;255m%s\x1b[0m \x1b[38;2;190;198;212m%s\x1b[0m", spinner, phase)
	}

	segs := []string{first}
	if len(m.Todos) > 0 {
		done := 0
		for _, it := range m.Todos {
			if it.Status == "done" {
				done++
			}
		}
		segs = append(segs, fmt.Sprintf("\x1b[38;2;64;214;178m%s\x1b[0m", fmt.Sprintf(i18n.T("%d/%d 任务"), done, len(m.Todos))))
	}
	segs = append(segs, "\x1b[90m"+i18n.T("Enter 纠偏 · Esc 中止本轮")+"\x1b[0m")
	return strings.Join(segs, " · ")
}

// CopyLatestAssistantReply writes the latest non-empty assistant reply to the
// system clipboard and records feedback in StatusNote.
func CopyLatestAssistantReply(m *Model) {
	reply := m.LatestAssistantReply()
	if reply == "" {
		m.StatusNote = i18n.T("当前没有可复制的助手回复")
		return
	}
	if err := writeClipboardText(reply); err != nil {
		m.StatusNote = err.Error()
		return
	}
	lines := PasteLineCount(strings.ReplaceAll(reply, "\r\n", "\n"))
	m.StatusNote = fmt.Sprintf(i18n.T("✓ 已复制最新回复（%d 行）"), lines)
}
