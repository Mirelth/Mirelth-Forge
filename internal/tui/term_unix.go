//go:build !windows

package tui

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/term"
)

// EnableRaw puts inFD into raw terminal mode and returns a restore function.
func EnableRaw(inFD, _ int) (func(), error) {
	oldState, err := term.MakeRaw(inFD)
	if err != nil {
		return func() {}, err
	}
	return func() {
		_ = term.Restore(inFD, oldState)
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

// WatchResize listens for SIGWINCH and invokes onResize until ctx is canceled.
func WatchResize(ctx context.Context, outFD int, onResize func(cols, rows int)) {
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, syscall.SIGWINCH)
	defer signal.Stop(ch)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ch:
			w, h := GetSize(outFD)
			onResize(w, h)
		}
	}
}

func configureMouseCapture(_ int, out *os.File, enable bool) {
	if out == nil {
		return
	}
	if enable {
		_, _ = out.WriteString("\x1b[?1000h\x1b[?1006h")
	} else {
		_, _ = out.WriteString("\x1b[?1000l\x1b[?1006l")
	}
}
