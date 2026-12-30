package tools

import (
	"strings"
	"testing"
	"time"
)

func TestM44CronPersistsAndRestoresWithMisfirePolicies(t *testing.T) {
	dataDir := t.TempDir()
	base := time.Date(2027, 1, 2, 8, 0, 0, 0, time.UTC)
	cm := NewPersistentCronManager(dataDir, 5, 30*24*time.Hour, CronMisfireSkip)
	cm.now = func() time.Time { return base }
	recurring, err := cm.Create("*/10 * * * *", "recurring prompt", true)
	if err != nil {
		t.Fatal(err)
	}
	oneShot, err := cm.Create("0 9 2 1 *", "one shot prompt", false)
	if err != nil {
		t.Fatal(err)
	}
	if recurring.ID != "cron-1" || oneShot.ID != "cron-2" {
		t.Fatalf("unexpected IDs: %s %s", recurring.ID, oneShot.ID)
	}
	if _, err := NewCronManager(0, 0).Create("bad", "x", false); err == nil {
		t.Fatal("invalid schedule must fail")
	}
	_ = oneShot
	// Restart at 08:25: recurring missed 08:10 and 08:20; one-shot next run is
	// in the future (09:00), so it stays scheduled.
	restart := base.Add(25 * time.Minute)
	loadAt := func(policy string) *CronManager {
		m := NewCronManager(5, 30*24*time.Hour)
		m.dataDir = dataDir
		m.misfirePolicy = policy
		m.now = func() time.Time { return restart }
		if err := m.Load(); err != nil {
			t.Fatalf("Load: %v", err)
		}
		return m
	}

	// skip policy: missed recurring advances to the next slot without firing.
	skipMgr := loadAt(CronMisfireSkip)
	list := skipMgr.List()
	if len(list) != 2 {
		t.Fatalf("restored tasks=%d want 2: %+v", len(list), list)
	}
	var restoredRecurring *CronTask
	for i := range list {
		if list[i].ID == "cron-1" {
			restoredRecurring = &list[i]
		}
	}
	if restoredRecurring == nil || !restoredRecurring.NextRun.After(restart) {
		t.Fatalf("skip policy should move missed recurring to next slot: %+v", restoredRecurring)
	}
	if due := skipMgr.TakeDue(restart); len(due) != 0 {
		t.Fatalf("skip policy fired missed task: %+v", due)
	}
	// run-once policy: the missed recurring task fires once immediately.
	runMgr := loadAt(CronMisfireRunOnce)
	due := runMgr.TakeDue(restart)
	fired := false
	for _, d := range due {
		if d.ID == "cron-1" {
			fired = true
			if d.Runs != 1 || d.LastRun.IsZero() {
				t.Fatalf("run-once task fields not updated: %+v", d)
			}
		}
	}
	if !fired {
		t.Fatalf("run-once policy did not fire missed recurring task: %+v", due)
	}
	if again := runMgr.TakeDue(restart); len(again) != 0 {
		t.Fatalf("run-once fired more than once at same instant: %+v", again)
	}
	// New task IDs continue after the restored sequence (no cron-1 collision).
	next, err := runMgr.Create("*/5 * * * *", "after restart", true)
	if err != nil || next.ID != "cron-3" {
		t.Fatalf("sequence not restored: %+v err=%v", next, err)
	}
	// Persisted run count survives another restart.
	m3 := NewCronManager(5, 30*24*time.Hour)
	m3.dataDir = dataDir
	m3.now = func() time.Time { return restart }
	if err := m3.Load(); err != nil {
		t.Fatal(err)
	}
	for _, task := range m3.List() {
		if task.ID == "cron-1" && task.Runs != 1 {
			t.Fatalf("run count not persisted: %+v", task)
		}
	}
}

func TestM44CronMissedOneShotPolicies(t *testing.T) {
	dataDir := t.TempDir()
	base := time.Date(2027, 1, 2, 8, 0, 0, 0, time.UTC)
	cm := NewPersistentCronManager(dataDir, 5, 30*24*time.Hour, CronMisfireSkip)
	cm.now = func() time.Time { return base }
	// One-shot scheduled at 09:00; restart at 10:00 misses it.
	if _, err := cm.Create("0 9 2 1 *", "one shot", false); err != nil {
		t.Fatal(err)
	}
	load := func(policy string) *CronManager {
		m := NewCronManager(5, 30*24*time.Hour)
		m.dataDir = dataDir
		m.misfirePolicy = policy
		m.now = func() time.Time { return base.Add(2 * time.Hour) }
		if err := m.Load(); err != nil {
			t.Fatal(err)
		}
		return m
	}
	if skip := load(CronMisfireSkip); len(skip.List()) != 0 {
		t.Fatalf("missed one-shot should be dropped under skip: %+v", skip.List())
	}
	run := load(CronMisfireRunOnce)
	due := run.TakeDue(base.Add(2 * time.Hour))
	if len(due) != 1 || !strings.Contains(due[0].Prompt, "one shot") {
		t.Fatalf("missed one-shot should fire once under run-once: %+v", due)
	}
	if after := run.List(); len(after) != 0 {
		t.Fatalf("one-shot should be removed after firing: %+v", after)
	}
}
