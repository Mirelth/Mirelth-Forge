package runtime

import (
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestFormatIdleNotifications(t *testing.T) {
	block := strings.Join([]string{
		"<background-task-completed>",
		"id: bg-1",
		"command: go test ./...",
		"</background-task-completed>",
		"",
		"<scheduled-task>",
		"id: cron-1",
		"prompt: nightly build",
		"</scheduled-task>",
	}, "\n")
	out := FormatIdleNotifications(block)
	if out == "" {
		t.Fatal("expected a printable notice")
	}
	for _, want := range []string{"bg-1", "go test ./...", "cron-1", "nightly build"} {
		if !strings.Contains(out, want) {
			t.Fatalf("notice missing %q:\n%s", want, out)
		}
	}
	for _, tag := range []string{"<background-task-completed>", "<scheduled-task>"} {
		if strings.Contains(out, tag) {
			t.Fatalf("notice still contains internal tag %q:\n%s", tag, out)
		}
	}
	if got := FormatIdleNotifications("   "); got != "" {
		t.Fatalf("empty block should render nothing, got %q", got)
	}
}

func TestRunIdleTurnsDeliversBackgroundCompletion(t *testing.T) {
	eng := newCronEngine(t)
	info, err := eng.Tasks.Start(&eng.Cfg, "echo cli-idle-marker", false, nil)
	if err != nil {
		t.Fatalf("start background task: %v", err)
	}
	waitBackgroundExit(t, eng, info.ID)

	var prompts, reports []string
	started := RunIdleTurns(eng,
		func(prompt string) bool { prompts = append(prompts, prompt); return true },
		func(text string) { reports = append(reports, text) },
	)
	if started != 1 || len(prompts) != 1 {
		t.Fatalf("expected one idle turn, started=%d prompts=%d", started, len(prompts))
	}
	if !strings.Contains(prompts[0], "<background-task-completed>") || !strings.Contains(prompts[0], "cli-idle-marker") {
		t.Fatalf("idle prompt lost the completion:\n%s", prompts[0])
	}
	if len(reports) != 1 || !strings.Contains(reports[0], "cli-idle-marker") {
		t.Fatalf("unexpected printable notices: %+v", reports)
	}

	// The queue is drained, so the next prompt boundary must not start a turn.
	if again := RunIdleTurns(eng, func(string) bool {
		t.Fatal("drained notifications started a second turn")
		return true
	}, nil); again != 0 {
		t.Fatalf("expected no further idle turns, got %d", again)
	}
}

func TestRunIdleTurnsDeliversDueCronPrompt(t *testing.T) {
	eng := newCronEngine(t)
	mgr := eng.ensureCronManager()
	task, err := mgr.Create("*/5 * * * *", "cli-cron-marker", false)
	if err != nil {
		t.Fatalf("create cron task: %v", err)
	}

	var prompts []string
	started := runIdleTurnsAt(task.NextRun, eng,
		func(prompt string) bool { prompts = append(prompts, prompt); return true },
		nil,
	)
	if started != 1 || len(prompts) != 1 {
		t.Fatalf("expected one cron-driven turn, started=%d prompts=%d", started, len(prompts))
	}
	if !strings.Contains(prompts[0], "<scheduled-task>") || !strings.Contains(prompts[0], "cli-cron-marker") {
		t.Fatalf("idle prompt lost the cron task:\n%s", prompts[0])
	}
	if got := mgr.Count(); got != 0 {
		t.Fatalf("one-shot cron task should be consumed, %d remain", got)
	}
}

func TestRunIdleTurnsStopsAfterFailedTurn(t *testing.T) {
	eng := newCronEngine(t)
	info, err := eng.Tasks.Start(&eng.Cfg, "echo cli-fail-marker", false, nil)
	if err != nil {
		t.Fatalf("start background task: %v", err)
	}
	waitBackgroundExit(t, eng, info.ID)

	reports := 0
	started := RunIdleTurns(eng,
		func(string) bool { return false },
		func(string) { reports++ },
	)
	if started != 0 || reports != 1 {
		t.Fatalf("a failed turn should stop the idle loop, started=%d reports=%d", started, reports)
	}
}

func TestCanRunIdleTurnGuards(t *testing.T) {
	eng := newCronEngine(t)
	if !CanRunIdleTurn(eng, true, 0) {
		t.Fatal("Build mode with a clean prompt should allow idle turns")
	}
	if CanRunIdleTurn(eng, false, 0) {
		t.Fatal("a failed previous turn must block idle turns")
	}
	if CanRunIdleTurn(eng, true, 1) {
		t.Fatal("pending image attachments must block idle turns")
	}
	if CanRunIdleTurn(nil, true, 0) {
		t.Fatal("a nil engine must block idle turns")
	}

	eng.Cfg.Mode = config.ModePlan
	if CanRunIdleTurn(eng, true, 0) {
		t.Fatal("Plan mode must block idle turns")
	}
	eng.Cfg.Mode = config.ModeBuild
	if !CanRunIdleTurn(eng, true, 0) {
		t.Fatal("returning to Build mode should re-enable idle turns")
	}
}

func TestPlanModeLeavesNotificationsQueued(t *testing.T) {
	eng := newCronEngine(t)
	info, err := eng.Tasks.Start(&eng.Cfg, "echo cli-plan-marker", false, nil)
	if err != nil {
		t.Fatalf("start background task: %v", err)
	}
	waitBackgroundExit(t, eng, info.ID)

	eng.Cfg.Mode = config.ModePlan
	if CanRunIdleTurn(eng, true, 0) {
		t.Fatal("Plan mode must refuse idle turns")
	}
	// The CLI checks the gate before draining, so the notification must still be
	// queued for a later Build-mode turn.
	if block := eng.TakeIdleNotifications(); !strings.Contains(block, "cli-plan-marker") {
		t.Fatalf("the Plan-mode gate consumed the notification:\n%s", block)
	}
}
