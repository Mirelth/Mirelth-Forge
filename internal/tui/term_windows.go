//go:build windows

package tui

import (
	"context"
	"os"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/term"
)

// EnableRaw configures raw console input and VT ANSI output on Windows, and
// returns a restore closure that reverts both input and output console modes.
func EnableRaw(inFD, outFD int) (func(), error) {
	inHandle := windows.Handle(inFD)
	outHandle := windows.Handle(outFD)

	var oldInMode, oldOutMode uint32
	inOK := windows.GetConsoleMode(inHandle, &oldInMode) == nil
	outOK := windows.GetConsoleMode(outHandle, &oldOutMode) == nil

	oldState, err := term.MakeRaw(inFD)
	if err != nil {
		return func() {}, err
	}

	if inOK {
		rawIn := (oldInMode | windows.ENABLE_EXTENDED_FLAGS | windows.ENABLE_MOUSE_INPUT | windows.ENABLE_WINDOW_INPUT) &^
			(windows.ENABLE_ECHO_INPUT | windows.ENABLE_LINE_INPUT | windows.ENABLE_PROCESSED_INPUT | windows.ENABLE_QUICK_EDIT_MODE | windows.ENABLE_VIRTUAL_TERMINAL_INPUT)
		_ = windows.SetConsoleMode(inHandle, rawIn)
	}
	if outOK {
		_ = windows.SetConsoleMode(outHandle, oldOutMode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING|windows.ENABLE_PROCESSED_OUTPUT)
	}

	return func() {
		_ = term.Restore(inFD, oldState)
		if inOK {
			_ = windows.SetConsoleMode(inHandle, oldInMode)
		}
		if outOK {
			_ = windows.SetConsoleMode(outHandle, oldOutMode)
		}
	}, nil
}

// GetSize returns (cols, rows) for outFD, falling back to (100, 30).
func GetSize(outFD int) (int, int) {
	w, h, err := term.GetSize(outFD)
	if err != nil || w <= 0 || h <= 0 {
		return 100, 30
	}
	return w, h
}

// WatchResize polls console dimensions on Windows and triggers onResize on changes.
func WatchResize(ctx context.Context, outFD int, onResize func(cols, rows int)) {
	lastW, lastH := GetSize(outFD)
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w, h := GetSize(outFD)
			if w != lastW || h != lastH {
				lastW, lastH = w, h
				onResize(w, h)
			}
		}
	}
}

// configureMouseCapture keeps ConPTY/Windows Terminal out of VT SGR mouse mode
// so ReadConsoleInputW receives native MOUSE_WHEELED records, and toggles
// ENABLE_MOUSE_INPUT vs ENABLE_QUICK_EDIT_MODE cleanly for Alt+M.
func configureMouseCapture(inFD int, out *os.File, enable bool) {
	if out != nil {
		_, _ = out.WriteString("\x1b[?1006l\x1b[?1000l")
	}
	inHandle := windows.Handle(inFD)
	var mode uint32
	if windows.GetConsoleMode(inHandle, &mode) != nil {
		return
	}
	if enable {
		mode = (mode | windows.ENABLE_MOUSE_INPUT | windows.ENABLE_EXTENDED_FLAGS) &^ windows.ENABLE_QUICK_EDIT_MODE
	} else {
		mode = (mode | windows.ENABLE_QUICK_EDIT_MODE | windows.ENABLE_EXTENDED_FLAGS) &^ windows.ENABLE_MOUSE_INPUT
	}
	_ = windows.SetConsoleMode(inHandle, mode)
}
