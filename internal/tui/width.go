package tui

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var ansiRegexp = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

// StripANSI removes ANSI CSI escape sequences from s.
func StripANSI(s string) string {
	return ansiRegexp.ReplaceAllString(s, "")
}

// RuneWidth returns the terminal column width of r (0, 1, or 2).
func RuneWidth(r rune) int {
	if r == 0 || r < 0x20 || r == 0x7f {
		return 0
	}
	if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) {
		return 0
	}
	if isWideRune(r) {
		return 2
	}
	return 1
}

func isWideRune(r rune) bool {
	switch {
	case r >= 0x1100 && r <= 0x115F: // Hangul Jamo init. consonants
		return true
	case r == 0x2329 || r == 0x232A || r == 0x23F1 || r == 0x23F3 || r == 0x26A1 || r == 0x26D4:
		return true
	case r >= 0x2E80 && r <= 0x303E: // CJK Radicals..Symbols
		return true
	case r >= 0x3040 && r <= 0xA4CF: // Hiragana, Katakana, CJK Unified, Yi
		return true
	case r >= 0xAC00 && r <= 0xD7A3: // Hangul Syllables
		return true
	case r >= 0xF900 && r <= 0xFAFF: // CJK Compatibility Ideographs
		return true
	case r >= 0xFE10 && r <= 0xFE19: // Vertical forms
		return true
	case r >= 0xFE30 && r <= 0xFE6F: // CJK Compatibility Forms
		return true
	case r >= 0xFF00 && r <= 0xFF60: // Fullwidth ASCII variants
		return true
	case r >= 0xFFE0 && r <= 0xFFE6: // Fullwidth symbols
		return true
	case r >= 0x1F300 && r <= 0x1FAFF: // Emoji / Symbols
		return true
	case r >= 0x20000 && r <= 0x3FFFD: // CJK Extensions
		return true
	default:
		return false
	}
}

// DisplayWidth returns the visible column width of s, ignoring ANSI CSI sequences.
func DisplayWidth(s string) int {
	w := 0
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			if loc := ansiRegexp.FindStringIndex(s[i:]); loc != nil && loc[0] == 0 {
				i += loc[1]
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		w += RuneWidth(r)
		i += size
	}
	return w
}

// TruncateVisual truncates s to at most maxWidth visible columns, preserving ANSI
// escape sequences and appending an ANSI reset if any escape was seen.
func TruncateVisual(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	var out strings.Builder
	w := 0
	hasANSI := false
	hasOSC8 := false
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			if loc := ansiRegexp.FindStringIndex(s[i:]); loc != nil && loc[0] == 0 {
				seq := s[i : i+loc[1]]
				out.WriteString(seq)
				if strings.HasPrefix(seq, "\x1b]8;") {
					hasOSC8 = seq != "\x1b]8;;\x1b\\" && seq != "\x1b]8;;\x07"
				} else {
					hasANSI = true
				}
				i += loc[1]
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		rw := RuneWidth(r)
		if w+rw > maxWidth {
			break
		}
		out.WriteRune(r)
		w += rw
		i += size
	}
	if hasOSC8 {
		out.WriteString("\x1b]8;;\x1b\\")
	}
	if hasANSI {
		out.WriteString("\x1b[0m")
	}
	return out.String()
}

// PadRight pads s with trailing spaces until its DisplayWidth reaches width.
func PadRight(s string, width int) string {
	dw := DisplayWidth(s)
	if dw >= width {
		return s
	}
	return s + strings.Repeat(" ", width-dw)
}

// WrapText wraps text (which may contain newlines and ANSI CSI codes) to lines of
// at most width visible columns while preserving active SGR styles across wraps.
func WrapText(text string, width int) []string {
	if width <= 1 {
		width = 2
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	rawLines := strings.Split(text, "\n")
	var out []string
	for _, raw := range rawLines {
		if raw == "" {
			out = append(out, "")
			continue
		}
		var cur strings.Builder
		curW := 0
		activeSGR := ""
		for i := 0; i < len(raw); {
			if raw[i] == 0x1b {
				if loc := ansiRegexp.FindStringIndex(raw[i:]); loc != nil && loc[0] == 0 {
					seq := raw[i : i+loc[1]]
					cur.WriteString(seq)
					if seq == "\x1b[0m" || seq == "\x1b[m" {
						activeSGR = ""
					} else if strings.HasSuffix(seq, "m") {
						activeSGR += seq
					}
					i += loc[1]
					continue
				}
			}
			r, size := utf8.DecodeRuneInString(raw[i:])
			if r == '\t' {
				const tabSpaces = 4
				for s := 0; s < tabSpaces; s++ {
					if curW+1 > width && curW > 0 {
						if activeSGR != "" {
							cur.WriteString("\x1b[0m")
						}
						out = append(out, cur.String())
						cur.Reset()
						curW = 0
						if activeSGR != "" {
							cur.WriteString(activeSGR)
						}
					}
					cur.WriteByte(' ')
					curW++
				}
				i += size
				continue
			}
			rw := RuneWidth(r)
			if curW+rw > width && curW > 0 {
				// Soft word-wrap ASCII words when a space break exists on the current line.
				if r != ' ' && r < 128 {
					curStr := cur.String()
					if sp := strings.LastIndexByte(curStr, ' '); sp > 0 {
						tail := curStr[sp+1:]
						tailPlain := StripANSI(tail)
						tailW := DisplayWidth(tailPlain)
						if tailW > 0 && tailW < width/2 && !strings.ContainsRune(tailPlain, '\n') {
							head := curStr[:sp]
							if activeSGR != "" {
								head += "\x1b[0m"
							}
							out = append(out, head)
							cur.Reset()
							if activeSGR != "" {
								cur.WriteString(activeSGR)
							}
							cur.WriteString(tail)
							curW = tailW
						}
					}
				}
				if curW+rw > width && curW > 0 {
					if activeSGR != "" {
						cur.WriteString("\x1b[0m")
					}
					out = append(out, cur.String())
					cur.Reset()
					curW = 0
					if activeSGR != "" {
						cur.WriteString(activeSGR)
					}
				}
			}
			cur.WriteRune(r)
			curW += rw
			i += size
		}
		if activeSGR != "" {
			cur.WriteString("\x1b[0m")
		}
		out = append(out, cur.String())
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}
