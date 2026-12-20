//go:build windows

package tui

import (
	"testing"
	"unicode/utf16"
	"unsafe"
)

func TestWinInputRecordSize(t *testing.T) {
	if got := unsafe.Sizeof(winInputRecord{}); got != 20 {
		t.Fatalf("winInputRecord size = %d, want 20", got)
	}
}

func TestDecodeWindowsKeyEventCombos(t *testing.T) {
	var high rune

	// Repeated Shift+Tab -> 3 KeyShiftTab events, zero runes.
	for i := 0; i < 3; i++ {
		evs := decodeWindowsKeyEvent(winKeyEvent{
			KeyDown:         1,
			RepeatCount:     1,
			VirtualKeyCode:  winVKTab,
			ControlKeyState: winShiftPressed,
		}, &high)
		if len(evs) != 1 || evs[0].Kind != KeyShiftTab {
			t.Fatalf("Shift+Tab #%d got %+v, want [KeyShiftTab]", i+1, evs)
		}
	}
	// Plain Tab -> KeyTab.
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, RepeatCount: 1, VirtualKeyCode: winVKTab}, &high); len(evs) != 1 || evs[0].Kind != KeyTab {
		t.Fatalf("Tab got %+v", evs)
	}

	// All Ctrl+* shortcuts.
	ctrlCases := []struct {
		vk   uint16
		uc   uint16
		want KeyKind
	}{
		{'A', 0x01, KeyCtrlA},
		{'C', 0x03, KeyCtrlC},
		{'D', 0x04, KeyCtrlD},
		{'E', 0x05, KeyCtrlE},
		{'F', 0x06, KeyCtrlF},
		{'G', 0x07, KeyCtrlG},
		{'K', 0x0b, KeyCtrlK},
		{'L', 0x0c, KeyCtrlL},
		{'O', 0x0f, KeyCtrlO},
		{'P', 0x10, KeyCtrlP},
		{'R', 0x12, KeyCtrlR},
		{'S', 0x13, KeyCtrlS},
		{'T', 0x14, KeyCtrlT},
		{'U', 0x15, KeyCtrlU},
		{'V', 0x16, KeyCtrlV},
		{'W', 0x17, KeyCtrlW},
		{'X', 0x18, KeyCtrlX},
		{'Y', 0x19, KeyCtrlY},
		{'Z', 0x1a, KeyCtrlZ},
	}
	for _, tc := range ctrlCases {
		evs := decodeWindowsKeyEvent(winKeyEvent{
			KeyDown:         1,
			RepeatCount:     1,
			VirtualKeyCode:  tc.vk,
			UnicodeChar:     tc.uc,
			ControlKeyState: winLeftCtrlPressed,
		}, &high)
		if len(evs) != 1 || evs[0].Kind != tc.want {
			t.Fatalf("Ctrl+%c got %+v, want %v", tc.vk, evs, tc.want)
		}
	}

	// Enter / Shift+Enter / Alt+Enter.
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, VirtualKeyCode: winVKReturn, UnicodeChar: '\r'}, &high); len(evs) != 1 || evs[0].Kind != KeyEnter {
		t.Fatalf("Enter got %+v", evs)
	}
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, VirtualKeyCode: winVKReturn, UnicodeChar: '\r', ControlKeyState: winShiftPressed}, &high); len(evs) != 1 || evs[0].Kind != KeyNewline {
		t.Fatalf("Shift+Enter got %+v", evs)
	}
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, VirtualKeyCode: winVKReturn, UnicodeChar: '\r', ControlKeyState: winLeftAltPressed}, &high); len(evs) != 1 || evs[0].Kind != KeyNewline {
		t.Fatalf("Alt+Enter got %+v", evs)
	}

	// Alt+M and Alt+Backspace.
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, VirtualKeyCode: 'M', UnicodeChar: 'm', ControlKeyState: winLeftAltPressed}, &high); len(evs) != 1 || evs[0].Kind != KeyAltM {
		t.Fatalf("Alt+M got %+v", evs)
	}
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, VirtualKeyCode: 'A', UnicodeChar: 'a', ControlKeyState: winLeftAltPressed}, &high); len(evs) != 1 || evs[0].Kind != KeyAltA {
		t.Fatalf("Alt+A got %+v", evs)
	}
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, VirtualKeyCode: 'P', UnicodeChar: 'p', ControlKeyState: winLeftAltPressed}, &high); len(evs) != 1 || evs[0].Kind != KeyAltP {
		t.Fatalf("Alt+P got %+v", evs)
	}
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, VirtualKeyCode: 'E', UnicodeChar: 'e', ControlKeyState: winLeftAltPressed}, &high); len(evs) != 1 || evs[0].Kind != KeyAltE {
		t.Fatalf("Alt+E got %+v", evs)
	}
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, VirtualKeyCode: 'T', UnicodeChar: 't', ControlKeyState: winLeftAltPressed}, &high); len(evs) != 1 || evs[0].Kind != KeyAltT {
		t.Fatalf("Alt+T got %+v", evs)
	}
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, VirtualKeyCode: winVKBack, UnicodeChar: '\b', ControlKeyState: winLeftAltPressed}, &high); len(evs) != 1 || evs[0].Kind != KeyCtrlW {
		t.Fatalf("Alt+Backspace got %+v", evs)
	}
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, VirtualKeyCode: winVKBack, UnicodeChar: 0x7f, ControlKeyState: winLeftCtrlPressed}, &high); len(evs) != 1 || evs[0].Kind != KeyCtrlW {
		t.Fatalf("Ctrl+Backspace got %+v", evs)
	}
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, VirtualKeyCode: winVKLeft, ControlKeyState: winLeftCtrlPressed}, &high); len(evs) != 1 || evs[0].Kind != KeyCtrlLeft {
		t.Fatalf("Ctrl+Left got %+v", evs)
	}
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, VirtualKeyCode: winVKRight, ControlKeyState: winLeftCtrlPressed}, &high); len(evs) != 1 || evs[0].Kind != KeyCtrlRight {
		t.Fatalf("Ctrl+Right got %+v", evs)
	}

	// Arrow and navigation keys.
	navCases := []struct {
		vk   uint16
		want KeyKind
	}{
		{winVKUp, KeyUp},
		{winVKDown, KeyDown},
		{winVKLeft, KeyLeft},
		{winVKRight, KeyRight},
		{winVKHome, KeyHome},
		{winVKEnd, KeyEnd},
		{winVKPrior, KeyPgUp},
		{winVKNext, KeyPgDn},
		{winVKDelete, KeyDelete},
		{winVKBack, KeyBackspace},
		{winVKEscape, KeyEsc},
	}
	for _, tc := range navCases {
		evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, VirtualKeyCode: tc.vk}, &high)
		if len(evs) != 1 || evs[0].Kind != tc.want {
			t.Fatalf("vk=0x%x got %+v, want %v", tc.vk, evs, tc.want)
		}
	}

	// Key-up ignored; modifier-only ignored.
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 0, VirtualKeyCode: winVKTab, ControlKeyState: winShiftPressed}, &high); len(evs) != 0 {
		t.Fatalf("key-up must be ignored, got %+v", evs)
	}
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, VirtualKeyCode: 0x10, ControlKeyState: winShiftPressed}, &high); len(evs) != 0 {
		t.Fatalf("bare Shift must be ignored, got %+v", evs)
	}

	// CJK rune and UTF-16 surrogate pair.
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, UnicodeChar: '你'}, &high); len(evs) != 1 || evs[0].Kind != KeyRune || evs[0].Rune != '你' {
		t.Fatalf("CJK rune got %+v", evs)
	}
	r1, r2 := utf16.EncodeRune('🚀')
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, UnicodeChar: uint16(r1)}, &high); len(evs) != 0 {
		t.Fatalf("high surrogate must wait for low surrogate, got %+v", evs)
	}
	if evs := decodeWindowsKeyEvent(winKeyEvent{KeyDown: 1, UnicodeChar: uint16(r2)}, &high); len(evs) != 1 || evs[0].Kind != KeyRune || evs[0].Rune != '🚀' {
		t.Fatalf("surrogate pair got %+v, want 🚀", evs)
	}
}

func TestDecodeWindowsMouseAndPasteBurst(t *testing.T) {
	if ev, ok := decodeWindowsMouseEvent(winMouseEvent{EventFlags: winMouseWheeled, ButtonState: uint32(120) << 16}); !ok || ev.Kind != KeyMouseWheelUp {
		t.Fatalf("wheel up got (%+v, %v)", ev, ok)
	}
	if ev, ok := decodeWindowsMouseEvent(winMouseEvent{EventFlags: winMouseWheeled | 0x0001, ButtonState: uint32(120) << 16}); !ok || ev.Kind != KeyMouseWheelUp {
		t.Fatalf("wheel up with combined flags got (%+v, %v)", ev, ok)
	}
	neg := int16(-120)
	if ev, ok := decodeWindowsMouseEvent(winMouseEvent{EventFlags: winMouseWheeled, ButtonState: uint32(uint16(neg)) << 16}); !ok || ev.Kind != KeyMouseWheelDown {
		t.Fatalf("wheel down got (%+v, %v)", ev, ok)
	}
	if _, ok := decodeWindowsMouseEvent(winMouseEvent{EventFlags: 0}); ok {
		t.Fatal("non-wheel mouse event must be ignored")
	}
	if ev, ok := decodeWindowsMouseEvent(winMouseEvent{EventFlags: 0, ButtonState: winMouseLeftButton, PosX: 9, PosY: 4}); !ok || ev.Kind != KeyMouseLeftClick || ev.MouseX != 10 || ev.MouseY != 5 {
		t.Fatalf("left-click got (%+v, %v), want (10,5)", ev, ok)
	}

	var burst []KeyEvent
	for _, r := range "line1" {
		burst = append(burst, KeyEvent{Kind: KeyRune, Rune: r})
	}
	burst = append(burst, KeyEvent{Kind: KeyEnter})
	for _, r := range "line2" {
		burst = append(burst, KeyEvent{Kind: KeyRune, Rune: r})
	}
	got := coalesceWindowsPasteBurst(burst)
	if len(got) != 1 || got[0].Kind != KeyPaste || got[0].Text != "line1\nline2" {
		t.Fatalf("paste burst got %+v, want single KeyPaste('line1\\nline2')", got)
	}
}
