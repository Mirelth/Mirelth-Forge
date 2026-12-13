package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

// newCronEngine builds a demo-provider engine with an isolated work and data dir.
func newCronEngine(t *testing.T) *Engine {
	t.Helper()
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: home, Yes: true})
	cfg.AutoMemory = false
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	t.Cleanup(eng.Close)
	return eng
}

func waitBackgroundExit(t *testing.T, eng *Engine, id string) tools.BGTaskInfo {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		for _, info := range eng.Tasks.List() {
			if info.ID == id && info.Status != tools.BGStatusRunning {
				return info
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("background task %s did not finish", id)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRunTurnInjectsBackgroundTaskCompletion(t *testing.T) {
	eng := newCronEngine(t)
	cp := &captureProvider{}
	eng.Provider = cp
	if err := eng.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}

	info, err := eng.Tasks.Start(&eng.Cfg, "echo bg-turn-marker", false, nil)
	if err != nil {
		t.Fatalf("start background task: %v", err)
	}
	waitBackgroundExit(t, eng, info.ID)

	if _, err := eng.RunTurn(context.Background(), "继续推进", nil, nil, nil, nil); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	got := cp.transcript()
	for _, want := range []string{"<background-task-completed>", info.ID, "bg-turn-marker"} {
		if !strings.Contains(got, want) {
			t.Fatalf("turn prompt missing %q:\n%s", want, got)
		}
	}
}

func TestIdleNotificationsDeliverScheduledTasks(t *testing.T) {
	eng := newCronEngine(t)
	mgr := eng.ensureCronManager()
	if mgr == nil {
		t.Fatal("cron manager not initialized")
	}

	oneShot, err := mgr.Create("*/5 * * * *", "cron-due-marker", false)
	if err != nil {
		t.Fatalf("create one-shot task: %v", err)
	}
	block := eng.takeIdleNotifications(oneShot.NextRun)
	for _, want := range []string{"<scheduled-task>", "cron-due-marker", oneShot.ID} {
		if !strings.Contains(block, want) {
			t.Fatalf("scheduled task block missing %q:\n%s", want, block)
		}
	}
	if got := eng.cronTaskCount(); got != 0 {
		t.Fatalf("one-shot task should be consumed, %d remain", got)
	}
	if again := eng.takeIdleNotifications(oneShot.NextRun); again != "" {
		t.Fatalf("consumed task fired twice: %s", again)
	}

	recurring, err := mgr.Create("*/5 * * * *", "recurring-marker", true)
	if err != nil {
		t.Fatalf("create recurring task: %v", err)
	}
	block = eng.takeIdleNotifications(recurring.NextRun)
	if !strings.Contains(block, "recurring-marker") {
		t.Fatalf("recurring task not delivered:\n%s", block)
	}
	if got := eng.cronTaskCount(); got != 1 {
		t.Fatalf("recurring task should stay scheduled, %d remain", got)
	}
	list := mgr.List()
	if len(list) != 1 || list[0].Runs != 1 || !list[0].NextRun.After(recurring.NextRun) {
		t.Fatalf("recurring task did not advance: %+v", list)
	}
}
