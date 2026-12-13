package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
)

// shellSleepCommand builds a portable "wait N seconds" command for the active
// shell.
func shellSleepCommand(sec int) string {
	if runtime.GOOS == "windows" && currentShell().Kind == "cmd" {
		return fmt.Sprintf("ping -n %d 127.0.0.1 >nul", sec+1)
	}
	return fmt.Sprintf("sleep %d", sec)
}

// shellReadCommand builds a portable "print this file" command.
func shellReadCommand(path string) string {
	if runtime.GOOS == "windows" && currentShell().Kind == "cmd" {
		return `type "` + path + `"`
	}
	return `cat "` + filepath.ToSlash(path) + `"`
}

// shellSequential joins two commands with the active shell's separator.
func shellSequential(first, second string) string {
	if runtime.GOOS == "windows" && currentShell().Kind == "cmd" {
		return first + " & " + second
	}
	return first + " && " + second
}

// newTestTaskManager returns a manager whose tasks are killed at test end.
func newTestTaskManager(t *testing.T) *TaskManager {
	t.Helper()
	tm := NewTaskManager()
	t.Cleanup(tm.KillAll)
	return tm
}

// waitTaskFinished polls until the task leaves the running state.
func waitTaskFinished(t *testing.T, tm *TaskManager, id string, timeout time.Duration) BGTaskInfo {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		for _, info := range tm.List() {
			if info.ID == id && info.Status != BGStatusRunning {
				return info
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s still running after %s", id, timeout)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTaskManagerWritesLogFileAndQueuesCompletion(t *testing.T) {
	cfg := &config.Config{Cwd: t.TempDir(), DataDir: t.TempDir()}
	tm := newTestTaskManager(t)

	info, err := tm.Start(cfg, "echo bg-log-marker", false, nil)
	if err != nil {
		t.Fatalf("start background task: %v", err)
	}
	if info.LogPath == "" {
		t.Fatal("expected an independent log file for the task")
	}
	if !strings.HasPrefix(info.LogPath, filepath.Join(cfg.DataDir, bgLogDirName)) {
		t.Fatalf("log path %q is not under %s", info.LogPath, bgLogDirName)
	}

	finished := waitTaskFinished(t, tm, info.ID, 20*time.Second)
	raw, err := os.ReadFile(finished.LogPath)
	if err != nil {
		t.Fatalf("read task log: %v", err)
	}
	if !strings.Contains(string(raw), "bg-log-marker") {
		t.Fatalf("task log missing output:\n%s", raw)
	}

	completions := tm.DrainCompletions()
	if len(completions) != 1 {
		t.Fatalf("expected 1 completion event, got %d", len(completions))
	}
	got := completions[0]
	if got.ID != info.ID || got.ExitCode != 0 || got.Status != BGStatusExited {
		t.Fatalf("unexpected completion event: %+v", got)
	}
	if !strings.Contains(got.Tail, "bg-log-marker") || got.LogPath != finished.LogPath {
		t.Fatalf("completion event lost output/log: %+v", got)
	}
	if again := tm.DrainCompletions(); len(again) != 0 {
		t.Fatalf("drain must consume the queue, got %d more", len(again))
	}
}

func TestTaskLogFileKeepsOutputBeyondMemoryTail(t *testing.T) {
	cfg := &config.Config{Cwd: t.TempDir(), DataDir: t.TempDir()}
	tm := newTestTaskManager(t)

	path := filepath.Join(cfg.Cwd, "big-output.txt")
	var sb strings.Builder
	sb.WriteString("FIRST_MARKER\n")
	for i := 0; i < 6000; i++ {
		sb.WriteString(strings.Repeat("x", 40))
		sb.WriteByte('\n')
	}
	sb.WriteString("LAST_MARKER\n")
	if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := tm.RunForeground(context.Background(), cfg, shellReadCommand(path), false, 30*time.Second, nil)
	if err != nil {
		t.Fatalf("run foreground: %v", err)
	}
	if res.Handoff {
		t.Fatal("fast command should not be handed off")
	}
	for _, want := range []string{"FIRST_MARKER", "LAST_MARKER"} {
		if !strings.Contains(res.Output, want) {
			t.Fatalf("foreground output lost %q", want)
		}
	}
	st, err := os.Stat(res.Info.LogPath)
	if err != nil {
		t.Fatalf("stat task log: %v", err)
	}
	if st.Size() <= maxBGOutputBytes {
		t.Fatalf("log file only kept %d bytes, the 64KB memory tail would have truncated it", st.Size())
	}
}

func TestForegroundTimeoutHandsOffInsteadOfKilling(t *testing.T) {
	cfg := &config.Config{Cwd: t.TempDir(), DataDir: t.TempDir()}
	tm := newTestTaskManager(t)

	cmd := shellSequential("echo before-handoff", shellSleepCommand(6))
	res, err := tm.RunForeground(context.Background(), cfg, cmd, false, 3*time.Second, nil)
	if err != nil {
		t.Fatalf("run foreground: %v", err)
	}
	if !res.Handoff {
		t.Fatalf("expected the timeout to hand the process off, got %+v", res)
	}
	if res.Info.Status != BGStatusRunning {
		t.Fatalf("handed-off task should still run, got %s", res.Info.Status)
	}
	if !strings.Contains(res.Output, "before-handoff") {
		t.Fatalf("output produced before the timeout was lost:\n%s", res.Output)
	}

	finished := waitTaskFinished(t, tm, res.Info.ID, 40*time.Second)
	if finished.Status != BGStatusExited || finished.ExitCode != 0 {
		t.Fatalf("handed-off task did not finish cleanly: %+v", finished)
	}
	completions := tm.DrainCompletions()
	if len(completions) != 1 || completions[0].ID != res.Info.ID {
		t.Fatalf("handed-off completion missing: %+v", completions)
	}
}

func TestForegroundCancelStillKillsTask(t *testing.T) {
	cfg := &config.Config{Cwd: t.TempDir(), DataDir: t.TempDir()}
	tm := newTestTaskManager(t)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	res, err := tm.RunForeground(ctx, cfg, shellSleepCommand(30), false, 30*time.Second, nil)
	if err != nil {
		t.Fatalf("run foreground: %v", err)
	}
	if !res.Canceled {
		t.Fatalf("expected cancellation, got %+v", res)
	}
	finished := waitTaskFinished(t, tm, res.Info.ID, 10*time.Second)
	if finished.Status != BGStatusKilled {
		t.Fatalf("cancelled task status = %s, want killed", finished.Status)
	}
	if completions := tm.DrainCompletions(); len(completions) != 0 {
		t.Fatalf("an explicit kill should not queue a completion: %+v", completions)
	}
}

func TestBashToolTimeoutHandsOffToBackground(t *testing.T) {
	cfg := &config.Config{Cwd: t.TempDir(), DataDir: t.TempDir()}
	guard := &Guard{Cfg: cfg, Policy: security.NewPolicy(config.ApprovalNever), Tasks: newTestTaskManager(t)}
	tool := newBashTool(cfg, guard)

	args, err := json.Marshal(map[string]any{"command": shellSleepCommand(5), "timeout": 1})
	if err != nil {
		t.Fatal(err)
	}
	result, err := tool.Execute(context.Background(), args)
	if err != nil {
		t.Fatalf("bash tool returned error: %v", err)
	}
	if result.IsError {
		t.Fatalf("timeout handoff should be a normal result, got error: %s", result.Content)
	}
	for _, want := range []string{"已移交后台任务", "task_output", "kill_task", "bg-1"} {
		if !strings.Contains(result.Content, want) {
			t.Fatalf("handoff result missing %q:\n%s", want, result.Content)
		}
	}
	list := guard.Tasks.List()
	if len(list) != 1 || list[0].Status != BGStatusRunning {
		t.Fatalf("expected one running background task, got %+v", list)
	}
}

func TestTaskLogCapsBytesAndWritesMarker(t *testing.T) {
	cfg := &config.Config{Cwd: t.TempDir(), DataDir: t.TempDir()}
	tm := newTestTaskManager(t)
	tm.logMaxBytes = 256

	path := filepath.Join(cfg.Cwd, "large-line.txt")
	if err := os.WriteFile(path, []byte(strings.Repeat("输出", 700)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := tm.Start(cfg, shellReadCommand(path), false, nil)
	if err != nil {
		t.Fatalf("start background task: %v", err)
	}
	finished := waitTaskFinished(t, tm, info.ID, 20*time.Second)
	raw, err := os.ReadFile(finished.LogPath)
	if err != nil {
		t.Fatalf("read task log: %v", err)
	}
	if !strings.Contains(string(raw), "输出超过单任务日志上限") {
		t.Fatalf("capped log is missing the truncation marker:\n%s", raw)
	}
	if !utf8.Valid(raw) {
		t.Fatal("capped log split a multi-byte rune")
	}
	if max := tm.logMaxBytes + int64(len(bgLogTruncatedMarker)); int64(len(raw)) > max {
		t.Fatalf("log grew past the cap: %d bytes > %d", len(raw), max)
	}
	if strings.Count(string(raw), "输出超过单任务日志上限") != 1 {
		t.Fatalf("truncation marker should be written once:\n%s", raw)
	}
}
