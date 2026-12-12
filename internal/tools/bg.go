package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

const maxBGOutputBytes = 64 * 1024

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
}

type bgTask struct {
	mu     sync.Mutex
	info   BGTaskInfo
	cancel context.CancelFunc
	buf    []byte
	done   chan struct{}
}

func (t *bgTask) appendOutput(chunk []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, chunk...)
	if len(t.buf) > maxBGOutputBytes {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-maxBGOutputBytes:]...)
	}
}

// TaskManager supervises background shell commands started via `bash(background=true)`.
type TaskManager struct {
	mu    sync.Mutex
	seq   int
	tasks map[string]*bgTask
	order []string
}

func NewTaskManager() *TaskManager {
	return &TaskManager{tasks: map[string]*bgTask{}}
}

func (m *TaskManager) Start(cfg *config.Config, command string, netAllowed bool, onLine func(string)) (BGTaskInfo, error) {
	if m == nil {
		return BGTaskInfo{}, fmt.Errorf("未启用后台任务管理器")
	}
	runCtx, cancel := context.WithCancel(context.Background())

	var cmd *exec.Cmd
	if cfg.Sandbox {
		plan := security.PlanSandbox(command, security.SandboxOptions{Cwd: cfg.Cwd, DataDir: cfg.DataDir, Network: netAllowed})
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
		return BGTaskInfo{}, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return BGTaskInfo{}, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return BGTaskInfo{}, err
	}
	cleanupJob := func() {}
	if cmd.Process != nil {
		cleanupJob = AssignProcessToKillJob(cmd.Process.Pid)
	}
	go func() {
		<-runCtx.Done()
		cleanupJob()
	}()

	m.mu.Lock()
	m.seq++
	id := fmt.Sprintf("bg-%d", m.seq)
	task := &bgTask{
		info: BGTaskInfo{
			ID:        id,
			Command:   command,
			Status:    BGStatusRunning,
			StartedAt: time.Now(),
		},
		cancel: cancel,
		done:   make(chan struct{}),
	}
	m.tasks[id] = task
	m.order = append(m.order, id)
	info := task.info
	m.mu.Unlock()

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
				onLine(fmt.Sprintf("[%s] %s", id, line))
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
		task.mu.Unlock()
		cancel()
		close(task.done)
	}()

	return info, nil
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
	t.mu.Lock()
	info := t.info
	raw := string(t.buf)
	t.mu.Unlock()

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

func newTaskOutputTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "task_output",
		desc:     "查看后台 shell 任务（bash background=true）的状态与最近日志输出；不传 id 则列出所有后台任务。",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"后台任务 ID（如 bg-1）"},"tail":{"type":"integer","description":"返回末尾行数（默认 80）"}}}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			if guard == nil || guard.Tasks == nil {
				return synth.NewToolResult("当前未启用后台任务管理器。"), nil
			}
			id, _ := strArg(args, "id")
			if strings.TrimSpace(id) == "" {
				return synth.NewToolResult(guard.Tasks.RenderSummary()), nil
			}
			tail := intArg(args, "tail", 80)
			info, body, err := guard.Tasks.Output(id, tail)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if strings.TrimSpace(body) == "" {
				body = "(暂无输出)"
			}
			return synth.NewToolResult(fmt.Sprintf("[%s | %s | exit=%d] %s\n%s", info.ID, info.Status, info.ExitCode, info.Command, body)), nil
		},
	}
}

func newKillTaskTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "kill_task",
		desc:     "终止指定的后台 shell 任务。",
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
