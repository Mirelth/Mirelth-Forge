package tui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
)

// diffLineKind classifies a unified-diff line for the colored review view.
type diffLineKind int

const (
	diffContext diffLineKind = iota
	diffAdd
	diffDel
	diffHunk
	diffMeta
	diffNoNewline
)

// narrowDiffWidth is the column budget below which the review view drops the
// background tint and keeps only foreground colors and +/- markers.
const narrowDiffWidth = 56

var diffMetaPrefixes = []string{
	"diff --git ",
	"index ",
	"old mode ",
	"new mode ",
	"new file mode ",
	"deleted file mode ",
	"similarity index ",
	"dissimilarity index ",
	"rename from ",
	"rename to ",
	"copy from ",
	"copy to ",
	"Binary files ",
	"GIT binary patch",
}

// ClassifyDiffLine maps one unified-diff line onto its rendering role.
func ClassifyDiffLine(line string) diffLineKind {
	switch {
	case strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---"):
		return diffMeta
	case strings.HasPrefix(line, "@@"):
		return diffHunk
	case strings.HasPrefix(line, "+"):
		return diffAdd
	case strings.HasPrefix(line, "-"):
		return diffDel
	}
	for _, p := range diffMetaPrefixes {
		if strings.HasPrefix(line, p) {
			return diffMeta
		}
	}
	if strings.HasPrefix(line, "\\") {
		return diffNoNewline
	}
	return diffContext
}

// DiffStats counts added and removed lines, ignoring file headers and metadata.
func DiffStats(body string) (added, removed int) {
	for _, line := range splitOutputLines(body) {
		switch ClassifyDiffLine(line) {
		case diffAdd:
			added++
		case diffDel:
			removed++
		}
	}
	return added, removed
}

// LooksLikeDiff reports whether body is a unified diff that warrants the
// review view. It requires hunk headers so ordinary prose, Markdown bullets and
// log lines starting with "-" are not mistaken for deletions.
func LooksLikeDiff(body string) bool {
	hunks, changes := 0, 0
	for _, line := range splitOutputLines(body) {
		switch ClassifyDiffLine(line) {
		case diffHunk:
			hunks++
		case diffAdd, diffDel:
			changes++
		}
	}
	return hunks > 0 && changes > 0
}

// LooksLikeDiffPreview is the looser check used for tool-approval previews,
// which are often a bare +/- excerpt without hunk headers. Every non-empty line
// must look like diff content, so a prose preview is never colorized as a diff.
func LooksLikeDiffPreview(body string) bool {
	lines := splitOutputLines(body)
	changes := 0
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		switch ClassifyDiffLine(line) {
		case diffAdd, diffDel:
			changes++
		case diffHunk, diffMeta, diffNoNewline:
		case diffContext:
			if !strings.HasPrefix(line, " ") {
				return false
			}
		}
	}
	return changes > 0
}

// RenderDiffLine colorizes a single unified-diff line. Narrow terminals get
// plain red/green/cyan foreground colors; wide terminals additionally get a
// subtle background tint for added and removed lines.
func RenderDiffLine(line string, width int) string {
	switch ClassifyDiffLine(line) {
	case diffMeta:
		return "\x1b[1;90m" + line + "\x1b[0m"
	case diffHunk:
		if width < narrowDiffWidth {
			return truncatePlain(line, width)
		}
		return "\x1b[1;36m" + line + "\x1b[0m"
	case diffAdd:
		if width < narrowDiffWidth {
			return "\x1b[32m" + line + "\x1b[0m"
		}
		return "\x1b[38;2;150;215;150;48;2;22;46;28m" + line + "\x1b[0m"
	case diffDel:
		if width < narrowDiffWidth {
			return "\x1b[31m" + line + "\x1b[0m"
		}
		return "\x1b[38;2;235;130;130;48;2;52;24;26m" + line + "\x1b[0m"
	case diffNoNewline:
		return "\x1b[90m" + line + "\x1b[0m"
	default:
		return "\x1b[38;2;150;158;172m" + line + "\x1b[0m"
	}
}

// RenderDiffView renders a whole unified diff for the review pane, wrapped to
// width, folding the body when expanded is false. Wide terminals include a
// line-number gutter, word/rune-level inline highlighting for paired +/- lines,
// and gap separators between non-contiguous hunks.
func RenderDiffView(body string, width int, expanded bool) []string {
	lines := splitOutputLines(body)
	if width < narrowDiffWidth {
		styled := make([]string, len(lines))
		for i, l := range lines {
			styled[i] = RenderDiffLine(l, width)
		}
		return foldStyledLines(styled, width, expanded)
	}

	// First pass: size line-number gutter from hunk ranges.
	maxNum := 0
	oldCur, newCur := 0, 0
	for _, l := range lines {
		switch ClassifyDiffLine(l) {
		case diffHunk:
			if os, ns, ok := parseHunkHeader(l); ok {
				oldCur, newCur = os, ns
				if os > maxNum {
					maxNum = os
				}
				if ns > maxNum {
					maxNum = ns
				}
			}
		case diffDel:
			if oldCur > maxNum {
				maxNum = oldCur
			}
			oldCur++
		case diffAdd:
			if newCur > maxNum {
				maxNum = newCur
			}
			newCur++
		case diffContext:
			if oldCur > maxNum {
				maxNum = oldCur
			}
			if newCur > maxNum {
				maxNum = newCur
			}
			oldCur++
			newCur++
		}
	}
	numW := max(3, len(strconv.Itoa(maxNum)))

	styled := make([]string, 0, len(lines)+4)
	oldLine, newLine := 0, 0
	prevOldEnd := 0
	hasPrevHunk := false
	hasHunk := false

	const (
		delBase = "\x1b[38;2;235;130;130;48;2;52;24;26m"
		delHi   = "\x1b[1;38;2;255;190;190;48;2;125;38;42m"
		addBase = "\x1b[38;2;150;215;150;48;2;22;46;28m"
		addHi   = "\x1b[1;38;2;195;255;195;48;2;38;105;52m"
	)

	gutterBlank := strings.Repeat(" ", numW+1)
	gutterDel := func(n int) string {
		if !hasHunk || n <= 0 {
			return gutterBlank
		}
		return fmt.Sprintf("\x1b[38;2;175;95;95m%*d \x1b[0m", numW, n)
	}
	gutterAdd := func(n int) string {
		if !hasHunk || n <= 0 {
			return gutterBlank
		}
		return fmt.Sprintf("\x1b[38;2;95;175;115m%*d \x1b[0m", numW, n)
	}
	gutterCtx := func(n int) string {
		if !hasHunk || n <= 0 {
			return gutterBlank
		}
		return fmt.Sprintf("\x1b[38;2;110;118;134m%*d \x1b[0m", numW, n)
	}

	renderInline := func(prefix, text string, start, end int, baseANSI, hiANSI string) string {
		if start < 0 || end <= start || end > len([]rune(text)) {
			return baseANSI + prefix + text + "\x1b[0m"
		}
		rs := []rune(text)
		return baseANSI + prefix + string(rs[:start]) + hiANSI + string(rs[start:end]) + baseANSI + string(rs[end:]) + "\x1b[0m"
	}

	for i := 0; i < len(lines); {
		l := lines[i]
		kind := ClassifyDiffLine(l)
		switch kind {
		case diffMeta:
			if strings.HasPrefix(l, "diff --git ") || strings.HasPrefix(l, "--- ") {
				hasPrevHunk = false
				hasHunk = false
			}
			styled = append(styled, "\x1b[1;90m"+l+"\x1b[0m")
			i++
		case diffHunk:
			if os, ns, ok := parseHunkHeader(l); ok {
				if hasPrevHunk && os > prevOldEnd {
					styled = append(styled, fmt.Sprintf(i18n.T("\x1b[38;2;110;118;134m  ⋯ %d 行未更改\x1b[0m"), os-prevOldEnd))
				}
				oldLine, newLine = os, ns
				prevOldEnd = os
				hasPrevHunk = true
				hasHunk = true
			}
			styled = append(styled, "\x1b[1;36m"+l+"\x1b[0m")
			i++
		case diffDel:
			delEnd := i
			for delEnd < len(lines) && ClassifyDiffLine(lines[delEnd]) == diffDel {
				delEnd++
			}
			addEnd := delEnd
			for addEnd < len(lines) && ClassifyDiffLine(lines[addEnd]) == diffAdd {
				addEnd++
			}
			delCount := delEnd - i
			addCount := addEnd - delEnd
			pairCount := min(delCount, addCount)
			if pairCount > 20 {
				pairCount = 20
			}
			delStyled := make([]string, delCount)
			addStyled := make([]string, addCount)
			for p := 0; p < pairCount; p++ {
				oldTxt := strings.TrimPrefix(lines[i+p], "-")
				newTxt := strings.TrimPrefix(lines[delEnd+p], "+")
				oS, oE, nS, nE, ok := inlineDiffBounds(oldTxt, newTxt)
				if ok {
					delStyled[p] = renderInline("-", oldTxt, oS, oE, delBase, delHi)
					addStyled[p] = renderInline("+", newTxt, nS, nE, addBase, addHi)
				} else {
					delStyled[p] = delBase + lines[i+p] + "\x1b[0m"
					addStyled[p] = addBase + lines[delEnd+p] + "\x1b[0m"
				}
			}
			for p := pairCount; p < delCount; p++ {
				delStyled[p] = delBase + lines[i+p] + "\x1b[0m"
			}
			for p := pairCount; p < addCount; p++ {
				addStyled[p] = addBase + lines[delEnd+p] + "\x1b[0m"
			}
			for p := 0; p < delCount; p++ {
				styled = append(styled, gutterDel(oldLine)+delStyled[p])
				oldLine++
				prevOldEnd = oldLine
			}
			for p := 0; p < addCount; p++ {
				styled = append(styled, gutterAdd(newLine)+addStyled[p])
				newLine++
			}
			i = addEnd
		case diffAdd:
			styled = append(styled, gutterAdd(newLine)+addBase+l+"\x1b[0m")
			newLine++
			i++
		case diffNoNewline:
			styled = append(styled, gutterBlank+"\x1b[90m"+l+"\x1b[0m")
			i++
		default:
			styled = append(styled, gutterCtx(newLine)+"\x1b[38;2;150;158;172m"+l+"\x1b[0m")
			oldLine++
			newLine++
			prevOldEnd = oldLine
			i++
		}
	}
	return foldStyledLines(styled, width, expanded)
}

func parseHunkHeader(line string) (oldStart, newStart int, ok bool) {
	if !strings.HasPrefix(line, "@@") {
		return 0, 0, false
	}
	rest := strings.TrimPrefix(line, "@@")
	endIdx := strings.Index(rest, "@@")
	if endIdx < 0 {
		return 0, 0, false
	}
	fields := strings.Fields(rest[:endIdx])
	if len(fields) < 2 {
		return 0, 0, false
	}
	parseStart := func(tok string, pfx string) (int, bool) {
		if !strings.HasPrefix(tok, pfx) {
			return 0, false
		}
		num := strings.SplitN(strings.TrimPrefix(tok, pfx), ",", 2)[0]
		v, err := strconv.Atoi(num)
		if err != nil || v < 0 {
			return 0, false
		}
		return v, true
	}
	os, ok1 := parseStart(fields[0], "-")
	ns, ok2 := parseStart(fields[1], "+")
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	return os, ns, true
}

// inlineDiffBounds finds the differing rune span between oldText and newText
// via longest common prefix and suffix. It returns ok=false when the lines share
// no context or when the changed span covers an entire line.
func inlineDiffBounds(oldText, newText string) (oldStart, oldEnd, newStart, newEnd int, ok bool) {
	or := []rune(oldText)
	nr := []rune(newText)
	prefix := 0
	for prefix < len(or) && prefix < len(nr) && or[prefix] == nr[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(or)-prefix && suffix < len(nr)-prefix && or[len(or)-1-suffix] == nr[len(nr)-1-suffix] {
		suffix++
	}
	if prefix+suffix == 0 {
		return 0, 0, 0, 0, false
	}
	oldStart, oldEnd = prefix, len(or)-suffix
	newStart, newEnd = prefix, len(nr)-suffix
	if oldEnd <= oldStart && newEnd <= newStart {
		return 0, 0, 0, 0, false
	}
	if (oldEnd-oldStart) >= len(or) && (newEnd-newStart) >= len(nr) {
		return 0, 0, 0, 0, false
	}
	return oldStart, oldEnd, newStart, newEnd, true
}

func truncatePlain(s string, width int) string {
	if width <= 0 {
		return ""
	}
	rs := []rune(s)
	if len(rs) <= width {
		return s
	}
	if width == 1 {
		return string(rs[:1])
	}
	return string(rs[:width-1]) + "…"
}
