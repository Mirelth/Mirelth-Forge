package tui

import (
	"context"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
)

func TestTerminalStateSequences(t *testing.T) {
	enter := enterScreenSequence
	for _, want := range []string{"?1049h", "?2004h", "?1000h", "?1006h"} {
		if !strings.Contains(enter, want) {
			t.Fatalf("enter sequence missing %s: %q", want, enter)
		}
	}
	exit := exitScreenSequence
	for _, want := range []string{"?25h", "?1006l", "?1000l", "?2004l", "?1049l"} {
		if !strings.Contains(exit, want) {
			t.Fatalf("exit sequence missing %s: %q", want, exit)
		}
	}
	if strings.Contains(exit, "?25l") {
		t.Fatalf("exit sequence hides the cursor: %q", exit)
	}
	// Leave the alternate screen only after the input modes are disabled,
	// otherwise a restored terminal can keep swallowing mouse/paste events.
	for _, mode := range []string{"?1049l", "?2004l", "?1000l", "?1006l"} {
		if strings.Index(exit, "?1049l") < strings.Index(exit, mode) {
			t.Fatalf("alternate-screen exit must come after %s: %q", mode, exit)
		}
	}
}

func TestTerminalRestoreOnNormalExit(t *testing.T) {
	var out strings.Builder
	restoreCalls := 0
	sawExitSequence := false
	run := func() {
		state := enterTerminal(&out, func() {
			restoreCalls++
			sawExitSequence = strings.Contains(out.String(), "?1049l")
		})
		defer state.restoreOnPanic()
		// A normal Ctrl+C/Ctrl+D exit returns from the event loop here.
	}
	run()
	if restoreCalls != 1 {
		t.Fatalf("raw restore calls = %d, want 1", restoreCalls)
	}
	if !sawExitSequence {
		t.Fatal("raw mode was restored before leaving the alternate screen")
	}
	if !strings.Contains(out.String(), enterScreenSequence) || !strings.Contains(out.String(), exitScreenSequence) {
		t.Fatalf("terminal enter/exit sequences missing: %q", out.String())
	}
}

func TestTerminalRestoreOnPanicThenRepanics(t *testing.T) {
	var out strings.Builder
	restoreCalls := 0
	sawExitSequence := false
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		state := enterTerminal(&out, func() {
			restoreCalls++
			sawExitSequence = strings.Contains(out.String(), "?1049l")
		})
		defer state.restoreOnPanic()
		panic("tui boom")
	}()
	if recovered != "tui boom" {
		t.Fatalf("recovered = %v, want tui boom", recovered)
	}
	if restoreCalls != 1 {
		t.Fatalf("raw restore calls = %d, want 1", restoreCalls)
	}
	if !sawExitSequence {
		t.Fatal("raw mode was restored before leaving the alternate screen")
	}
	if !strings.Contains(out.String(), "?25h") || !strings.Contains(out.String(), "?1049l") {
		t.Fatalf("panic exit did not restore cursor/alt screen: %q", out.String())
	}
}

func TestCtrlCDoublePressRequestsQuitAndRestoresTerminal(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild})
	eng, err := runtime.NewEngine(ctx, cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	model := NewModel(80, 24)
	var turnCancel context.CancelFunc
	noopPrompt := func(string) {}
	noopTeam := func(string, string) {}
	noop := func() {}

	var out strings.Builder
	restoreCalls := 0
	quit := func() bool {
		state := enterTerminal(&out, func() { restoreCalls++ })
		defer state.restoreOnPanic()
		for i := 0; i < 2; i++ {
			if handleKeyEvent(ctx, eng, model, KeyEvent{Kind: KeyCtrlC}, &turnCancel, noopPrompt, noopTeam, noop, noop) {
				return true
			}
		}
		return false
	}
	if !quit() {
		t.Fatal("double Ctrl+C did not request quit")
	}
	if restoreCalls != 1 {
		t.Fatalf("raw restore calls = %d, want 1", restoreCalls)
	}
	if !strings.Contains(out.String(), "?1049l") || !strings.Contains(out.String(), "?25h") {
		t.Fatalf("Ctrl+C exit did not leave alt screen/show cursor: %q", out.String())
	}
}
