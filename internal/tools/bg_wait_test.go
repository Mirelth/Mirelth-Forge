package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestClampBGWaitMS(t *testing.T) {
	if bgWaitDefaultMS != 60_000 || bgWaitMaxMS != 180_000 {
		t.Fatalf("wait window drifted: default=%d max=%d, want 60000/180000", bgWaitDefaultMS, bgWaitMaxMS)
	}
	cases := []struct {
		in, want int
	}{
		{0, bgWaitDefaultMS},
		{-5, bgWaitDefaultMS},
		{10, bgWaitMinMS},
		{5000, 5000},
		{bgWaitDefaultMS, bgWaitDefaultMS},
		{120000, 120000},
		{bgWaitMaxMS, bgWaitMaxMS},
		{240000, bgWaitMaxMS},
	}
	for _, tc := range cases {
		if got := clampBGWaitMS(tc.in); got != tc.want {
			t.Fatalf("clampBGWaitMS(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestTaskManagerWaitReturnsWhenFinished(t *testing.T) {
	cfg := &config.Config{Cwd: t.TempDir(), DataDir: t.TempDir()}
	tm := newTestTaskManager(t)

	info, err := tm.Start(cfg, "echo wait-finished-marker", false, nil)
	if err != nil {
		t.Fatalf("start task: %v", err)
	}
	start := time.Now()
	got, finished, werr := tm.Wait(context.Background(), info.ID, 10*time.Second)
	if werr != nil {
		t.Fatalf("Wait: %v", werr)
	}
	if !finished || got.Status != BGStatusExited || got.ExitCode != 0 {
		t.Fatalf("unexpected wait result: finished=%v info=%+v", finished, got)
	}
	if elapsed := time.Since(start); elapsed > 8*time.Second {
		t.Fatalf("Wait took too long for a quick task: %s", elapsed)
	}
	_, out, oerr := tm.Output(info.ID, 0)
	if oerr != nil || !strings.Contains(out, "wait-finished-marker") {
		t.Fatalf("task output lost after wait: out=%q err=%v", out, oerr)
	}

	// Waiting on an already-finished task returns immediately.
	start = time.Now()
	_, finished, werr = tm.Wait(context.Background(), info.ID, time.Minute)
	if werr != nil || !finished || time.Since(start) > 2*time.Second {
		t.Fatalf("wait on finished task: finished=%v err=%v elapsed=%s", finished, werr, time.Since(start))
	}
}

func TestTaskManagerWaitTimeoutAndKill(t *testing.T) {
	cfg := &config.Config{Cwd: t.TempDir(), DataDir: t.TempDir()}
	tm := newTestTaskManager(t)

	info, err := tm.Start(cfg, shellSleepCommand(5), false, nil)
	if err != nil {
		t.Fatalf("start task: %v", err)
	}
	start := time.Now()
	got, finished, werr := tm.Wait(context.Background(), info.ID, 100*time.Millisecond)
	if werr != nil {
		t.Fatalf("Wait: %v", werr)
	}
	if finished || got.Status != BGStatusRunning {
		t.Fatalf("wait should time out while running: finished=%v info=%+v", finished, got)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("Wait timeout overshot: %s", elapsed)
	}

	if err := tm.Kill(info.ID); err != nil {
		t.Fatalf("kill: %v", err)
	}
	_, finished, werr = tm.Wait(context.Background(), info.ID, 2*time.Second)
	if werr != nil || !finished {
		t.Fatalf("task should be finished after Kill: finished=%v err=%v", finished, werr)
	}
}

func TestTaskManagerWaitHonorsContextCancellation(t *testing.T) {
	cfg := &config.Config{Cwd: t.TempDir(), DataDir: t.TempDir()}
	tm := newTestTaskManager(t)

	info, err := tm.Start(cfg, shellSleepCommand(5), false, nil)
	if err != nil {
		t.Fatalf("start task: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	start := time.Now()
	got, finished, werr := tm.Wait(ctx, info.ID, 30*time.Second)
	if werr != nil {
		t.Fatalf("Wait: %v", werr)
	}
	if finished || got.Status != BGStatusRunning {
		t.Fatalf("cancelled wait should report still running: finished=%v info=%+v", finished, got)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("Wait ignored context cancellation: %s", elapsed)
	}
}

func TestTaskManagerWaitDoesNotLeakGoroutines(t *testing.T) {
	cfg := &config.Config{Cwd: t.TempDir(), DataDir: t.TempDir()}
	tm := newTestTaskManager(t)

	info, err := tm.Start(cfg, shellSleepCommand(5), false, nil)
	if err != nil {
		t.Fatalf("start task: %v", err)
	}
	before := runtime.NumGoroutine()
	for i := 0; i < 40; i++ {
		_, finished, werr := tm.Wait(context.Background(), info.ID, 5*time.Millisecond)
		if werr != nil || finished {
			t.Fatalf("iteration %d: finished=%v err=%v", i, finished, werr)
		}
	}
	runtime.GC()
	time.Sleep(30 * time.Millisecond)
	after := runtime.NumGoroutine()
	if after > before+4 {
		t.Fatalf("Wait leaked goroutines: before=%d after=%d", before, after)
	}
}

func TestTaskOutputToolWaitSemantics(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: dir, DataDir: t.TempDir(), Mode: config.ModeBuild, Yes: true})
	tm := newTestTaskManager(t)
	guard := &Guard{Cfg: &cfg, Tasks: tm, Outputs: NewOutputStore(t.TempDir())}
	tool := newTaskOutputTool(guard)

	// Finished task: wait returns as soon as it exits with a completion note.
	quick, err := tm.Start(&cfg, "echo wait-tool-done", false, nil)
	if err != nil {
		t.Fatalf("start quick task: %v", err)
	}
	start := time.Now()
	res := runSimpleTool(t, tool, map[string]any{"id": quick.ID, "wait": true, "timeout_ms": 10000})
	if res.IsError {
		t.Fatalf("task_output wait failed: %s", res.Content)
	}
	if time.Since(start) > 8*time.Second {
		t.Fatalf("task_output wait took too long: %s", time.Since(start))
	}
	if !strings.Contains(res.Content, "已结束") || !strings.Contains(res.Content, "wait-tool-done") {
		t.Fatalf("unexpected completed wait output:\n%s", res.Content)
	}

	// Default wait: passing only id blocks until the process exits without an
	// explicit wait=true.
	deferred, err := tm.Start(&cfg, shellSequential(shellSleepCommand(1), "echo default-wait-done"), false, nil)
	if err != nil {
		t.Fatalf("start deferred task: %v", err)
	}
	start = time.Now()
	res = runSimpleTool(t, tool, map[string]any{"id": deferred.ID, "timeout_ms": 10000})
	if res.IsError {
		t.Fatalf("default task_output wait failed: %s", res.Content)
	}
	if time.Since(start) < 500*time.Millisecond {
		t.Fatalf("task_output without wait should block until exit, returned after %s", time.Since(start))
	}
	if !strings.Contains(res.Content, "已结束") || !strings.Contains(res.Content, "default-wait-done") {
		t.Fatalf("unexpected default-wait output:\n%s", res.Content)
	}

	// Running task: wait times out and reports it is still running; omitting
	// wait still waits when timeout_ms is given.
	slow, err := tm.Start(&cfg, shellSleepCommand(5), false, nil)
	if err != nil {
		t.Fatalf("start slow task: %v", err)
	}
	start = time.Now()
	res = runSimpleTool(t, tool, map[string]any{"id": slow.ID, "timeout_ms": 120})
	if res.IsError {
		t.Fatalf("task_output wait timeout errored: %s", res.Content)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("task_output wait timeout overshot: %s", elapsed)
	}
	if !strings.Contains(res.Content, "仍在运行") || !strings.Contains(res.Content, "running") {
		t.Fatalf("expected still-running note:\n%s", res.Content)
	}

	// Explicit wait=false must not block, even when timeout_ms is present.
	start = time.Now()
	res = runSimpleTool(t, tool, map[string]any{"id": slow.ID, "wait": false, "timeout_ms": 120})
	if res.IsError || time.Since(start) > time.Second {
		t.Fatalf("wait=false task_output blocked or failed: elapsed=%s err=%v content=%s", time.Since(start), res.IsError, res.Content)
	}
	if strings.Contains(res.Content, "仍在运行") {
		t.Fatalf("wait=false output should not include wait note:\n%s", res.Content)
	}
}

func TestTaskOutputConsecutiveWaitBackoffGuidance(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: dir, DataDir: t.TempDir(), Mode: config.ModeBuild, Yes: true})
	tm := newTestTaskManager(t)
	guard := &Guard{Cfg: &cfg, Tasks: tm, Outputs: NewOutputStore(t.TempDir())}
	tool := newTaskOutputTool(guard)

	cmd := shellSequential(shellSleepCommand(1), shellSequential("echo wait-progress-tick", shellSleepCommand(5)))
	info, err := tm.Start(&cfg, cmd, false, nil)
	if err != nil {
		t.Fatalf("start slow task: %v", err)
	}

	first := runSimpleTool(t, tool, map[string]any{"id": info.ID, "timeout_ms": 120})
	if first.IsError || !strings.Contains(first.Content, "仍在运行") {
		t.Fatalf("first wait failed: %s", first.Content)
	}
	if strings.Contains(first.Content, "等待建议") {
		t.Fatalf("first still-running wait should not include backoff guidance:\n%s", first.Content)
	}

	// Let the task emit more output before the second wait so delta guidance
	// reports growth.
	time.Sleep(1200 * time.Millisecond)
	second := runSimpleTool(t, tool, map[string]any{"id": info.ID, "timeout_ms": 120})
	if second.IsError || !strings.Contains(second.Content, "仍在运行") {
		t.Fatalf("second wait failed: %s", second.Content)
	}
	for _, want := range []string{"连续第 2 次等待", "输出变化", "自上次等待超时后新增输出", "退避", "timeout_ms"} {
		if !strings.Contains(second.Content, want) {
			t.Fatalf("second consecutive wait missing %q:\n%s", want, second.Content)
		}
	}

	// Third wait with no fresh output reports the stalled delta.
	third := runSimpleTool(t, tool, map[string]any{"id": info.ID, "timeout_ms": 120})
	if third.IsError {
		t.Fatalf("third wait failed: %s", third.Content)
	}
	for _, want := range []string{"连续第 3 次等待", "自上次等待超时后无新增输出", "kill_task"} {
		if !strings.Contains(third.Content, want) {
			t.Fatalf("third consecutive wait missing %q:\n%s", want, third.Content)
		}
	}
}

func TestTaskOutputConsecutiveWaitCapSaturationGuidance(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: dir, DataDir: t.TempDir(), Mode: config.ModeBuild, Yes: true})
	tm := newTestTaskManager(t)
	tm.logMaxBytes = 256
	guard := &Guard{Cfg: &cfg, Tasks: tm, Outputs: NewOutputStore(t.TempDir())}
	tool := newTaskOutputTool(guard)

	path := filepath.Join(dir, "big.txt")
	if err := os.WriteFile(path, []byte(strings.Repeat("输出", 700)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := shellSequential(shellReadCommand(path), shellSleepCommand(5))
	info, err := tm.Start(&cfg, cmd, false, nil)
	if err != nil {
		t.Fatalf("start capped task: %v", err)
	}
	first := runSimpleTool(t, tool, map[string]any{"id": info.ID, "timeout_ms": 250})
	if first.IsError || !strings.Contains(first.Content, "仍在运行") {
		t.Fatalf("first wait failed: %s", first.Content)
	}
	time.Sleep(200 * time.Millisecond)
	second := runSimpleTool(t, tool, map[string]any{"id": info.ID, "timeout_ms": 250})
	if second.IsError || !strings.Contains(second.Content, "仍在运行") {
		t.Fatalf("second wait failed: %s", second.Content)
	}
	for _, want := range []string{"连续第 2 次等待", "上限", "截断", "不能仅凭无增量判定卡死"} {
		if !strings.Contains(second.Content, want) {
			t.Fatalf("capped wait guidance missing %q:\n%s", want, second.Content)
		}
	}
}

func TestBGTaskInMemoryCapDetected(t *testing.T) {
	task := &bgTask{}
	task.appendOutput([]byte(strings.Repeat("x", maxBGOutputBytes+16)))
	size, capped, capBytes := task.outputProgressLocked()
	if size != maxBGOutputBytes || !capped || capBytes != maxBGOutputBytes {
		t.Fatalf("in-memory cap progress = (size=%d capped=%v cap=%d), want (%d,true,%d)", size, capped, capBytes, maxBGOutputBytes, maxBGOutputBytes)
	}
}
