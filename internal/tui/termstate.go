package tui

import "io"

const (
	// enterScreenSequence switches to the alternate screen, enables bracketed
	// paste and SGR mouse reporting.
	enterScreenSequence = "\x1b[?1049h\x1b[?2004h\x1b[?1000h\x1b[?1006h"
	// exitScreenSequence shows the cursor, disables mouse/paste reporting and
	// leaves the alternate screen. The ordering matters: disabling modes first
	// keeps the restored host terminal from swallowing mouse/paste input.
	exitScreenSequence = "\x1b]9;4;0;0\x07\x1b[?25h\x1b[?1006l\x1b[?1000l\x1b[?2004l\x1b[?1049l"
)

// terminalRestore owns the terminal state entered for a full-screen session.
// Restore always writes the ANSI teardown before invoking the raw-mode restore
// so an early return, Ctrl+C exit or panic cannot leave the host terminal in
// the alternate screen, raw mode or with a hidden cursor.
type terminalRestore struct {
	out        io.Writer
	restoreRaw func()
}

func (r terminalRestore) Restore() {
	if r.out != nil {
		_, _ = io.WriteString(r.out, exitScreenSequence)
	}
	if r.restoreRaw != nil {
		r.restoreRaw()
	}
}

// restoreOnPanic is intended for defer: it restores terminal state and then
// re-raises the panic so the process still reports the crash.
func (r terminalRestore) restoreOnPanic() {
	r.Restore()
	if p := recover(); p != nil {
		panic(p)
	}
}

// enterTerminal switches out into the full-screen terminal state and returns
// the handle that must be deferred for restoration.
func enterTerminal(out io.Writer, restoreRaw func()) terminalRestore {
	if out != nil {
		_, _ = io.WriteString(out, enterScreenSequence)
	}
	return terminalRestore{out: out, restoreRaw: restoreRaw}
}
