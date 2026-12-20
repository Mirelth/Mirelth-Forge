package tui

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
)

// FormatOSC0Title formats an OSC 0 window/tab title sequence with control chars removed.
func FormatOSC0Title(title string) string {
	var b strings.Builder
	b.Grow(len(title))
	for _, r := range title {
		if r >= 0x20 && r != 0x7f {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	clean := strings.TrimSpace(b.String())
	if clean == "" {
		clean = "Forge"
	}
	return "\x1b]0;" + clean + "\x07"
}

// FormatOSC94Progress formats a Windows Terminal / Ghostty / WezTerm OSC 9;4
// taskbar progress sequence. state: 0=hidden, 1=normal, 2=error, 3=indeterminate, 4=warning.
func FormatOSC94Progress(state, pct int) string {
	if state < 0 || state > 4 {
		state = 0
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return fmt.Sprintf("\x1b]9;4;%d;%d\x07", state, pct)
}

// BuildTerminalTitleAndProgress derives the live tab title and taskbar progress
// state from the current TUI model.
func BuildTerminalTitleAndProgress(m *Model, meta HeaderMeta) (title string, progState, progPct int) {
	if m != nil && m.Modal != nil {
		return i18n.T("⚠ Forge · 等待授权"), 4, 0
	}
	if m != nil && m.Streaming {
		if m.ActiveToolName != "" {
			title = fmt.Sprintf("⠋ Forge · %s", m.ActiveToolName)
		} else {
			title = i18n.T("⠋ Forge · 推理中")
		}
		if len(m.Todos) > 0 {
			done := 0
			for _, it := range m.Todos {
				if it.Status == "done" {
					done++
				}
			}
			pct := (done * 100) / len(m.Todos)
			if pct < 5 {
				pct = 5
			}
			if pct > 99 {
				pct = 99
			}
			return title, 1, pct
		}
		return title, 3, 0
	}
	dir := strings.TrimSpace(filepath.Base(meta.Cwd))
	if dir == "" || dir == "." || dir == string(filepath.Separator) {
		return "Forge", 0, 0
	}
	return "Forge · " + dir, 0, 0
}

// WrapFileHyperlink wraps displayText in an OSC 8 file:// hyperlink when the
// referenced file exists on disk. Missing or empty targets return displayText unchanged.
func WrapFileHyperlink(displayText, cwd, relOrAbs string) string {
	target := strings.TrimSpace(relOrAbs)
	if target == "" || displayText == "" {
		return displayText
	}
	if !filepath.IsAbs(target) && strings.TrimSpace(cwd) != "" {
		target = filepath.Join(cwd, target)
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		return displayText
	}
	info, err := statFile(abs)
	if err != nil || info == nil {
		return displayText
	}
	slashed := filepath.ToSlash(abs)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	uri := "file://" + strings.ReplaceAll(slashed, " ", "%20")
	return "\x1b]8;;" + uri + "\x1b\\" + displayText + "\x1b]8;;\x1b\\"
}
