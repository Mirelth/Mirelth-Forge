package tui

import (
	"bytes"
	"strconv"
	"strings"
	"unicode/utf8"
)

type KeyKind int

const (
	KeyRune KeyKind = iota
	KeyPaste
	KeyEnter
	KeyTab
	KeyShiftTab
	KeyBackspace
	KeyDelete
	KeyLeft
	KeyRight
	KeyUp
	KeyDown
	KeyHome
	KeyEnd
	KeyPgUp
	KeyPgDn
	KeyEsc
	KeyCtrlLeft
	KeyCtrlRight
	KeyCtrlA
	KeyCtrlC
	KeyCtrlD
	KeyCtrlE
	KeyCtrlF
	KeyCtrlG
	KeyCtrlK
	KeyCtrlL
	KeyCtrlO
	KeyCtrlP
	KeyCtrlR
	KeyCtrlS
	KeyCtrlT
	KeyCtrlU
	KeyCtrlW
	KeyCtrlZ
	KeyMouseWheelUp
	KeyMouseWheelDown
	KeyMouseLeftClick
	KeyNewline
	KeyCtrlV
	KeyCtrlX
	KeyCtrlY
	KeyAltA
	KeyAltE
	KeyAltM
	KeyAltP
	KeyAltT
)

type KeyEvent struct {
	Kind   KeyKind
	Rune   rune
	Text   string
	MouseX int
	MouseY int
}

// ParseKeys decodes raw terminal bytes into KeyEvents and returns any incomplete
// trailing escape/UTF-8 sequence as leftover for the next read.
func ParseKeys(data []byte) ([]KeyEvent, []byte) {
	var events []KeyEvent
	i := 0
	for i < len(data) {
		b := data[i]
		if b == 0x1b {
			if i+1 >= len(data) {
				// Standalone Esc or incomplete sequence: emit Esc only if single byte read;
				// wait — terminal sends Esc as lone byte in a read, so treat lone 0x1b at end
				// of a complete buffer as KeyEsc.
				events = append(events, KeyEvent{Kind: KeyEsc})
				i++
				continue
			}
			next := data[i+1]
			if next == '[' {
				// Bracketed paste: \x1b[200~ ... \x1b[201~
				if bytes.HasPrefix(data[i:], []byte("\x1b[200~")) {
					endMarker := []byte("\x1b[201~")
					idx := bytes.Index(data[i+6:], endMarker)
					if idx < 0 {
						return events, append([]byte(nil), data[i:]...)
					}
					pasted := string(data[i+6 : i+6+idx])
					pasted = strings.ReplaceAll(pasted, "\r\n", "\n")
					pasted = strings.ReplaceAll(pasted, "\r", "\n")
					events = append(events, KeyEvent{Kind: KeyPaste, Text: pasted})
					i = i + 6 + idx + len(endMarker)
					continue
				}
				// Find CSI terminator (0x40..0x7E)
				j := i + 2
				for j < len(data) && (data[j] < 0x40 || data[j] > 0x7e) {
					j++
				}
				if j >= len(data) {
					return events, append([]byte(nil), data[i:]...)
				}
				params := string(data[i+2 : j])
				term := data[j]
				if ev, ok := decodeCSI(params, term); ok {
					events = append(events, ev)
				}
				i = j + 1
				continue
			}
			if next == 'O' {
				if i+2 >= len(data) {
					return events, append([]byte(nil), data[i:]...)
				}
				switch data[i+2] {
				case 'A':
					events = append(events, KeyEvent{Kind: KeyUp})
				case 'B':
					events = append(events, KeyEvent{Kind: KeyDown})
				case 'C':
					events = append(events, KeyEvent{Kind: KeyRight})
				case 'D':
					events = append(events, KeyEvent{Kind: KeyLeft})
				case 'H':
					events = append(events, KeyEvent{Kind: KeyHome})
				case 'F':
					events = append(events, KeyEvent{Kind: KeyEnd})
				}
				i += 3
				continue
			}
			// Alt+Backspace
			if next == 0x7f || next == 0x08 {
				events = append(events, KeyEvent{Kind: KeyCtrlW})
				i += 2
				continue
			}
			// Alt+Enter (newline in multiline input)
			if next == '\r' || next == '\n' {
				events = append(events, KeyEvent{Kind: KeyNewline})
				i += 2
				continue
			}
			// Alt+B / Alt+F (word left / right)
			if next == 'b' || next == 'B' {
				events = append(events, KeyEvent{Kind: KeyCtrlLeft})
				i += 2
				continue
			}
			if next == 'f' || next == 'F' {
				events = append(events, KeyEvent{Kind: KeyCtrlRight})
				i += 2
				continue
			}
			// Alt+A (Colony Hub)
			if next == 'a' || next == 'A' {
				events = append(events, KeyEvent{Kind: KeyAltA})
				i += 2
				continue
			}
			// Alt+E (toggle trace collapse)
			if next == 'e' || next == 'E' {
				events = append(events, KeyEvent{Kind: KeyAltE})
				i += 2
				continue
			}
			// Alt+M (toggle mouse capture)
			if next == 'm' || next == 'M' {
				events = append(events, KeyEvent{Kind: KeyAltM})
				i += 2
				continue
			}
			// Alt+P (quick model cycle)
			if next == 'p' || next == 'P' {
				events = append(events, KeyEvent{Kind: KeyAltP})
				i += 2
				continue
			}
			// Alt+T (interactive todo panel)
			if next == 't' || next == 'T' {
				events = append(events, KeyEvent{Kind: KeyAltT})
				i += 2
				continue
			}
			events = append(events, KeyEvent{Kind: KeyEsc})
			i++
			continue
		}

		switch b {
		case 0x01:
			events = append(events, KeyEvent{Kind: KeyCtrlA})
			i++
		case 0x03:
			events = append(events, KeyEvent{Kind: KeyCtrlC})
			i++
		case 0x04:
			events = append(events, KeyEvent{Kind: KeyCtrlD})
			i++
		case 0x05:
			events = append(events, KeyEvent{Kind: KeyCtrlE})
			i++
		case 0x06:
			events = append(events, KeyEvent{Kind: KeyCtrlF})
			i++
		case 0x07:
			events = append(events, KeyEvent{Kind: KeyCtrlG})
			i++
		case 0x08, 0x7f:
			events = append(events, KeyEvent{Kind: KeyBackspace})
			i++
		case 0x09:
			events = append(events, KeyEvent{Kind: KeyTab})
			i++
		case 0x0b:
			events = append(events, KeyEvent{Kind: KeyCtrlK})
			i++
		case 0x0c:
			events = append(events, KeyEvent{Kind: KeyCtrlL})
			i++
		case 0x0f:
			events = append(events, KeyEvent{Kind: KeyCtrlO})
			i++
		case 0x0d, 0x0a:
			events = append(events, KeyEvent{Kind: KeyEnter})
			i++
		case 0x10:
			events = append(events, KeyEvent{Kind: KeyCtrlP})
			i++
		case 0x12:
			events = append(events, KeyEvent{Kind: KeyCtrlR})
			i++
		case 0x13:
			events = append(events, KeyEvent{Kind: KeyCtrlS})
			i++
		case 0x14:
			events = append(events, KeyEvent{Kind: KeyCtrlT})
			i++
		case 0x15:
			events = append(events, KeyEvent{Kind: KeyCtrlU})
			i++
		case 0x16:
			events = append(events, KeyEvent{Kind: KeyCtrlV})
			i++
		case 0x17:
			events = append(events, KeyEvent{Kind: KeyCtrlW})
			i++
		case 0x18:
			events = append(events, KeyEvent{Kind: KeyCtrlX})
			i++
		case 0x19:
			events = append(events, KeyEvent{Kind: KeyCtrlY})
			i++
		case 0x1a:
			events = append(events, KeyEvent{Kind: KeyCtrlZ})
			i++
		default:
			if b < 0x20 {
				i++
				continue
			}
			if !utf8.FullRune(data[i:]) {
				return events, append([]byte(nil), data[i:]...)
			}
			r, size := utf8.DecodeRune(data[i:])
			if r != utf8.RuneError {
				events = append(events, KeyEvent{Kind: KeyRune, Rune: r})
			}
			i += size
		}
	}
	return events, nil
}

func decodeCSI(params string, term byte) (KeyEvent, bool) {
	// SGR mouse wheel / left-click: \x1b[<64;x;yM (up), \x1b[<65;x;yM (down), \x1b[<0;x;yM (left press)
	if strings.HasPrefix(params, "<") && (term == 'M' || term == 'm') {
		parts := strings.Split(params[1:], ";")
		if len(parts) >= 1 {
			if code, err := strconv.Atoi(parts[0]); err == nil {
				switch code {
				case 64:
					return KeyEvent{Kind: KeyMouseWheelUp}, true
				case 65:
					return KeyEvent{Kind: KeyMouseWheelDown}, true
				case 0:
					if term == 'M' && len(parts) >= 3 {
						x, errX := strconv.Atoi(parts[1])
						y, errY := strconv.Atoi(parts[2])
						if errX == nil && errY == nil && x > 0 && y > 0 {
							return KeyEvent{Kind: KeyMouseLeftClick, MouseX: x, MouseY: y}, true
						}
					}
				}
			}
		}
		return KeyEvent{}, false
	}

	switch term {
	case 'A':
		return KeyEvent{Kind: KeyUp}, true
	case 'B':
		return KeyEvent{Kind: KeyDown}, true
	case 'C':
		if params == "1;5" || params == "1;3" || params == "5" {
			return KeyEvent{Kind: KeyCtrlRight}, true
		}
		return KeyEvent{Kind: KeyRight}, true
	case 'D':
		if params == "1;5" || params == "1;3" || params == "5" {
			return KeyEvent{Kind: KeyCtrlLeft}, true
		}
		return KeyEvent{Kind: KeyLeft}, true
	case 'H':
		return KeyEvent{Kind: KeyHome}, true
	case 'F':
		return KeyEvent{Kind: KeyEnd}, true
	case 'Z':
		return KeyEvent{Kind: KeyShiftTab}, true
	case 'u':
		// Kitty / xterm CSI u Shift+Enter or Alt+Enter: 13;2u / 13;3u
		if params == "13;2" || params == "13;3" {
			return KeyEvent{Kind: KeyNewline}, true
		}
	case '~':
		if params == "27;2;13" || params == "27;3;13" {
			return KeyEvent{Kind: KeyNewline}, true
		}
		code := strings.SplitN(params, ";", 2)[0]
		switch code {
		case "1", "7":
			return KeyEvent{Kind: KeyHome}, true
		case "3":
			return KeyEvent{Kind: KeyDelete}, true
		case "4", "8":
			return KeyEvent{Kind: KeyEnd}, true
		case "5":
			return KeyEvent{Kind: KeyPgUp}, true
		case "6":
			return KeyEvent{Kind: KeyPgDn}, true
		}
	}
	return KeyEvent{}, false
}
