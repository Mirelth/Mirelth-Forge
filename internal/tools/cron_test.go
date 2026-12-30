package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
)

func TestParseCronScheduleNextRun(t *testing.T) {
	// Saturday 2026-12-12 09:03 local time.
	base := time.Date(2026, 12, 12, 9, 3, 0, 0, time.Local)
	cases := []struct {
		spec string
		want string
	}{
		{"*/5 * * * *", "2026-12-12 09:05"},
		{"0 9 * * 1-5", "2026-12-14 09:00"},
		{"30 8 1 * *", "2027-01-01 08:30"},
		{"0 0 * * 0", "2026-12-13 00:00"},
		{"0 0 * * 7", "2026-12-13 00:00"},
		{"15,45 10-11 * * *", "2026-12-12 10:15"},
		{"0 0 31 2 *", ""},
	}
	for _, tc := range cases {
		expr, err := parseCronSchedule(tc.spec)
		if err != nil {
			t.Fatalf("%s: parse: %v", tc.spec, err)
		}
		next, ok := expr.next(base)
		if tc.want == "" {
			if ok {
				t.Fatalf("%s: expected no matching time, got %s", tc.spec, next)
			}
			continue
		}
		if !ok {
			t.Fatalf("%s: no next run", tc.spec)
		}
		if got := next.Format("2006-01-02 15:04"); got != tc.want {
			t.Fatalf("%s: next = %s, want %s", tc.spec, got, tc.want)
		}
	}

	for _, bad := range []string{"", "* * * *", "61 * * * *", "*/0 * * * *", "a b c d e", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8"} {
		if _, err := parseCronSchedule(bad); err == nil {
			t.Fatalf("expected %q to be rejected", bad)
		}
	}
}

func TestCronManagerCreateLimits(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.Local)
	cm := NewCronManager(3, 48*time.Hour)
	cm.now = func() time.Time { return now }

	first, err := cm.Create("* * * * *", "recurring prompt", true)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !first.NextRun.Equal(now.Add(time.Minute)) {
		t.Fatalf("next run = %s, want one minute later", first.NextRun)
	}
	if !first.ExpiresAt.Equal(now.Add(48 * time.Hour)) {
		t.Fatalf("expiry = %s, want 48h later", first.ExpiresAt)
	}

	if _, err := cm.Create("* * * * *", strings.Repeat("a", CronMaxPromptBytes+1), true); err == nil {
		t.Fatal("expected an 8KB prompt cap error")
	}
	if _, err := cm.Create("* * * * *", "   ", true); err == nil {
		t.Fatal("expected an empty prompt error")
	}
	if _, err := cm.Create("nope", "prompt", true); err == nil {
		t.Fatal("expected an invalid schedule error")
	}

	for cm.Count() < 3 {
		if _, err := cm.Create("0 9 * * *", "fill", true); err != nil {
			t.Fatalf("fill: %v", err)
		}
	}
	if _, err := cm.Create("0 9 * * *", "over the cap", true); err == nil {
		t.Fatal("expected the 3-task cap to reject a fourth task")
	}

	def := NewCronManager(0, 0)
	def.now = func() time.Time { return now }
	if _, err := def.Create("* * * * *", "default", true); err != nil {
		t.Fatalf("default manager create: %v", err)
	}
	for i := 1; i < CronMaxTasksPerSession; i++ {
		if _, err := def.Create("0 9 * * *", "default", true); err != nil {
			t.Fatalf("default cap fill %d: %v", i, err)
		}
	}
	if _, err := def.Create("0 9 * * *", "one too many", true); err == nil {
		t.Fatalf("expected the default cap of %d tasks", CronMaxTasksPerSession)
	}
}

func TestCronManagerDueRecurringAndOneShot(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.Local)
	cm := NewCronManager(5, 0)
	cm.now = func() time.Time { return now }

	recurring, err := cm.Create("*/10 * * * *", "recurring prompt", true)
	if err != nil {
		t.Fatalf("create recurring: %v", err)
	}
	oneShot, err := cm.Create("*/10 * * * *", "one shot prompt", false)
	if err != nil {
		t.Fatalf("create one-shot: %v", err)
	}

	if due := cm.TakeDue(now); len(due) != 0 {
		t.Fatalf("nothing is due yet, got %+v", due)
	}
	due := cm.TakeDue(now.Add(10 * time.Minute))
	if len(due) != 2 {
		t.Fatalf("expected 2 due tasks, got %d", len(due))
	}
	if due[0].ID != recurring.ID || due[1].ID != oneShot.ID {
		t.Fatalf("unexpected due order: %+v", due)
	}
	if due[0].Prompt != "recurring prompt" || due[0].Runs != 1 {
		t.Fatalf("due task lost prompt/run counter: %+v", due[0])
	}
	if cm.Count() != 1 {
		t.Fatalf("one-shot task should be removed, %d remain", cm.Count())
	}
	list := cm.List()
	if len(list) != 1 || list[0].ID != recurring.ID {
		t.Fatalf("recurring task should stay scheduled: %+v", list)
	}
	if !list[0].NextRun.After(now.Add(10 * time.Minute)) {
		t.Fatalf("recurring task did not advance: %s", list[0].NextRun)
	}
	if again := cm.TakeDue(now.Add(10 * time.Minute)); len(again) != 0 {
		t.Fatalf("a fired task must not fire twice at the same slot: %+v", again)
	}

	if err := cm.Delete(recurring.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := cm.Delete(recurring.ID); err == nil {
		t.Fatal("deleting an unknown task should fail")
	}
	if cm.Count() != 0 {
		t.Fatalf("expected no tasks, got %d", cm.Count())
	}
}

func TestCronManagerDefaultExpiry(t *testing.T) {
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.Local)
	cm := NewCronManager(0, 0)
	cm.now = func() time.Time { return now }

	task, err := cm.Create("0 9 * * *", "expires soon", true)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := task.ExpiresAt.Sub(now); got != CronDefaultTTL {
		t.Fatalf("default ttl = %s, want %s", got, CronDefaultTTL)
	}
	if removed := cm.PurgeExpired(now.Add(CronDefaultTTL - time.Minute)); removed != 0 {
		t.Fatalf("task expired too early (%d removed)", removed)
	}
	if removed := cm.PurgeExpired(now.Add(CronDefaultTTL)); removed != 1 {
		t.Fatalf("expected the task to expire after 7 days, removed=%d", removed)
	}
	if cm.Count() != 0 {
		t.Fatalf("expired task still listed: %+v", cm.List())
	}
	if due := cm.TakeDue(now.Add(8 * 24 * time.Hour)); len(due) != 0 {
		t.Fatalf("expired task fired: %+v", due)
	}
}

func TestCronToolsCreateListDelete(t *testing.T) {
	cfg := &config.Config{Cwd: t.TempDir(), DataDir: t.TempDir()}
	guard := &Guard{Cfg: cfg, Policy: security.NewPolicy(config.ApprovalNever)}
	ctx := context.Background()

	create := newCronCreateTool(guard)
	args, err := json.Marshal(map[string]any{
		"schedule":  "0 9 * * 1-5",
		"prompt":    "工作日早晨汇报构建状态",
		"recurring": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	created, err := create.Execute(ctx, args)
	if err != nil || created.IsError {
		t.Fatalf("cron_create failed: res=%+v err=%v", created, err)
	}
	for _, want := range []string{"cron-1", "一次性任务", "下次触发", "过期时间"} {
		if !strings.Contains(created.Content, want) {
			t.Fatalf("cron_create missing %q:\n%s", want, created.Content)
		}
	}

	listed, err := newCronListTool(guard).Execute(ctx, json.RawMessage(`{}`))
	if err != nil || listed.IsError {
		t.Fatalf("cron_list failed: %+v", listed)
	}
	for _, want := range []string{"cron-1", "once", "0 9 * * 1-5", "工作日早晨汇报构建状态"} {
		if !strings.Contains(listed.Content, want) {
			t.Fatalf("cron_list missing %q:\n%s", want, listed.Content)
		}
	}

	deleteArgs, _ := json.Marshal(map[string]any{"id": "cron-1"})
	deleted, err := newCronDeleteTool(guard).Execute(ctx, deleteArgs)
	if err != nil || deleted.IsError || !strings.Contains(deleted.Content, "已删除") {
		t.Fatalf("cron_delete failed: res=%+v err=%v", deleted, err)
	}
	empty, err := newCronListTool(guard).Execute(ctx, json.RawMessage(`{}`))
	if err != nil || !strings.Contains(empty.Content, "当前没有定时任务") {
		t.Fatalf("expected an empty list after delete: %+v", empty)
	}
	if again, err := newCronDeleteTool(guard).Execute(ctx, deleteArgs); err != nil || !again.IsError {
		t.Fatalf("deleting a missing task should be a tool error: %+v", again)
	}
}

func TestParseCronNStepExpandsToFieldMax(t *testing.T) {
	minuteBits := func(spec string) []int {
		t.Helper()
		expr, err := parseCronSchedule(spec)
		if err != nil {
			t.Fatalf("%s: %v", spec, err)
		}
		var out []int
		for i := 0; i < 60; i++ {
			if expr.minute.bits[i] {
				out = append(out, i)
			}
		}
		return out
	}
	cases := []struct {
		spec string
		want []int
	}{
		// Standard cron: N/step runs from N to the field max.
		{"5/10 * * * *", []int{5, 15, 25, 35, 45, 55}},
		{"58/10 * * * *", []int{58}},
		{"*/15 * * * *", []int{0, 15, 30, 45}},
		{"10-30/10 * * * *", []int{10, 20, 30}},
		// A bare number without a step stays a single value.
		{"7 * * * *", []int{7}},
	}
	for _, tc := range cases {
		got := minuteBits(tc.spec)
		if len(got) != len(tc.want) {
			t.Fatalf("%s: bits = %v, want %v", tc.spec, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("%s: bits = %v, want %v", tc.spec, got, tc.want)
			}
		}
	}

	expr, err := parseCronSchedule("5/10 * * * *")
	if err != nil {
		t.Fatal(err)
	}
	nextFrom := func(hour, minute int) string {
		t.Helper()
		next, ok := expr.next(time.Date(2026, 12, 12, hour, minute, 0, 0, time.Local))
		if !ok {
			t.Fatalf("no next run from %02d:%02d", hour, minute)
		}
		return next.Format("15:04")
	}
	for _, tc := range []struct {
		hour, minute int
		want         string
	}{
		{9, 4, "09:05"},
		{9, 5, "09:15"},
		{9, 35, "09:45"},
		{9, 50, "09:55"},
		{9, 55, "10:05"},
	} {
		if got := nextFrom(tc.hour, tc.minute); got != tc.want {
			t.Fatalf("5/10 next after %02d:%02d = %s, want %s", tc.hour, tc.minute, got, tc.want)
		}
	}
}

func TestH06CronWriteToolsBlockedInReadOnlyModes(t *testing.T) {
	for _, tool := range []*simpleTool{newCronCreateTool(nil), newCronDeleteTool(nil)} {
		if tool.readOnly {
			t.Fatalf("%s must not be declared read-only", tool.name)
		}
	}
	for _, mode := range []config.Mode{config.ModePlan, config.ModeAsk} {
		cfg := &config.Config{Cwd: t.TempDir(), Mode: mode}
		guard := &Guard{Cfg: cfg, Policy: security.NewPolicy(config.ApprovalNever)}
		create := &guardedTool{inner: newCronCreateTool(guard), readOnly: false, guard: guard}
		res, err := create.Execute(context.Background(), json.RawMessage(`{"schedule":"0 9 * * *","prompt":"hi"}`))
		if err != nil || res == nil || !res.IsError {
			t.Fatalf("mode %s: cron_create should be blocked, res=%+v err=%v", mode, res, err)
		}
		del := &guardedTool{inner: newCronDeleteTool(guard), readOnly: false, guard: guard}
		res, err = del.Execute(context.Background(), json.RawMessage(`{"id":"cron-1"}`))
		if err != nil || res == nil || !res.IsError {
			t.Fatalf("mode %s: cron_delete should be blocked, res=%+v err=%v", mode, res, err)
		}
	}
}
