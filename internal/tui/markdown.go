package tui

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	inlineCodeRe = regexp.MustCompile("`([^`\n]+)`")
	boldTextRe   = regexp.MustCompile(`\*\*([^\*\n]+)\*\*`)
)

// RenderMarkdown converts assistant Markdown into ANSI-colored, width-wrapped lines,
// supporting multi-language syntax highlighting and Unicode-bordered Markdown tables.
func RenderMarkdown(md string, width int) []string {
	if width < 20 {
		width = 20
	}
	md = strings.ReplaceAll(md, "\r\n", "\n")
	rawLines := strings.Split(md, "\n")

	var rendered []string
	inCode := false
	codeLang := ""

	for idx := 0; idx < len(rawLines); idx++ {
		line := rawLines[idx]
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "```") {
			if !inCode {
				inCode = true
				codeLang = strings.TrimSpace(strings.TrimPrefix(trim, "```"))
				label := "code"
				if codeLang != "" {
					label = codeLang
				}
				border := fmt.Sprintf("\x1b[90m┌─ \x1b[36m%s\x1b[90m %s\x1b[0m",
					label, strings.Repeat("─", max(4, width-len(label)-6)))
				rendered = append(rendered, TruncateVisual(border, width))
			} else {
				inCode = false
				codeLang = ""
				rendered = append(rendered, TruncateVisual("\x1b[90m└"+strings.Repeat("─", max(6, width-2))+"\x1b[0m", width))
			}
			continue
		}

		if inCode {
			styled := HighlightCodeLine(line, codeLang)
			for _, wline := range WrapText(styled, max(10, width-2)) {
				rendered = append(rendered, "\x1b[90m│ \x1b[0m"+wline)
			}
			continue
		}

		// Markdown table detection: header row + separator row (e.g. | --- | --- |)
		if isTableRow(trim) && idx+1 < len(rawLines) && isTableSeparator(strings.TrimSpace(rawLines[idx+1])) {
			var tableRows [][]string
			tableRows = append(tableRows, parseTableCells(trim))
			j := idx + 2
			for j < len(rawLines) && isTableRow(strings.TrimSpace(rawLines[j])) {
				tableRows = append(tableRows, parseTableCells(strings.TrimSpace(rawLines[j])))
				j++
			}
			rendered = append(rendered, renderMarkdownTable(tableRows, width)...)
			idx = j - 1
			continue
		}

		// Headings
		if strings.HasPrefix(trim, "### ") || strings.HasPrefix(trim, "## ") || strings.HasPrefix(trim, "# ") {
			title := strings.TrimLeft(trim, "# ")
			styled := "\x1b[1;36m" + styleInline(title) + "\x1b[0m"
			rendered = append(rendered, WrapText(styled, width)...)
			continue
		}

		// Horizontal rule
		if trim == "---" || trim == "***" {
			rendered = append(rendered, "\x1b[90m"+strings.Repeat("─", max(6, width-2))+"\x1b[0m")
			continue
		}

		// Blockquote
		if strings.HasPrefix(trim, "> ") {
			body := styleInline(strings.TrimPrefix(trim, "> "))
			for _, wline := range WrapText("\x1b[90m│ \x1b[37m"+body+"\x1b[0m", width) {
				rendered = append(rendered, wline)
			}
			continue
		}

		// Unordered bullet
		if strings.HasPrefix(trim, "- ") || strings.HasPrefix(trim, "* ") {
			indent := len(line) - len(strings.TrimLeft(line, " "))
			prefix := strings.Repeat(" ", indent) + "\x1b[36m•\x1b[0m "
			body := styleInline(trim[2:])
			rendered = append(rendered, WrapText(prefix+body, width)...)
			continue
		}

		if trim == "" {
			rendered = append(rendered, "")
			continue
		}

		rendered = append(rendered, WrapText(styleInline(line), width)...)
	}

	if inCode {
		rendered = append(rendered, TruncateVisual("\x1b[90m└"+strings.Repeat("─", max(6, width-2))+"\x1b[0m", width))
	}
	return rendered
}

func isTableRow(trim string) bool {
	return strings.HasPrefix(trim, "|") && strings.Contains(trim[1:], "|")
}

func isTableSeparator(trim string) bool {
	if !isTableRow(trim) {
		return false
	}
	cells := parseTableCells(trim)
	if len(cells) == 0 {
		return false
	}
	for _, c := range cells {
		c = strings.Trim(strings.TrimSpace(c), ":")
		if c == "" || strings.Trim(c, "-") != "" {
			return false
		}
	}
	return true
}

func parseTableCells(trim string) []string {
	s := strings.TrimPrefix(trim, "|")
	s = strings.TrimSuffix(s, "|")
	parts := strings.Split(s, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func renderMarkdownTable(rows [][]string, maxWidth int) []string {
	cols := 0
	for _, r := range rows {
		if len(r) > cols {
			cols = len(r)
		}
	}
	if cols == 0 {
		return nil
	}
	widths := make([]int, cols)
	for _, r := range rows {
		for c := 0; c < cols; c++ {
			cell := ""
			if c < len(r) {
				cell = r[c]
			}
			if w := DisplayWidth(cell); w > widths[c] {
				widths[c] = w
			}
		}
	}
	// Shrink widest columns proportionally if total exceeds terminal width
	totalW := cols*3 + 1
	for _, w := range widths {
		totalW += w
	}
	for totalW > maxWidth {
		maxIdx := 0
		for i := 1; i < cols; i++ {
			if widths[i] > widths[maxIdx] {
				maxIdx = i
			}
		}
		if widths[maxIdx] <= 4 {
			break
		}
		widths[maxIdx]--
		totalW--
	}

	buildBorder := func(left, mid, right string) string {
		var b strings.Builder
		b.WriteString("\x1b[90m" + left)
		for i, w := range widths {
			b.WriteString(strings.Repeat("─", w+2))
			if i < cols-1 {
				b.WriteString(mid)
			}
		}
		b.WriteString(right + "\x1b[0m")
		return TruncateVisual(b.String(), maxWidth)
	}

	var out []string
	out = append(out, buildBorder("┌", "┬", "┐"))
	for rIdx, r := range rows {
		var row strings.Builder
		row.WriteString("\x1b[90m│\x1b[0m")
		for c := 0; c < cols; c++ {
			cell := ""
			if c < len(r) {
				cell = r[c]
			}
			vis := TruncateVisual(cell, widths[c])
			pad := max(0, widths[c]-DisplayWidth(vis))
			if rIdx == 0 {
				row.WriteString(" \x1b[1;36m" + vis + "\x1b[0m" + strings.Repeat(" ", pad) + " \x1b[90m│\x1b[0m")
			} else {
				row.WriteString(" " + styleInline(vis) + strings.Repeat(" ", pad) + " \x1b[90m│\x1b[0m")
			}
		}
		out = append(out, TruncateVisual(row.String(), maxWidth))
		if rIdx == 0 {
			out = append(out, buildBorder("├", "┼", "┤"))
		}
	}
	out = append(out, buildBorder("└", "┴", "┘"))
	return out
}

func styleInline(s string) string {
	s = inlineCodeRe.ReplaceAllString(s, "\x1b[33m`$1`\x1b[0m")
	s = boldTextRe.ReplaceAllString(s, "\x1b[1m$1\x1b[0m")
	return s
}
