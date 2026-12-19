package tui

import (
	"fmt"
	"os"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	forgeversion "github.com/Mirelth/Mirelth-Forge/internal/version"
)

const (
	introMaxFrames = 14
	narrowBannerW  = 72
)

type colorLevel int

const (
	colorNone colorLevel = iota
	colorBasic
	colorTrue
)

// detectColorLevel respects NO_COLOR (https://no-color.org) and degrades
// cleanly on dumb or legacy 16-color terminals while defaulting to TrueColor on
// modern terminal emulators.
func detectColorLevel() colorLevel {
	if strings.TrimSpace(os.Getenv("NO_COLOR")) != "" {
		return colorNone
	}
	if strings.TrimSpace(os.Getenv("WT_SESSION")) != "" {
		return colorTrue
	}
	ct := strings.ToLower(strings.TrimSpace(os.Getenv("COLORTERM")))
	if ct == "truecolor" || ct == "24bit" {
		return colorTrue
	}
	term := strings.ToLower(strings.TrimSpace(os.Getenv("TERM")))
	if term == "dumb" {
		return colorNone
	}
	if ct == "16color" || ct == "basic" {
		return colorBasic
	}
	switch term {
	case "vt100", "vt220", "ansi", "linux", "cons25", "xterm":
		if os.Getenv("WT_SESSION") == "" && os.Getenv("TERM_PROGRAM") == "" {
			return colorBasic
		}
	}
	return colorTrue
}

// 6x9 pixel grid for the Forge emblem ("F" anvil + glowing forge spark).
// Each '#' renders as two full-block cells ("██") in TrueColor or basic ANSI fallback.
var forgeLogoGrid = []string{
	"  #######",
	" ########",
	" ###     ",
	" ####### ",
	" ###   ##",
	" ###     ",
}

type rgb struct{ r, g, b int }

func lerpRGB(a, b rgb, t float64) rgb {
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	return rgb{
		r: int(float64(a.r) + float64(b.r-a.r)*t),
		g: int(float64(a.g) + float64(b.g-a.g)*t),
		b: int(float64(a.b) + float64(b.b-a.b)*t),
	}
}

// logoColor computes a smooth warm-forge-to-electric-blue TrueColor gradient
// across the emblem, with an optional diagonal shimmer pulse during startup.
func logoColor(row, col, frame int, active bool) rgb {
	stops := []rgb{
		{255, 162, 54}, // amber gold
		{255, 96, 118}, // coral rose
		{64, 214, 178}, // forge teal
		{79, 146, 255}, // electric blue
	}
	t := (float64(row)*0.75 + float64(col)*0.28) / 6.2
	if t < 0 {
		t = 0
	}
	if t > 1 {
		t = 1
	}
	scaled := t * float64(len(stops)-1)
	idx := int(scaled)
	if idx >= len(stops)-1 {
		idx = len(stops) - 2
	}
	base := lerpRGB(stops[idx], stops[idx+1], scaled-float64(idx))

	if active && frame >= 6 {
		diag := row + col
		wavePos := (frame - 6) * 2
		dist := diag - wavePos
		if dist < 0 {
			dist = -dist
		}
		if dist <= 1 {
			boost := 0.55
			if dist == 1 {
				boost = 0.25
			}
			base = lerpRGB(base, rgb{255, 255, 255}, boost)
		}
	}
	return base
}

func basicRowColorCode(row int) string {
	switch row {
	case 0, 1:
		return "\x1b[33m" // yellow/amber
	case 2, 3:
		return "\x1b[36m" // cyan
	default:
		return "\x1b[34m" // blue
	}
}

func renderBlockCell(lvl colorLevel, row int, col rgb) string {
	switch lvl {
	case colorNone:
		return "##"
	case colorBasic:
		return basicRowColorCode(row) + "██\x1b[0m"
	default:
		return fmt.Sprintf("\x1b[38;2;%d;%d;%dm██\x1b[0m", col.r, col.g, col.b)
	}
}

func styleBannerText(lvl colorLevel, styled, plain string) string {
	if lvl == colorNone {
		return plain
	}
	return styled
}

func clipDisplayWidth(s string, maxW int) string {
	if maxW <= 0 || DisplayWidth(s) <= maxW {
		return s
	}
	var sb strings.Builder
	w := 0
	for _, r := range s {
		rw := RuneWidth(r)
		if w+rw+1 > maxW {
			sb.WriteRune('…')
			break
		}
		sb.WriteRune(r)
		w += rw
	}
	return sb.String()
}

// renderHeroBanner builds the agy-inspired top hero header: a 6-row pixel emblem
// on the left paired with concise environment metadata on the right, gracefully
// adapting to narrow terminals (< 72 cols) and NO_COLOR / non-TrueColor terminals.
func renderHeroBanner(meta HeaderMeta, width int, frame int, animating bool) []string {
	lvl := detectColorLevel()
	ver := meta.Version
	if ver == "" {
		ver = forgeversion.Get()
	}
	thinking := meta.ThinkingEffort
	if thinking == "" {
		thinking = config.ThinkingMedium
	}
	ctxLabel := config.FormatContextLength(meta.ContextLength)

	endpointLine := meta.BaseURL
	if meta.Provider == "demo" || meta.Provider == "mock" {
		endpointLine = i18n.T("Demo 离线演示模式 · 输入 /setup 配置真实模型")
	} else if endpointLine == "" {
		endpointLine = i18n.T("默认接口地址")
	} else if !meta.HasAPIKey && meta.Provider != "ollama" {
		endpointLine = endpointLine + i18n.T(" (未配置 API Key)")
	}

	cwdDisp := strings.ReplaceAll(meta.Cwd, `\`, `/`)
	sbKind := string(security.DetectSandbox())

	// Compact 2-line fallback for narrow terminals (< 72 columns) so lines never wrap.
	if width > 0 && width < narrowBannerW {
		maxW := max(20, width-2)
		line1Plain := clipDisplayWidth(fmt.Sprintf("Forge CLI %s · %s/%s (%s)", ver, meta.Provider, meta.Model, ctxLabel), maxW)
		line2Plain := clipDisplayWidth(fmt.Sprintf("%s [%s · snap:%d · sb:%s]", cwdDisp, meta.Branch, meta.Snapshots, sbKind), maxW)
		return []string{
			styleBannerText(lvl, "\x1b[1;36m"+line1Plain+"\x1b[0m", line1Plain),
			styleBannerText(lvl, "\x1b[90m"+line2Plain+"\x1b[0m", line2Plain),
		}
	}

	maxMetaW := max(24, width-26)
	if DisplayWidth(cwdDisp) > maxMetaW {
		rs := []rune(cwdDisp)
		if len(rs) > maxMetaW-2 {
			cwdDisp = "…" + string(rs[len(rs)-(maxMetaW-2):])
		}
	}

	infoLines := []string{
		styleBannerText(lvl,
			fmt.Sprintf("\x1b[1;38;2;92;156;255mForge CLI %s\x1b[0m \x1b[38;2;120;128;145m· Mirelth-Synth v8.0\x1b[0m", ver),
			fmt.Sprintf("Forge CLI %s · Mirelth-Synth v8.0", ver)),
		styleBannerText(lvl,
			fmt.Sprintf("\x1b[38;2;175;182;196m%s · %s\x1b[0m", meta.Provider, endpointLine),
			fmt.Sprintf("%s · %s", meta.Provider, endpointLine)),
		styleBannerText(lvl,
			fmt.Sprintf("\x1b[38;2;215;222;235m%s\x1b[0m \x1b[38;2;140;148;164m(thinking: %s · ctx: %s)\x1b[0m", meta.Model, thinking, ctxLabel),
			fmt.Sprintf("%s (thinking: %s · ctx: %s)", meta.Model, thinking, ctxLabel)),
		styleBannerText(lvl,
			fmt.Sprintf("\x1b[38;2;125;133;148m%s  [⎇ %s · ◆ %d]\x1b[0m", cwdDisp, meta.Branch, meta.Snapshots),
			fmt.Sprintf("%s  [%s · snap:%d]", cwdDisp, meta.Branch, meta.Snapshots)),
	}
	statusPlain := fmt.Sprintf("Sandbox:%s · Audit:ON · Prompt:%s", sbKind, runtime.PromptVersion)
	statusStyled := styleBannerText(lvl, "\x1b[38;2;64;214;178m●\x1b[0m \x1b[90m"+statusPlain+"\x1b[0m", "* "+statusPlain)

	out := make([]string, 0, len(forgeLogoGrid)+1)
	for r, rowStr := range forgeLogoGrid {
		var lb strings.Builder
		for c, ch := range rowStr {
			if ch != '#' {
				lb.WriteString("  ")
				continue
			}
			if animating && frame < 7 {
				revealDiag := r + c/2
				if revealDiag > frame+1 {
					lb.WriteString("  ")
					continue
				}
			}
			col := logoColor(r, c, frame, animating)
			lb.WriteString(renderBlockCell(lvl, r, col))
		}

		metaText := ""
		if r < len(infoLines) {
			if animating && frame < r+2 {
				metaText = ""
			} else if animating && frame == r+2 {
				metaText = styleBannerText(lvl, "\x1b[90m"+StripANSI(infoLines[r])+"\x1b[0m", StripANSI(infoLines[r]))
			} else {
				metaText = infoLines[r]
			}
		} else if r == 4 {
			if animating {
				sp := spinnerFrames[frame%len(spinnerFrames)]
				initPlain := fmt.Sprintf(i18n.T("%s 正在初始化 Mirelth-Synth v8.0 运行时..."), sp)
				metaText = styleBannerText(lvl, fmt.Sprintf(i18n.T("\x1b[38;2;79;146;255m%s\x1b[0m \x1b[90m正在初始化 Mirelth-Synth v8.0 运行时...\x1b[0m"), sp), initPlain)
			} else {
				metaText = statusStyled
			}
		}
		if metaText != "" {
			out = append(out, lb.String()+"    "+metaText)
		} else {
			out = append(out, lb.String())
		}
	}
	return out
}
