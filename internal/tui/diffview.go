package tui

import "strings"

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
// width, folding the body when expanded is false.
func RenderDiffView(body string, width int, expanded bool) []string {
	lines := splitOutputLines(body)
	styled := make([]string, len(lines))
	for i, l := range lines {
		styled[i] = RenderDiffLine(l, width)
	}
	return foldStyledLines(styled, width, expanded)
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
