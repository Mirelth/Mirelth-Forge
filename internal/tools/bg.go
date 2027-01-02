package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

const (
	// maxBGOutputBytes caps the in-memory fallback kept when a task has no log
	// file (DataDir unset or the log could not be created).
	maxBGOutputBytes = 64 * 1024
	// bgLogDirName is the per-data-dir directory holding complete task logs.
	bgLogDirName = "bg-tasks"
	// bgLogTailBytes bounds how much of a log file is read for one status query.
	bgLogTailBytes = 512 * 1024
	// bgLogForegroundMaxBytes bounds how much a completed foreground command
	// returns inline (the full log stays on disk either way).
	bgLogForegroundMaxBytes = 8 << 20
	// bgLogKeep is how many task logs are retained per data directory.
	bgLogKeep = 200
	// bgLogMaxBytes caps a single task log; once reached, further output is
	// dropped after a marker line so long-running tasks cannot grow unbounded.
	bgLogMaxBytes int64 = 64 << 20
	// bgLogTruncatedMarker is written once when a task log hits its cap.
	bgLogTruncatedMarker = "\n[forge] 输出超过单任务日志上限，后续输出已丢弃\n"
	// bgCompletionLimit bounds the pending completion-event queue.
	bgCompletionLimit = 32
)

type BGTaskStatus string

const (
	BGStatusRunning BGTaskStatus = "running"
	BGStatusExited  BGTaskStatus = "exited"
	BGStatusKilled  BGTaskStatus = "killed"
)

type BGTaskInfo struct {
	ID         string       `json:"id"`
	Command    string       `json:"command"`
	Status     BGTaskStatus `json:"status"`
	ExitCode   int          `json:"exitCode"`
	StartedAt  time.Time    `json:"startedAt"`
	FinishedAt time.Time    `json:"finishedAt,omitempty"`
	// LogPath is the complete output log written under <dataDir>/bg-tasks/.
	LogPath string `json:"logPath,omitempty"`
	// Note carries sandbox annotations (e.g. network isolation) for the caller.
	Note string `json:"note,omitempty"`
}

// BGCompletion is one finished-task notification waiting to be delivered to the
// model. The engine drains these at the next turn boundary (or idle wake) and
// injects them as <background-task-completed> context.
type BGCompletion struct {
	ID         string       `json:"id"`
	Command    string       `json:"command"`
	Status     BGTaskStatus `json:"status"`
	ExitCode   int          `json:"exitCode"`
	StartedAt  time.Time    `json:"startedAt"`
	FinishedAt time.Time    `json:"finishedAt"`
	LogPath    string       `json:"logPath,omitempty"`
	Tail       string       `json:"tail,omitempty"`
}

type bgTask struct {
	mu      sync.Mutex
	info    BGTaskInfo
	cancel  context.CancelFunc
	logPath string
	logFile *os.File
	logMax  int64
	logSize int64
	logFull bool
	buf     []byte
	bufCap  bool
	notify  bool
	done    chan struct{}
	// waitStreak counts consecutive blocking waits that timed out while the
	// task kept running; waitBaseline is the output size observed at the
	// previous timed-out wait so waitDelta reports growth between waits.
	waitStreak   int
	waitBaseline int64
	waitDelta    int64
}

func (t *bgTask) appendOutput(chunk []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.logFile != nil {
		if t.logFull {
			return
		}
		limit := t.logMax
		if limit <= 0 {
			limit = bgLogMaxBytes
		}
		remaining := limit - t.logSize
		if remaining <= 0 {
			t.logFull = true
			_, _ = t.logFile.WriteString(bgLogTruncatedMarker)
			return
		}
		if int64(len(chunk)) > remaining {
			cut := int(remaining)
			for cut > 0 && !utf8.RuneStart(chunk[cut]) {
				cut--
			}
			chunk = chunk[:cut]
			t.logFull = true
		}
		n, _ := t.logFile.Write(chunk)
		t.logSize += int64(n)
		if t.logFull {
			_, _ = t.logFile.WriteString(bgLogTruncatedMarker)
		}
		return
	}
	t.buf = append(t.buf, chunk...)
	if len(t.buf) > maxBGOutputBytes {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-maxBGOutputBytes:]...)
		t.bufCap = true
	}
}

// snapshot returns the task metadata plus everything currently captured.
func (t *bgTask) snapshot() (BGTaskInfo, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.info, t.readOutputLocked()
}

// snapshotFull returns the metadata plus as much output as is safe to inline.
// A foreground command that already finished keeps its entire output.
func (t *bgTask) snapshotFull() (BGTaskInfo, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.info, t.readAllLocked()
}

func (t *bgTask) readOutputLocked() string {
	if t.logPath == "" {
		return string(t.buf)
	}
	return readFileTail(t.logPath, bgLogTailBytes)
}

func (t *bgTask) readAllLocked() string {
	if t.logPath == "" {
		return string(t.buf)
	}
	f, err := os.Open(t.logPath)
	if err != nil {
		return t.readOutputLocked()
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return t.readOutputLocked()
	}
	if st.Size() > bgLogForegroundMaxBytes {
		return readFileTail(t.logPath, bgLogForegroundMaxBytes)
	}
	raw, err := io.ReadAll(f)
	if err != nil {
		return t.readOutputLocked()
	}
	return string(raw)
}

func (t *bgTask) closeLogLocked() {
	if t.logFile != nil {
		_ = t.logFile.Sync()
		_ = t.logFile.Close()
		t.logFile = nil
	}
}

func (t *bgTask) outputSizeLocked() int64 {
	size, _, _ := t.outputProgressLocked()
	return size
}

// outputProgressLocked reports the tracked output byte count plus whether the
// backing store has hit its cap and stopped growing (log truncation or the
// in-memory rolling buffer), so wait guidance can avoid reading a capped 0
// delta as "no progress".
func (t *bgTask) outputProgressLocked() (size int64, capped bool, capBytes int64) {
	if t.logPath != "" {
		limit := t.logMax
		if limit <= 0 {
			limit = bgLogMaxBytes
		}
		return t.logSize, t.logFull, limit
	}
	return int64(len(t.buf)), t.bufCap, maxBGOutputBytes
}

// ForegroundResult reports how a foreground command finished. Handoff marks the
// timeout case where the still-running process was transferred to the
// background instead of being killed.
type ForegroundResult struct {
	Info     BGTaskInfo
	Output   string
	Handoff  bool
	Canceled bool
}

// TaskManager supervises background shell commands started via
// `bash(background=true)` and foreground commands that outlived their timeout.
type TaskManager struct {
	mu          sync.Mutex
	seq         int
	tasks       map[string]*bgTask
	order       []string
	completions []BGCompletion
	// logMaxBytes overrides the per-task log cap; zero uses bgLogMaxBytes.
	logMaxBytes int64
}

func NewTaskManager() *TaskManager {
	return &TaskManager{tasks: map[string]*bgTask{}}
}

func (m *TaskManager) Start(cfg *config.Config, command string, netAllowed bool, onLine func(string)) (BGTaskInfo, error) {
	_, info, err := m.startTask(cfg, command, netAllowed, onLine, true, nil)
	if err != nil {
		return BGTaskInfo{}, err
	}
	return info, nil
}

// RunForeground runs command in the foreground and waits up to timeout. When the
// deadline passes while the process is still running the task is handed off to
// the background (keeping every byte produced so far) rather than killed; only
// an explicit caller cancellation tears the process tree down.
func (m *TaskManager) RunForeground(
	ctx context.Context,
	cfg *config.Config,
	command string,
	netAllowed bool,
	timeout time.Duration,
	onLine func(string),
) (ForegroundResult, error) {
	return m.RunForegroundWithOptions(ctx, cfg, command, netAllowed, timeout, onLine, nil)
}

// RunForegroundWithOptions mirrors RunForeground while allowing callers to
// bind additional host directories writable inside the OS sandbox (such as the
// isolated cwd-persistence marker directory).
func (m *TaskManager) RunForegroundWithOptions(
	ctx context.Context,
	cfg *config.Config,
	command string,
	netAllowed bool,
	timeout time.Duration,
	onLine func(string),
	extraWritable []string,
) (ForegroundResult, error) {
	task, info, err := m.startTask(cfg, command, netAllowed, onLine, false, extraWritable)
	if err != nil {
		return ForegroundResult{}, err
	}
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-task.done:
		doneInfo, out := task.snapshotFull()
		return ForegroundResult{Info: doneInfo, Output: out}, nil
	case <-timer.C:
	case <-ctx.Done():
	}

	if ctx.Err() != nil {
		_ = m.Kill(info.ID)
		killInfo, out := task.snapshot()
		return ForegroundResult{Info: killInfo, Output: out, Canceled: true}, nil
	}

	task.mu.Lock()
	stillRunning := task.info.Status == BGStatusRunning
	if stillRunning {
		task.notify = true
	}
	info = task.info
	task.mu.Unlock()
	if !stillRunning {
		doneInfo, out := task.snapshotFull()
		return ForegroundResult{Info: doneInfo, Output: out}, nil
	}
	_, out := task.snapshot()
	return ForegroundResult{Info: info, Output: out, Handoff: true}, nil
}

func (m *TaskManager) startTask(
	cfg *config.Config,
	command string,
	netAllowed bool,
	onLine func(string),
	notify bool,
	extraWritable []string,
) (*bgTask, BGTaskInfo, error) {
	if m == nil {
		return nil, BGTaskInfo{}, fmt.Errorf("未启用后台任务管理器")
	}
	if cfg == nil {
		return nil, BGTaskInfo{}, fmt.Errorf("缺少运行配置")
	}
	runCtx, cancel := context.WithCancel(context.Background())

	var cmd *exec.Cmd
	var note string
	if cfg.Sandbox {
		plan := security.PlanSandbox(command, security.SandboxOptions{
			Cwd:           cfg.Cwd,
			DataDir:       cfg.DataDir,
			Network:       netAllowed,
			ExtraWritable: extraWritable,
		})
		note = plan.Note
		if plan.File != "" {
			cmd = exec.CommandContext(runCtx, plan.File, plan.Args...)
		}
	}
	if cmd == nil {
		cmd = shellCommand(runCtx, currentShell(), command)
	}
	cmd.Dir = cfg.Cwd
	cmd.Env = security.SanitizeChildEnv(os.Environ())
	configureProcessTree(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, BGTaskInfo{}, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return nil, BGTaskInfo{}, err
	}

	m.mu.Lock()
	m.seq++
	id := fmt.Sprintf("bg-%d", m.seq)
	task := &bgTask{
		info: BGTaskInfo{
			ID:        id,
			Command:   command,
			Status:    BGStatusRunning,
			StartedAt: time.Now(),
			Note:      note,
		},
		cancel: cancel,
		notify: notify,
		done:   make(chan struct{}),
		logMax: m.logMaxBytes,
	}
	task.logPath, task.logFile = openBGLog(cfg.DataDir, id)
	task.info.LogPath = task.logPath
	m.tasks[id] = task
	m.order = append(m.order, id)
	m.mu.Unlock()

	if err := cmd.Start(); err != nil {
		cancel()
		task.mu.Lock()
		task.closeLogLocked()
		task.mu.Unlock()
		m.forget(id)
		return nil, BGTaskInfo{}, err
	}
	cleanupJob := func() {}
	if cmd.Process != nil {
		cleanupJob = AssignProcessToKillJob(cmd.Process.Pid)
	}
	go func() {
		<-runCtx.Done()
		cleanupJob()
	}()

	info := task.info

	var readWG sync.WaitGroup
	pipeReader := func(r io.Reader, prefix string) {
		defer readWG.Done()
		emit := func(line string) {
			line = strings.TrimSuffix(line, "\r")
			if prefix != "" {
				line = prefix + line
			}
			task.appendOutput([]byte(line + "\n"))
			if onLine != nil {
				if notify {
					onLine(fmt.Sprintf("[%s] %s", id, line))
				} else {
					onLine(line)
				}
			}
		}
		br := bufio.NewReaderSize(r, 256*1024)
		if head, err := br.Peek(2); err == nil && textutil.HasUTF16BOM(head) {
			// UTF-16 console output (Windows PowerShell redirection) cannot be
			// split on 0x0A safely; collect it whole and decode later.
			raw, _ := io.ReadAll(br)
			text := strings.TrimRight(textutil.DecodeConsoleOutput(raw), "\r\n")
			if text == "" {
				return
			}
			for _, line := range strings.Split(text, "\n") {
				emit(line)
			}
			return
		}
		sc := bufio.NewScanner(br)
		sc.Buffer(make([]byte, 4096), 256*1024)
		for sc.Scan() {
			emit(textutil.DecodeConsoleOutput(sc.Bytes()))
		}
	}
	readWG.Add(2)
	go pipeReader(stdout, "")
	go pipeReader(stderr, "[stderr] ")

	go func() {
		readWG.Wait()
		werr := cmd.Wait()
		code := 0
		if werr != nil {
			if ee, ok := werr.(*exec.ExitError); ok {
				code = ee.ExitCode()
			} else {
				code = -1
			}
		}
		task.mu.Lock()
		if task.info.Status == BGStatusRunning {
			task.info.Status = BGStatusExited
		}
		task.info.ExitCode = code
		task.info.FinishedAt = time.Now()
		pending := task.notify
		tail := task.readOutputLocked()
		doneInfo := task.info
		task.closeLogLocked()
		// Queue the completion before the task becomes observable as finished:
		// List/Output need task.mu, so an idle drain that sees the exit can no
		// longer race ahead of the notification. Lock order is task.mu ->
		// TaskManager.mu; no manager method holds its lock while waiting for a
		// task lock.
		// A kill is requested by the model itself (kill_task) and already
		// acknowledged there, so it does not need a completion notification.
		if pending && doneInfo.Status != BGStatusKilled {
			m.recordCompletion(BGCompletion{
				ID:         doneInfo.ID,
				Command:    doneInfo.Command,
				Status:     doneInfo.Status,
				ExitCode:   doneInfo.ExitCode,
				StartedAt:  doneInfo.StartedAt,
				FinishedAt: doneInfo.FinishedAt,
				LogPath:    doneInfo.LogPath,
				Tail:       tail,
			})
		}
		task.mu.Unlock()
		cancel()
		if doneInfo.LogPath != "" {
			pruneBGLogs(filepath.Dir(doneInfo.LogPath))
		}
		close(task.done)
	}()

	return task, info, nil
}

// forget drops a task whose process never started.
func (m *TaskManager) forget(id string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	delete(m.tasks, id)
	kept := m.order[:0]
	for _, existing := range m.order {
		if existing != id {
			kept = append(kept, existing)
		}
	}
	m.order = kept
	m.mu.Unlock()
}

func (m *TaskManager) recordCompletion(c BGCompletion) {
	if m == nil {
		return
	}
	tail := strings.TrimRight(c.Tail, "\n")
	if lines := strings.Split(tail, "\n"); len(lines) > 30 {
		tail = strings.Join(lines[len(lines)-30:], "\n")
	}
	if trunc, ok := textutil.TruncateBytes(tail, 4000); ok {
		tail = trunc + "\n…(输出已截断)"
	}
	c.Tail = tail
	m.mu.Lock()
	m.completions = append(m.completions, c)
	if len(m.completions) > bgCompletionLimit {
		m.completions = append([]BGCompletion(nil), m.completions[len(m.completions)-bgCompletionLimit:]...)
	}
	m.mu.Unlock()
}

// waitDone blocks until task id finishes (or returns immediately if unknown).
func (m *TaskManager) waitDone(id string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	t := m.tasks[strings.TrimSpace(id)]
	m.mu.Unlock()
	if t == nil {
		return
	}
	<-t.done
}

// DrainCompletions consumes the finished-task event queue.
func (m *TaskManager) DrainCompletions() []BGCompletion {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.completions) == 0 {
		return nil
	}
	out := append([]BGCompletion(nil), m.completions...)
	m.completions = nil
	return out
}

// Wait blocks until the task finishes or timeout elapses. It returns the
// latest task info and whether the task has finished. The wait selects on the
// task's done channel and a timer (no helper goroutine), so early returns and
// context cancellation leak nothing.
func (m *TaskManager) Wait(ctx context.Context, id string, timeout time.Duration) (BGTaskInfo, bool, error) {
	if m == nil {
		return BGTaskInfo{}, false, fmt.Errorf("未启用后台任务管理器")
	}
	m.mu.Lock()
	t := m.tasks[strings.TrimSpace(id)]
	m.mu.Unlock()
	if t == nil {
		return BGTaskInfo{}, false, fmt.Errorf("未找到后台任务：%s", id)
	}
	if timeout <= 0 {
		info, _ := t.snapshot()
		return info, info.Status != BGStatusRunning, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-t.done:
		t.mu.Lock()
		info := t.info
		t.waitStreak = 0
		t.mu.Unlock()
		return info, true, nil
	case <-timer.C:
	case <-ctx.Done():
	}
	t.mu.Lock()
	info := t.info
	if info.Status == BGStatusRunning {
		t.waitStreak++
		size := t.outputSizeLocked()
		t.waitDelta = size - t.waitBaseline
		t.waitBaseline = size
		t.mu.Unlock()
		return info, false, nil
	}
	t.waitStreak = 0
	t.mu.Unlock()
	return info, true, nil
}

// bgWaitProgress exposes how many consecutive waits timed out for a task and
// how much output arrived since the previous timed-out wait.
type bgWaitProgress struct {
	Streak     int
	DeltaBytes int64
	TotalBytes int64
	Capped     bool
	CapBytes   int64
}

func (m *TaskManager) waitProgress(id string) bgWaitProgress {
	if m == nil {
		return bgWaitProgress{}
	}
	m.mu.Lock()
	t := m.tasks[strings.TrimSpace(id)]
	m.mu.Unlock()
	if t == nil {
		return bgWaitProgress{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	total, capped, capBytes := t.outputProgressLocked()
	return bgWaitProgress{
		Streak:     t.waitStreak,
		DeltaBytes: t.waitDelta,
		TotalBytes: total,
		Capped:     capped,
		CapBytes:   capBytes,
	}
}

func (m *TaskManager) List() []BGTaskInfo {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	ids := append([]string(nil), m.order...)
	tasks := make([]*bgTask, 0, len(ids))
	for _, id := range ids {
		if t := m.tasks[id]; t != nil {
			tasks = append(tasks, t)
		}
	}
	m.mu.Unlock()

	out := make([]BGTaskInfo, 0, len(tasks))
	for _, t := range tasks {
		t.mu.Lock()
		out = append(out, t.info)
		t.mu.Unlock()
	}
	return out
}

func (m *TaskManager) Output(id string, tailLines int) (BGTaskInfo, string, error) {
	if m == nil {
		return BGTaskInfo{}, "", fmt.Errorf("未启用后台任务管理器")
	}
	m.mu.Lock()
	t := m.tasks[strings.TrimSpace(id)]
	m.mu.Unlock()
	if t == nil {
		return BGTaskInfo{}, "", fmt.Errorf("未找到后台任务：%s", id)
	}
	info, raw := t.snapshot()

	if tailLines > 0 {
		lines := strings.Split(strings.TrimRight(raw, "\n"), "\n")
		if len(lines) > tailLines {
			lines = lines[len(lines)-tailLines:]
		}
		raw = strings.Join(lines, "\n")
	}
	if trunc, ok := textutil.TruncateBytes(raw, 16000); ok {
		raw = trunc + "\n…(输出已截断)"
	}
	return info, raw, nil
}

func (m *TaskManager) Kill(id string) error {
	if m == nil {
		return fmt.Errorf("未启用后台任务管理器")
	}
	m.mu.Lock()
	t := m.tasks[strings.TrimSpace(id)]
	m.mu.Unlock()
	if t == nil {
		return fmt.Errorf("未找到后台任务：%s", id)
	}
	t.mu.Lock()
	if t.info.Status == BGStatusRunning {
		t.info.Status = BGStatusKilled
		t.cancel()
	}
	t.mu.Unlock()
	select {
	case <-t.done:
	case <-time.After(2 * time.Second):
	}
	return nil
}

func (m *TaskManager) KillAll() {
	if m == nil {
		return
	}
	for _, info := range m.List() {
		if info.Status == BGStatusRunning {
			_ = m.Kill(info.ID)
		}
	}
}

func (m *TaskManager) RenderSummary() string {
	list := m.List()
	if len(list) == 0 {
		return "当前没有后台任务。"
	}
	var sb strings.Builder
	for i, it := range list {
		if i > 0 {
			sb.WriteByte('\n')
		}
		dur := time.Since(it.StartedAt)
		if !it.FinishedAt.IsZero() {
			dur = it.FinishedAt.Sub(it.StartedAt)
		}
		fmt.Fprintf(&sb, "  %s  [%-7s exit=%d %.1fs]  %s", it.ID, it.Status, it.ExitCode, dur.Seconds(), it.Command)
	}
	return sb.String()
}

// openBGLog creates <dataDir>/bg-tasks/<id>-<nanos>.log for a task. When no
// data directory is available the task falls back to an in-memory tail.
func openBGLog(dataDir, id string) (string, *os.File) {
	if strings.TrimSpace(dataDir) == "" {
		return "", nil
	}
	dir := filepath.Join(dataDir, bgLogDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil
	}
	path := filepath.Join(dir, id+"-"+strconv.FormatInt(time.Now().UnixNano(), 10)+".log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", nil
	}
	return path, f
}

// pruneBGLogs keeps the newest bgLogKeep task logs in dir so long sessions do
// not accumulate unbounded output files.
func pruneBGLogs(dir string) {
	if strings.TrimSpace(dir) == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) <= bgLogKeep {
		return
	}
	type logEntry struct {
		path string
		mod  time.Time
	}
	files := make([]logEntry, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".log") {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		files = append(files, logEntry{filepath.Join(dir, e.Name()), info.ModTime()})
	}
	if len(files) <= bgLogKeep {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })
	for i := 0; i < len(files)-bgLogKeep; i++ {
		_ = os.Remove(files[i].path)
	}
}

// readFileTail returns at most maxBytes from the end of path, dropping the first
// partial line when the file was cut.
func readFileTail(path string, maxBytes int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	size := st.Size()
	start := int64(0)
	truncated := false
	if size > int64(maxBytes) {
		start = size - int64(maxBytes)
		truncated = true
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(f, size-start))
	if err != nil {
		return ""
	}
	text := string(raw)
	if truncated {
		if idx := strings.IndexByte(text, '\n'); idx >= 0 {
			text = text[idx+1:]
		} else {
			text = ""
		}
	}
	return text
}

const (
	bgWaitDefaultMS = 60_000
	bgWaitMaxMS     = 180_000
	bgWaitMinMS     = 50
)

// clampBGWaitMS bounds a requested blocking wait for task_output.
func clampBGWaitMS(ms int) int {
	if ms <= 0 {
		return bgWaitDefaultMS
	}
	if ms < bgWaitMinMS {
		return bgWaitMinMS
	}
	if ms > bgWaitMaxMS {
		return bgWaitMaxMS
	}
	return ms
}

func newTaskOutputTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "task_output",
		desc:     "Inspect background shell tasks (list all when id is omitted). With id, blocks until exit (timeout_ms default 60000, max 180000); pass wait=false for an immediate snapshot.",
		readOnly: true,
		params: json.RawMessage(`{"type":"object","properties":{
			"id":{"type":"string","description":"后台任务 ID（如 bg-1）"},
			"tail":{"type":"integer","description":"返回末尾行数（默认 80）"},
			"wait":{"type":"boolean","description":"传 id 时默认 true（阻塞等待任务结束或超时）；显式传 false 立即返回当前状态与输出"},
			"timeout_ms":{"type":"integer","description":"阻塞等待上限（毫秒，默认 60000，最大 180000）"}
		}}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			if guard == nil || guard.Tasks == nil {
				return synth.NewToolResult("当前未启用后台任务管理器。"), nil
			}
			id, _ := strArg(args, "id")
			if strings.TrimSpace(id) == "" {
				return synth.NewToolResult(guard.Tasks.RenderSummary()), nil
			}
			wait := true
			if _, ok := args["wait"]; ok {
				wait = boolArg(args, "wait")
			}
			waitNote := ""
			if wait {
				timeoutMS := intArg(args, "timeout_ms", 0)
				waitMS := clampBGWaitMS(timeoutMS)
				info, finished, werr := guard.Tasks.Wait(ctx, id, time.Duration(waitMS)*time.Millisecond)
				if werr != nil {
					return synth.NewToolErrorResult(werr.Error()), nil
				}
				if finished {
					waitNote = fmt.Sprintf("[等待完成：任务 %s 已结束（exit=%d）]\n", info.ID, info.ExitCode)
				} else {
					prog := guard.Tasks.waitProgress(id)
					if prog.Streak >= 2 {
						change := "自上次等待超时后无新增输出（0 字节）"
						if prog.DeltaBytes > 0 {
							change = fmt.Sprintf("自上次等待超时后新增输出 %d 字节", prog.DeltaBytes)
						}
						capNote := ""
						if prog.Capped {
							capNote = fmt.Sprintf("；注意：任务输出已达 %d 字节上限并被截断，增量与累计字节可能停滞，不能仅凭无增量判定卡死", prog.CapBytes)
						}
						waitNote = fmt.Sprintf(
							"[已等待 %dms，任务 %s 仍在运行（连续第 %d 次等待未结束）]\n[等待建议] 输出变化：%s（累计 %d 字节，增量为距上次等待超时以来的变化%s）。请对比两次等待的输出增量：若有新增输出说明任务仍在推进，可按退避策略延长 timeout_ms（建议 2 倍退避，上限 %dms）后再次等待；若无新增输出，检查命令是否卡在交互提示或死锁，必要时 kill_task 并调整命令，或先处理其他工作，避免持续空转轮询。\n",
							waitMS, info.ID, prog.Streak, change, prog.TotalBytes, capNote, bgWaitMaxMS,
						)
					} else {
						waitNote = fmt.Sprintf("[已等待 %dms，任务 %s 仍在运行；可再次调用 task_output(id=%q, timeout_ms=%d)，或先处理其他工作]\n", waitMS, info.ID, info.ID, bgWaitMaxMS)
					}
				}
			}
			tail := intArg(args, "tail", 80)
			info, body, err := guard.Tasks.Output(id, tail)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if strings.TrimSpace(body) == "" {
				body = "(暂无输出)"
			}
			logLine := ""
			if info.LogPath != "" {
				logLine = "\n[完整日志] " + info.LogPath
			}
			return synth.NewToolResult(waitNote + fmt.Sprintf("[%s | %s | exit=%d] %s\n%s%s", info.ID, info.Status, info.ExitCode, info.Command, body, logLine)), nil
		},
	}
}

func newKillTaskTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "kill_task",
		desc:     "Terminate a background shell task by id.",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"后台任务 ID（如 bg-1）"}},"required":["id"]}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			if guard == nil || guard.Tasks == nil {
				return synth.NewToolErrorResult("当前未启用后台任务管理器"), nil
			}
			id, _ := strArg(args, "id")
			if err := guard.Tasks.Kill(id); err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult("✓ 已终止后台任务 " + id), nil
		},
	}
}
