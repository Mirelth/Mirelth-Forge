package tui

import (
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
)

// TestModeSnapshotRaceProbe exercises the TUI's mode read path while a fake
// turn goroutine mutates eng.Cfg.Mode, as exit_plan_mode does. The TUI must
// only read its own snapshot and must refuse toggling while a turn is running,
// so `go test -race` finds no shared access to Config.Mode.
func TestModeSnapshotRaceProbe(t *testing.T) {
	eng := &runtime.Engine{Cfg: config.Config{Mode: config.ModePlan}}
	m := NewModel(80, 24)
	m.Mode = eng.Cfg.Mode
	m.Streaming = true

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 2000; i++ {
			eng.Cfg.Mode = config.ModeBuild
			eng.Cfg.Mode = config.ModePlan
		}
	}()

	for i := 0; i < 2000; i++ {
		planMode := m.Mode == config.ModePlan
		_ = CanWakeIdle(m, planMode)
		togglePlanBuild(eng, m) // streaming: must early-return before touching Cfg.Mode
		applyTurnOutputMode(m, &runtime.TurnOutput{Mode: config.ModePlan})
	}
	<-done

	if m.Mode != config.ModePlan {
		t.Fatalf("snapshot mode = %q", m.Mode)
	}
	if eng.Cfg.Mode != config.ModePlan {
		t.Fatalf("engine mode = %q", eng.Cfg.Mode)
	}
}

func TestTogglePlanBuildBlockedWhileStreaming(t *testing.T) {
	eng := &runtime.Engine{Cfg: config.Config{Mode: config.ModePlan}}
	m := NewModel(80, 24)
	m.Mode = config.ModePlan
	m.Streaming = true

	togglePlanBuild(eng, m)
	if m.Mode != config.ModePlan || eng.Cfg.Mode != config.ModePlan {
		t.Fatalf("streaming toggle changed mode: ui=%q engine=%q", m.Mode, eng.Cfg.Mode)
	}
}

func TestTurnOutputModeUpdatesSnapshot(t *testing.T) {
	m := NewModel(80, 24)
	m.Mode = config.ModePlan

	applyTurnOutputMode(m, &runtime.TurnOutput{Mode: config.ModeBuild})
	if m.Mode != config.ModeBuild {
		t.Fatalf("mode = %q, want build", m.Mode)
	}
	applyTurnOutputMode(m, &runtime.TurnOutput{})
	if m.Mode != config.ModeBuild {
		t.Fatalf("empty output must not clear the snapshot, got %q", m.Mode)
	}
}
