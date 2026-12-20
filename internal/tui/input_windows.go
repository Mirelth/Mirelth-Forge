//go:build windows

package tui

import (
	"context"
	"encoding/binary"
	"os"
	"strings"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	winEventKey   uint16 = 0x0001
	winEventMouse uint16 = 0x0002

	winMouseWheeled    uint32 = 0x0004
	winMouseLeftButton uint32 = 0x0001

	winRightAltPressed  uint32 = 0x0001
	winLeftAltPressed   uint32 = 0x0002
	winRightCtrlPressed uint32 = 0x0004
	winLeftCtrlPressed  uint32 = 0x0008
	winShiftPressed     uint32 = 0x0010

	winVKBack   uint16 = 0x08
	winVKTab    uint16 = 0x09
	winVKReturn uint16 = 0x0D
	winVKEscape uint16 = 0x1B
	winVKPrior  uint16 = 0x21
	winVKNext   uint16 = 0x22
	winVKEnd    uint16 = 0x23
	winVKHome   uint16 = 0x24
	winVKLeft   uint16 = 0x25
	winVKUp     uint16 = 0x26
	winVKRight  uint16 = 0x27
	winVKDown   uint16 = 0x28
	winVKDelete uint16 = 0x2E
)

// winInputRecord matches Win32 INPUT_RECORD (20 bytes on x86 and x64).
type winInputRecord struct {
	EventType uint16
	Padding   uint16
	Event     [16]byte
}

type winKeyEvent struct {
	KeyDown         int32
	RepeatCount     uint16
	VirtualKeyCode  uint16
	VirtualScanCode uint16
	UnicodeChar     uint16
	ControlKeyState uint32
}

type winMouseEvent struct {
	PosX            int16
	PosY            int16
	ButtonState     uint32
	ControlKeyState uint32
	EventFlags      uint32
}

var procReadConsoleInputW = windows.NewLazySystemDLL("kernel32.dll").NewProc("ReadConsoleInputW")

func parseWinKeyEvent(raw [16]byte) winKeyEvent {
	return winKeyEvent{
		KeyDown:         int32(binary.LittleEndian.Uint32(raw[0:4])),
		RepeatCount:     binary.LittleEndian.Uint16(raw[4:6]),
		VirtualKeyCode:  binary.LittleEndian.Uint16(raw[6:8]),
		VirtualScanCode: binary.LittleEndian.Uint16(raw[8:10]),
		UnicodeChar:     binary.LittleEndian.Uint16(raw[10:12]),
		ControlKeyState: binary.LittleEndian.Uint32(raw[12:16]),
	}
}

func parseWinMouseEvent(raw [16]byte) winMouseEvent {
	return winMouseEvent{
		PosX:            int16(binary.LittleEndian.Uint16(raw[0:2])),
		PosY:            int16(binary.LittleEndian.Uint16(raw[2:4])),
		ButtonState:     binary.LittleEndian.Uint32(raw[4:8]),
		ControlKeyState: binary.LittleEndian.Uint32(raw[8:12]),
		EventFlags:      binary.LittleEndian.Uint32(raw[12:16]),
	}
}

func startInputReader(ctx context.Context, inFD int, msgCh chan<- tuiMsg) {
	inHandle := windows.Handle(inFD)
	var mode uint32
	if windows.GetConsoleMode(inHandle, &mode) != nil {
		readFallbackStdin(ctx, msgCh)
		return
	}
	records := make([]winInputRecord, 64)
	var pendingHigh rune
	var leftMouseDown bool
	for {
		var read uint32
		r1, _, _ := procReadConsoleInputW.Call(
			uintptr(inHandle),
			uintptr(unsafe.Pointer(&records[0])),
			uintptr(len(records)),
			uintptr(unsafe.Pointer(&read)),
		)
		if r1 == 0 {
			return
		}
		if read == 0 {
			continue
		}
		var evs []KeyEvent
		for i := uint32(0); i < read; i++ {
			rec := records[i]
			switch rec.EventType {
			case winEventKey:
				evs = append(evs, decodeWindowsKeyEvent(parseWinKeyEvent(rec.Event), &pendingHigh)...)
			case winEventMouse:
				me := parseWinMouseEvent(rec.Event)
				if me.EventFlags == 0 && me.ButtonState&winMouseLeftButton == 0 {
					leftMouseDown = false
					continue
				}
				if ev, ok := decodeWindowsMouseEvent(me); ok {
					if ev.Kind == KeyMouseLeftClick {
						if leftMouseDown {
							continue
						}
						leftMouseDown = true
					}
					evs = append(evs, ev)
				}
			}
		}
		evs = coalesceWindowsPasteBurst(evs)
		if len(evs) > 0 {
			select {
			case msgCh <- keyBatchMsg{events: evs}:
			case <-ctx.Done():
				return
			}
		}
	}
}

func readFallbackStdin(ctx context.Context, msgCh chan<- tuiMsg) {
	buf := make([]byte, 4096)
	var leftover []byte
	for {
		n, rerr := os.Stdin.Read(buf)
		if n > 0 {
			combined := append(leftover, buf[:n]...)
			if text, partial, isPaste := detectPasteBurst(combined, leftover); isPaste {
				select {
				case msgCh <- keyBatchMsg{events: []KeyEvent{{Kind: KeyPaste, Text: text}}}:
				case <-ctx.Done():
					return
				}
				leftover = partial
			} else {
				evs, rem := ParseKeys(combined)
				leftover = rem
				if len(evs) > 0 {
					select {
					case msgCh <- keyBatchMsg{events: evs}:
					case <-ctx.Done():
						return
					}
				}
			}
		}
		if rerr != nil {
			return
		}
	}
}

func decodeWindowsMouseEvent(ev winMouseEvent) (KeyEvent, bool) {
	if ev.EventFlags&winMouseWheeled != 0 {
		delta := int16(ev.ButtonState >> 16)
		if delta > 0 {
			return KeyEvent{Kind: KeyMouseWheelUp}, true
		}
		if delta < 0 {
			return KeyEvent{Kind: KeyMouseWheelDown}, true
		}
		return KeyEvent{}, false
	}
	if ev.EventFlags == 0 && ev.ButtonState&winMouseLeftButton != 0 {
		return KeyEvent{
			Kind:   KeyMouseLeftClick,
			MouseX: int(ev.PosX) + 1,
			MouseY: int(ev.PosY) + 1,
		}, true
	}
	return KeyEvent{}, false
}

func decodeWindowsKeyEvent(ev winKeyEvent, pendingHigh *rune) []KeyEvent {
	if ev.KeyDown == 0 {
		return nil
	}
	repeat := int(ev.RepeatCount)
	if repeat < 1 {
		repeat = 1
	}
	if repeat > 16 {
		repeat = 16
	}
	rightAlt := ev.ControlKeyState&winRightAltPressed != 0
	leftAlt := ev.ControlKeyState&winLeftAltPressed != 0
	alt := rightAlt || leftAlt
	ctrl := ev.ControlKeyState&(winLeftCtrlPressed|winRightCtrlPressed) != 0
	shift := ev.ControlKeyState&winShiftPressed != 0

	emit := func(k KeyEvent) []KeyEvent {
		if pendingHigh != nil {
			*pendingHigh = 0
		}
		out := make([]KeyEvent, repeat)
		for i := range out {
			out[i] = k
		}
		return out
	}

	switch ev.VirtualKeyCode {
	case winVKTab:
		if shift {
			return emit(KeyEvent{Kind: KeyShiftTab})
		}
		return emit(KeyEvent{Kind: KeyTab})
	case winVKReturn:
		if shift || alt {
			return emit(KeyEvent{Kind: KeyNewline})
		}
		return emit(KeyEvent{Kind: KeyEnter})
	case winVKEscape:
		return emit(KeyEvent{Kind: KeyEsc})
	case winVKBack:
		if alt || ctrl {
			return emit(KeyEvent{Kind: KeyCtrlW})
		}
		return emit(KeyEvent{Kind: KeyBackspace})
	case winVKDelete:
		return emit(KeyEvent{Kind: KeyDelete})
	case winVKUp:
		return emit(KeyEvent{Kind: KeyUp})
	case winVKDown:
		return emit(KeyEvent{Kind: KeyDown})
	case winVKLeft:
		if ctrl || alt {
			return emit(KeyEvent{Kind: KeyCtrlLeft})
		}
		return emit(KeyEvent{Kind: KeyLeft})
	case winVKRight:
		if ctrl || alt {
			return emit(KeyEvent{Kind: KeyCtrlRight})
		}
		return emit(KeyEvent{Kind: KeyRight})
	case winVKHome:
		return emit(KeyEvent{Kind: KeyHome})
	case winVKEnd:
		return emit(KeyEvent{Kind: KeyEnd})
	case winVKPrior:
		return emit(KeyEvent{Kind: KeyPgUp})
	case winVKNext:
		return emit(KeyEvent{Kind: KeyPgDn})
	}

	if ctrl && !rightAlt {
		var ch byte
		if ev.VirtualKeyCode >= 'A' && ev.VirtualKeyCode <= 'Z' {
			ch = byte(ev.VirtualKeyCode)
		} else if ev.UnicodeChar >= 0x01 && ev.UnicodeChar <= 0x1A {
			ch = byte('A' + ev.UnicodeChar - 1)
		}
		switch ch {
		case 'A':
			return emit(KeyEvent{Kind: KeyCtrlA})
		case 'C':
			return emit(KeyEvent{Kind: KeyCtrlC})
		case 'D':
			return emit(KeyEvent{Kind: KeyCtrlD})
		case 'E':
			return emit(KeyEvent{Kind: KeyCtrlE})
		case 'F':
			return emit(KeyEvent{Kind: KeyCtrlF})
		case 'G':
			return emit(KeyEvent{Kind: KeyCtrlG})
		case 'K':
			return emit(KeyEvent{Kind: KeyCtrlK})
		case 'L':
			return emit(KeyEvent{Kind: KeyCtrlL})
		case 'O':
			return emit(KeyEvent{Kind: KeyCtrlO})
		case 'P':
			return emit(KeyEvent{Kind: KeyCtrlP})
		case 'R':
			return emit(KeyEvent{Kind: KeyCtrlR})
		case 'S':
			return emit(KeyEvent{Kind: KeyCtrlS})
		case 'T':
			return emit(KeyEvent{Kind: KeyCtrlT})
		case 'U':
			return emit(KeyEvent{Kind: KeyCtrlU})
		case 'V':
			return emit(KeyEvent{Kind: KeyCtrlV})
		case 'W':
			return emit(KeyEvent{Kind: KeyCtrlW})
		case 'X':
			return emit(KeyEvent{Kind: KeyCtrlX})
		case 'Y':
			return emit(KeyEvent{Kind: KeyCtrlY})
		case 'Z':
			return emit(KeyEvent{Kind: KeyCtrlZ})
		}
		if ev.UnicodeChar < 0x20 {
			return nil
		}
	}

	if alt && !ctrl {
		switch {
		case ev.VirtualKeyCode == 'A' || ev.UnicodeChar == 'a' || ev.UnicodeChar == 'A':
			return emit(KeyEvent{Kind: KeyAltA})
		case ev.VirtualKeyCode == 'E' || ev.UnicodeChar == 'e' || ev.UnicodeChar == 'E':
			return emit(KeyEvent{Kind: KeyAltE})
		case ev.VirtualKeyCode == 'M' || ev.UnicodeChar == 'm' || ev.UnicodeChar == 'M':
			return emit(KeyEvent{Kind: KeyAltM})
		case ev.VirtualKeyCode == 'P' || ev.UnicodeChar == 'p' || ev.UnicodeChar == 'P':
			return emit(KeyEvent{Kind: KeyAltP})
		case ev.VirtualKeyCode == 'T' || ev.UnicodeChar == 't' || ev.UnicodeChar == 'T':
			return emit(KeyEvent{Kind: KeyAltT})
		}
	}

	uc := ev.UnicodeChar
	if uc >= 0xD800 && uc <= 0xDBFF {
		if pendingHigh != nil {
			*pendingHigh = rune(uc)
		}
		return nil
	}
	if uc >= 0xDC00 && uc <= 0xDFFF {
		if pendingHigh == nil || *pendingHigh == 0 {
			return nil
		}
		r := utf16.DecodeRune(*pendingHigh, rune(uc))
		*pendingHigh = 0
		if r == '\uFFFD' {
			return nil
		}
		out := make([]KeyEvent, repeat)
		for i := range out {
			out[i] = KeyEvent{Kind: KeyRune, Rune: r}
		}
		return out
	}
	if uc >= 0x20 && uc != 0x7f {
		return emit(KeyEvent{Kind: KeyRune, Rune: rune(uc)})
	}
	return nil
}

func coalesceWindowsPasteBurst(evs []KeyEvent) []KeyEvent {
	if len(evs) < 8 {
		return evs
	}
	hasRune, hasBreak := false, false
	for _, ev := range evs {
		switch ev.Kind {
		case KeyRune:
			hasRune = true
		case KeyEnter, KeyNewline:
			hasBreak = true
		default:
			return evs
		}
	}
	if !hasRune || !hasBreak {
		return evs
	}
	var b strings.Builder
	b.Grow(len(evs))
	for _, ev := range evs {
		if ev.Kind == KeyRune {
			b.WriteRune(ev.Rune)
		} else {
			b.WriteByte('\n')
		}
	}
	return []KeyEvent{{Kind: KeyPaste, Text: b.String()}}
}
