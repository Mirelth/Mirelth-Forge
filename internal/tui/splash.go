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
	introMaxFrames = 24
	narrowBannerW  = 72
)

type colorLevel int

const (
	colorNone colorLevel = iota
	colorBasic
	colorTrue
)

// detectColorLevel respects NO_COLOR (https://no-color.org) and prefers
// Windows Terminal TrueColor even when an ancestor shell sets TERM=dumb.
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

// 12x16 double-resolution pixel grid rendered into 6 terminal rows using
// Unicode half-blocks (▀ / ▄ / █) for near-square, crisp geometry.
// '#' forms the beveled Forge "F" emblem; '*' forms the electric cyan spark.
var forgeLogoHiRes = []string{
	"   #############",
	"  ##############",
	"  ####          ",
	"  ####          ",
	"  ####          ",
	"  ###########   ",
	"  ##########    ",
	"  ####      *   ",
	"  ####     ***  ",
	"  ####      *   ",
	"  ####          ",
	"  ###           ",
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

// pixelVisible reports whether pixel (py, px) is forged yet and whether it is
// on the hot leading edge during stage 1 of the startup animation.
func pixelReveal(py, px, frame int, active bool) (visible, leading bool) {
	if !active || frame > 8 {
		return true, false
	}
	diag := (py + px) / 2
	threshold := frame + 1
	if diag > threshold {
		return false, false
	}
	return true, diag >= threshold-1
}

// logoPixelColor computes the TrueColor value for one pixel in forgeLogoHiRes:
//   - '#' uses a warm Molten Ember gradient (gold -> forge orange -> crimson).
//   - '*' uses an Electric Cyan-Blue gradient matching the Forge CLI title.
func logoPixelColor(ch byte, py, px, frame int, active, leading bool) rgb {
	var base rgb
	if ch == '*' {
		t := float64(py-7)/2.0*0.6 + float64(px-11)/2.0*0.4
		base = lerpRGB(rgb{110, 232, 255}, rgb{79, 146, 255}, t)
		// Stage 3 (frames 18..23): cyan spark pulse.
		if active && frame >= 18 && frame < introMaxFrames {
			dist := frame - 20
			if dist < 0 {
				dist = -dist
			}
			switch dist {
			case 0:
				base = lerpRGB(base, rgb{240, 252, 255}, 0.78)
			case 1:
				base = lerpRGB(base, rgb{210, 245, 255}, 0.48)
			case 2:
				base = lerpRGB(base, rgb{180, 235, 255}, 0.22)
			}
		}
	} else {
		stops := []rgb{
			{255, 206, 94}, // molten gold
			{255, 118, 66}, // forge orange
			{214, 62, 108}, // deep crimson
		}
		t := (float64(py)/11.0)*0.72 + (float64(px)/15.0)*0.28
		if t < 0 {
			t = 0
		}
		if t > 1 {
			t = 1
		}
		if t < 0.5 {
			base = lerpRGB(stops[0], stops[1], t*2.0)
		} else {
			base = lerpRGB(stops[1], stops[2], (t-0.5)*2.0)
		}
	}

	if leading {
		return lerpRGB(base, rgb{255, 248, 220}, 0.72)
	}
	// Stage 2 (frames 9..17): diagonal specular shimmer across the emblem.
	if active && frame >= 9 && frame <= 17 {
		diag := (py + px) / 2
		wavePos := (frame - 9) * 2
		dist := diag - wavePos
		if dist < 0 {
			dist = -dist
		}
		if dist == 0 {
			base = lerpRGB(base, rgb{255, 248, 230}, 0.52)
		} else if dist == 1 {
			base = lerpRGB(base, rgb{255, 236, 200}, 0.24)
		}
	}
	return base
}

func basicPixelColorCode(ch byte, py int) string {
	if ch == '*' {
		return "\x1b[96m" // bright cyan spark
	}
	switch {
	case py < 4:
		return "\x1b[93m" // bright yellow/gold
	case py < 8:
		return "\x1b[33m" // amber/orange
	default:
		return "\x1b[31m" // crimson
	}
}

func renderHalfBlockPair(lvl colorLevel, topCh, botCh byte, topY, px, frame int, animating bool) string {
	topOn := topCh == '#' || topCh == '*'
	botOn := botCh == '#' || botCh == '*'
	var topLead, botLead bool
	if topOn {
		topOn, topLead = pixelReveal(topY, px, frame, animating)
	}
	if botOn {
		botOn, botLead = pixelReveal(topY+1, px, frame, animating)
	}
	if !topOn && !botOn {
		return " "
	}

	switch lvl {
	case colorNone:
		if (topOn && topCh == '#') || (botOn && botCh == '#') {
			return "#"
		}
		return "*"
	case colorBasic:
		if topOn && botOn {
			tc := basicPixelColorCode(topCh, topY)
			bc := basicPixelColorCode(botCh, topY+1)
			if tc == bc {
				return tc + "█\x1b[0m"
			}
			return tc + "▀\x1b[0m"
		}
		if topOn {
			return basicPixelColorCode(topCh, topY) + "▀\x1b[0m"
		}
		return basicPixelColorCode(botCh, topY+1) + "▄\x1b[0m"
	default:
		if topOn && botOn {
			tc := logoPixelColor(topCh, topY, px, frame, animating, topLead)
			bc := logoPixelColor(botCh, topY+1, px, frame, animating, botLead)
			if tc == bc {
				return fmt.Sprintf("\x1b[38;2;%d;%d;%dm█\x1b[0m", tc.r, tc.g, tc.b)
			}
			return fmt.Sprintf("\x1b[38;2;%d;%d;%d;48;2;%d;%d;%dm▀\x1b[0m", tc.r, tc.g, tc.b, bc.r, bc.g, bc.b)
		}
		if topOn {
			tc := logoPixelColor(topCh, topY, px, frame, animating, topLead)
			return fmt.Sprintf("\x1b[38;2;%d;%d;%dm▀\x1b[0m", tc.r, tc.g, tc.b)
		}
		bc := logoPixelColor(botCh, topY+1, px, frame, animating, botLead)
		return fmt.Sprintf("\x1b[38;2;%d;%d;%dm▄\x1b[0m", bc.r, bc.g, bc.b)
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

// renderHeroBanner builds the top hero header: a crisp double-resolution
// half-block Forge emblem on the left, a subtle vertical divider, and concise
// environment metadata on the right. Degrades cleanly on narrow terminals
// (< 72 cols) and NO_COLOR / non-TrueColor terminals.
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

	maxMetaW := max(24, width-24)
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

	sep := styleBannerText(lvl, "  \x1b[38;2;68;74;88m│\x1b[0m  ", "  |  ")
	if lvl == colorBasic {
		sep = "  \x1b[90m│\x1b[0m  "
	}

	rows := len(forgeLogoHiRes) / 2
	colW := len(forgeLogoHiRes[0])
	out := make([]string, 0, rows)
	for r := 0; r < rows; r++ {
		topRow := forgeLogoHiRes[r*2]
		botRow := forgeLogoHiRes[r*2+1]
		var lb strings.Builder
		for c := 0; c < colW; c++ {
			lb.WriteString(renderHalfBlockPair(lvl, topRow[c], botRow[c], r*2, c, frame, animating))
		}

		metaText := ""
		if r < len(infoLines) {
			revealStart := 6 + r*2
			if animating && frame < revealStart {
				metaText = ""
			} else if animating && frame <= revealStart+1 {
				plain := StripANSI(infoLines[r])
				metaText = styleBannerText(lvl, "\x1b[90m"+plain+"\x1b[0m", plain)
			} else {
				metaText = infoLines[r]
			}
		} else if r == 4 {
			if animating && frame < 18 {
				sp := spinnerFrames[frame%len(spinnerFrames)]
				initPlain := fmt.Sprintf(i18n.T("%s 正在初始化 Mirelth-Synth v8.0 运行时..."), sp)
				metaText = styleBannerText(lvl, fmt.Sprintf(i18n.T("\x1b[38;2;79;146;255m%s\x1b[0m \x1b[90m正在初始化 Mirelth-Synth v8.0 运行时...\x1b[0m"), sp), initPlain)
			} else {
				metaText = statusStyled
			}
		}
		if metaText != "" {
			out = append(out, lb.String()+sep+metaText)
		} else {
			out = append(out, lb.String())
		}
	}
	return out
}
