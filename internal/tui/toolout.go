package tui

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
)

const (
	// toolFoldHeadLines/toolFoldTailLines are the context kept when a long tool
	// output is collapsed: the summary line plus the first and last few lines.
	toolFoldHeadLines = 4
	toolFoldTailLines = 4
	// toolFoldThreshold is the shortest body that gets folded by default.
	toolFoldThreshold = 10
	// toolExpandedMaxLines bounds the transcript cost of one expanded output.
	toolExpandedMaxLines = 400
	// toolBodyMaxBytes bounds what a single tool result can store in the model.
	toolBodyMaxBytes = 48 << 10
	// toolLiveMaxLines bounds the live streaming preview of one tool call.
	toolLiveMaxLines = 120
)

type foldedOutput struct {
	Head    []string
	Tail    []string
	Omitted int
}

// splitOutputLines normalizes CRLF output and drops trailing blank lines.
func splitOutputLines(body string) []string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.TrimRight(body, "\n")
	if body == "" {
		return nil
	}
	return strings.Split(body, "\n")
}

// FoldToolOutput keeps head and tail lines and reports how many were elided.
// Bodies that already fit within head+tail are returned unchanged.
func FoldToolOutput(lines []string, head, tail int) foldedOutput {
	if head < 0 {
		head = 0
	}
	if tail < 0 {
		tail = 0
	}
	if len(lines) <= head+tail {
		return foldedOutput{Head: append([]string(nil), lines...)}
	}
	return foldedOutput{
		Head:    append([]string(nil), lines[:head]...),
		Tail:    append([]string(nil), lines[len(lines)-tail:]...),
		Omitted: len(lines) - head - tail,
	}
}

// foldStyledLines turns already-styled diff/plain lines into display lines.
// Collapsed bodies keep head+tail context; expanded bodies are capped at
// toolExpandedMaxLines so one runaway output cannot stall the transcript.
func foldStyledLines(styled []string, width int, expanded bool) []string {
	wrapWidth := max(8, width)
	out := make([]string, 0, len(styled))
	wrap := func(s string) {
		out = append(out, WrapText(s, wrapWidth)...)
	}

	if !expanded && len(styled) > toolFoldThreshold {
		folded := FoldToolOutput(styled, toolFoldHeadLines, toolFoldTailLines)
		for _, l := range folded.Head {
			wrap(l)
		}
		wrap(fmt.Sprintf(i18n.T("\x1b[38;2;255;180;70m⋯ 已折叠 %d 行（Ctrl+O 展开）\x1b[0m"), folded.Omitted))
		for _, l := range folded.Tail {
			wrap(l)
		}
		return out
	}

	limit := len(styled)
	if expanded && limit > toolExpandedMaxLines {
		limit = toolExpandedMaxLines
	}
	for _, l := range styled[:limit] {
		wrap(l)
	}
	if limit < len(styled) {
		wrap(fmt.Sprintf(i18n.T("\x1b[90m⋯ 其余 %d 行未显示（单次展开上限 %d 行）\x1b[0m"), len(styled)-limit, limit))
	}
	return out
}

// ToolOutputSummary describes a tool body for the transcript header, e.g.
// "42 行 · +12 −3" for diffs. Empty bodies produce an empty summary.
func ToolOutputSummary(body string) string {
	lines := splitOutputLines(body)
	if len(lines) == 0 {
		return ""
	}
	parts := []string{fmt.Sprintf(i18n.T("%d 行"), len(lines))}
	if LooksLikeDiff(body) {
		added, removed := DiffStats(body)
		parts = append(parts, fmt.Sprintf("\x1b[32m+%d\x1b[0m \x1b[31m−%d\x1b[0m", added, removed))
	}
	return strings.Join(parts, " · ")
}

// ClampToolBody bounds the body kept in memory for one tool result while
// preserving its head and tail for the folded view.
func ClampToolBody(body string) string {
	if len(body) <= toolBodyMaxBytes {
		return body
	}
	head := toolBodyMaxBytes * 2 / 3
	tail := toolBodyMaxBytes - head
	cutHead := utf8BoundaryBack(body, head)
	cutTail := utf8BoundaryForward(body, len(body)-tail)
	return body[:cutHead] + "\n⋯（中间内容已省略以控制内存）⋯\n" + body[cutTail:]
}

func utf8BoundaryBack(s string, i int) int {
	if i > len(s) {
		i = len(s)
	}
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

func utf8BoundaryForward(s string, i int) int {
	if i < 0 {
		i = 0
	}
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return i
}
