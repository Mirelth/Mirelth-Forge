package tui

import (
	"fmt"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/team"
)

// RenderColonyDrawer renders a compact, live status drawer for active and
// recent Colony subagents alongside the latest direct board messages.
func RenderColonyDrawer(snap team.BoardSnapshot, width int) string {
	if len(snap.Workers) == 0 && len(snap.Messages) == 0 {
		return ""
	}
	if width <= 0 {
		width = 80
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Colony · active %d · done %d / %d",
		snap.ActiveCount(), snap.DoneCount(), len(snap.Workers))
	if snap.Goal != "" {
		fmt.Fprintf(&sb, " · %s", snap.Goal)
	}
	for _, w := range snap.Workers {
		sb.WriteByte('\n')
		detail := ""
		if strings.TrimSpace(w.Summary) != "" {
			s := strings.ReplaceAll(strings.TrimSpace(w.Summary), "\n", " ")
			if len([]rune(s)) > 48 {
				s = string([]rune(s)[:48]) + "…"
			}
			detail = " — " + s
		} else if len(w.ChangedFiles) > 0 {
			detail = fmt.Sprintf(" [%d files]", len(w.ChangedFiles))
		} else if strings.TrimSpace(w.Task) != "" {
			t := strings.ReplaceAll(strings.TrimSpace(w.Task), "\n", " ")
			if len([]rune(t)) > 48 {
				t = string([]rune(t)[:48]) + "…"
			}
			detail = " — " + t
		}
		fmt.Fprintf(&sb, "  - %s %s %s%s", PadRight(w.Name, 14), PadRight(w.Role, 10), w.Status, detail)
	}
	if n := len(snap.Messages); n > 0 {
		start := 0
		if n > 3 {
			start = n - 3
		}
		sb.WriteString("\n  Messages:")
		for _, m := range snap.Messages[start:] {
			text := strings.ReplaceAll(strings.TrimSpace(m.Content), "\n", " ")
			if len([]rune(text)) > 72 {
				text = string([]rune(text)[:72]) + "…"
			}
			fmt.Fprintf(&sb, "\n    [%s -> %s] %s", m.From, m.To, text)
		}
	}
	lines := strings.Split(sb.String(), "\n")
	for i := range lines {
		lines[i] = TruncateVisual(lines[i], max(20, width))
	}
	return strings.Join(lines, "\n")
}

// formatToolDeltaStatus builds a concise one-line TUI status preview from a
// live ToolCallDelta event.
func formatToolDeltaStatus(name, detail string) string {
	d := strings.ReplaceAll(strings.TrimSpace(detail), "\n", " ")
	name = strings.TrimSpace(name)
	if name == "" && d == "" {
		return ""
	}
	if r := []rune(d); len(r) > 60 {
		d = string(r[:60]) + "…"
	}
	if name != "" && d != "" {
		return "⏳ " + name + " " + d
	}
	if name != "" {
		return "⏳ " + name
	}
	return "⏳ " + d
}
