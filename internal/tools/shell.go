package tools

import (
	"bufio"
	"bytes"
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
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// defaultForegroundTimeout is the foreground bash deadline when the caller did
// not pass an explicit timeout.
func defaultForegroundTimeout(cfg *config.Config) int {
	if cfg != nil && cfg.ShellTimeout > 0 {
		return clampTimeout(cfg.ShellTimeout)
	}
	return 120
}

func clampTimeout(sec int) int {
	if sec < 1 {
		return 1
	}
	if sec > 600 {
		return 600
	}
	return sec
}

// formatBashBody applies output offloading/truncation to a completed command.
func formatBashBody(guard *Guard, raw string) string {
	body := strings.TrimSpace(raw)
	if body == "" {
		return "(无输出)"
	}
	if guard != nil && guard.Outputs != nil {
		return guard.Outputs.FormatOffloaded("bash", body, 16000)
	}
	if trunc, ok := textutil.TruncateBytes(body, 16000); ok {
		body = trunc + "\n…(输出已截断)"
	}
	return body
}

func newBashTool(cfg *config.Config, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "bash",
		desc:     "Run a shell command in the workspace. " + shellHint(currentShell()) + " Runs offline in the OS sandbox when supported (pass network=true if needed); pass background=true for long-running tasks. Timed-out foreground commands auto-handoff to background with a task_id—wait with task_output(id=...) instead of sleep polling.",
		readOnly: false,
		params:   json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"},"timeout":{"type":"integer"},"network":{"type":"boolean"},"background":{"type":"boolean"}},"required":["command"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			command, _ := strArg(args, "command")
			if strings.TrimSpace(command) == "" {
				return synth.NewToolErrorResult("缺少 command 参数"), nil
			}
			netAllowed := boolArg(args, "network") || cfg.SandboxNetwork
			execCfg := cfg
			startCwd := cfg.Cwd
			if guard != nil {
				if persisted := guard.persistentShellCwd(cfg.Cwd); persisted != cfg.Cwd {
					startCwd = persisted
					cp := *cfg
					cp.Cwd = persisted
					execCfg = &cp
				}
			}

			if boolArg(args, "background") {
				if guard == nil || guard.Tasks == nil {
					return synth.NewToolErrorResult("当前运行环境不支持后台任务"), nil
				}
				info, err := guard.Tasks.Start(execCfg, command, netAllowed, guard.OnShellOutput)
				if err != nil {
					return synth.NewToolErrorResult("启动后台任务失败：" + err.Error()), nil
				}
				return synth.NewToolResult(fmt.Sprintf("✓ 已在后台启动任务 %s：%s\n使用 task_output(id=%q, timeout_ms=60000) 阻塞等待完成（默认等待 60s，最长 180s），或传 wait=false 查看实时输出，kill_task(id=%q) 终止任务。", info.ID, info.Command, info.ID, info.ID)), nil
			}

			timeoutSec := clampTimeout(intArg(args, "timeout", defaultForegroundTimeout(cfg)))
			if guard != nil && guard.ExecCommand != nil {
				runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
				defer cancel()
				stdout, stderr, exitCode, err := guard.ExecCommand(runCtx, startCwd, command, time.Duration(timeoutSec)*time.Second, nil)
				if err != nil {
					return synth.NewToolErrorResult("执行后端失败：" + err.Error()), nil
				}
				var bodyParts []string
				if strings.TrimSpace(stdout) != "" {
					bodyParts = append(bodyParts, strings.TrimRight(stdout, "\n"))
				}
				if strings.TrimSpace(stderr) != "" {
					bodyParts = append(bodyParts, "[stderr] "+strings.TrimRight(stderr, "\n"))
				}
				out := fmt.Sprintf("[exit %d]\n%s", exitCode, formatBashBody(guard, strings.Join(bodyParts, "\n")))
				res := synth.NewToolResult(out)
				if exitCode != 0 {
					res.IsError = true
				}
				return res, nil
			}
			spec := currentShell()
			wrapped, marker := command, ""
			if guard != nil {
				wrapped, marker = preparePersistentShellCommand(spec, startCwd, command)
			}
			var extraWritable []string
			if markerDir := persistentShellMarkerDir(marker); markerDir != "" {
				extraWritable = []string{markerDir}
			}
			if guard != nil && guard.Tasks != nil {
				res, handoffID, err := runForegroundBash(ctx, guard, cfg, wrapped, netAllowed, timeoutSec, extraWritable)
				if handoffID != "" {
					// Preserve marker dir until the backgrounded command finishes so its final cwd is collected.
					go func() {
						guard.Tasks.waitDone(handoffID)
						collectPersistentShellCwd(marker, cfg.Cwd, guard)
					}()
				} else {
					collectPersistentShellCwd(marker, cfg.Cwd, guard)
				}
				return res, err
			}

			runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
			defer cancel()

			var cmd *exec.Cmd
			var note string
			if cfg.Sandbox {
				plan := security.PlanSandbox(wrapped, security.SandboxOptions{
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
				argv := append(append([]string{}, spec.Args...), wrapped)
				cmd = exec.CommandContext(runCtx, spec.Path, argv...)
			}
			cmd.Dir = cfg.Cwd
			cmd.Env = security.SanitizeChildEnv(os.Environ())
			configureProcessTree(cmd)

			var stdoutBuf, stderrBuf bytes.Buffer
			var err error
			if guard != nil && guard.OnShellOutput != nil {
				err = runStreamingCmd(cmd, &stdoutBuf, &stderrBuf, guard.OnShellOutput)
			} else {
				cmd.Stdout = &stdoutBuf
				cmd.Stderr = &stderrBuf
				err = cmd.Run()
			}
			collectPersistentShellCwd(marker, cfg.Cwd, guard)

			exitCode := 0
			if err != nil {
				if ee, ok := err.(*exec.ExitError); ok {
					exitCode = ee.ExitCode()
				} else {
					exitCode = -1
				}
			}
			var parts []string
			if stdoutBuf.Len() > 0 {
				parts = append(parts, textutil.DecodeConsoleOutput(stdoutBuf.Bytes()))
			}
			if stderrBuf.Len() > 0 {
				parts = append(parts, "[stderr]\n"+textutil.DecodeConsoleOutput(stderrBuf.Bytes()))
			}
			if runCtx.Err() == context.DeadlineExceeded {
				parts = append(parts, fmt.Sprintf("[超时 %ds，已终止]", timeoutSec))
			} else if runCtx.Err() == context.Canceled {
				parts = append(parts, "[已取消]")
			}
			body := strings.TrimSpace(strings.Join(parts, "\n"))
			if body == "" {
				body = "(无输出)"
			}
			if guard != nil && guard.Outputs != nil {
				body = guard.Outputs.FormatOffloaded("bash", body, 16000)
			} else if trunc, ok := textutil.TruncateBytes(body, 16000); ok {
				body = trunc + "\n…(输出已截断)"
			}
			noteLine := ""
			if note != "" {
				noteLine = "\n[" + note + "]"
			}
			out := fmt.Sprintf("[exit %d]%s\n%s", exitCode, noteLine, body)
			if err != nil {
				return &synth.ToolResult{Content: out, IsError: true}, nil
			}
			return synth.NewToolResult(out), nil
		},
	}
}

// runForegroundBash executes a command through the TaskManager so that reaching
// the foreground deadline hands the live process (and everything it already
// printed) to the background instead of killing it.
func runForegroundBash(
	ctx context.Context,
	guard *Guard,
	cfg *config.Config,
	command string,
	netAllowed bool,
	timeoutSec int,
	extraWritable []string,
) (*synth.ToolResult, string, error) {
	res, err := guard.Tasks.RunForegroundWithOptions(ctx, cfg, command, netAllowed, time.Duration(timeoutSec)*time.Second, guard.OnShellOutput, extraWritable)
	if err != nil {
		return synth.NewToolErrorResult("执行命令失败：" + err.Error()), "", nil
	}
	body := strings.TrimSpace(res.Output)
	if body == "" {
		body = "(无输出)"
	}
	handoffBody := body
	if trunc, ok := textutil.TruncateBytes(handoffBody, 8000); ok {
		handoffBody = trunc + "\n…(输出已截断)"
	}
	switch {
	case res.Handoff:
		logLine := ""
		if res.Info.LogPath != "" {
			logLine = "\n完整日志：" + res.Info.LogPath
		}
		return synth.NewToolResult(fmt.Sprintf(
			"[前台超时 %ds，命令仍在运行，已移交后台任务 %s]\n%s\n\n使用 task_output(id=%q, timeout_ms=60000) 阻塞等待任务结束（默认等待 60s，最长 180s）并查看后续输出，kill_task(id=%q) 终止任务。%s",
			timeoutSec, res.Info.ID, handoffBody, res.Info.ID, res.Info.ID, logLine,
		)), res.Info.ID, nil
	case res.Canceled:
		return &synth.ToolResult{Content: "[已取消]\n" + handoffBody, IsError: true}, "", nil
	}
	noteLine := ""
	if res.Info.Note != "" {
		noteLine = "\n[" + res.Info.Note + "]"
	}
	out := fmt.Sprintf("[exit %d]%s\n%s", res.Info.ExitCode, noteLine, formatBashBody(guard, body))
	if res.Info.LogPath != "" {
		if st, serr := os.Stat(res.Info.LogPath); serr == nil && st.Size() > 16000 {
			out += "\n[完整日志] " + res.Info.LogPath
		}
	}
	if res.Info.ExitCode != 0 || res.Info.Status == BGStatusKilled {
		return &synth.ToolResult{Content: out, IsError: true}, "", nil
	}
	return synth.NewToolResult(out), "", nil
}

func runStreamingCmd(cmd *exec.Cmd, stdoutBuf, stderrBuf *bytes.Buffer, onLine func(string)) error {
	outPipe, err := cmd.StdoutPipe()
	if err != nil {
		cmd.Stdout = stdoutBuf
		cmd.Stderr = stderrBuf
		return cmd.Run()
	}
	errPipe, err := cmd.StderrPipe()
	if err != nil {
		cmd.Stdout = stdoutBuf
		cmd.Stderr = stderrBuf
		return cmd.Run()
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process != nil {
		cleanupJob := AssignProcessToKillJob(cmd.Process.Pid)
		defer cleanupJob()
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	readPipe := func(r io.Reader, dst *bytes.Buffer, prefix string) {
		defer wg.Done()
		br := bufio.NewReaderSize(r, 256*1024)
		if head, err := br.Peek(2); err == nil && len(head) == 2 &&
			((head[0] == 0xFF && head[1] == 0xFE) || (head[0] == 0xFE && head[1] == 0xFF)) {
			// UTF-16 console output (Windows PowerShell redirection) cannot be
			// split on 0x0A safely; collect it whole and decode later.
			mu.Lock()
			_, _ = io.Copy(dst, br)
			mu.Unlock()
			return
		}
		sc := bufio.NewScanner(br)
		sc.Buffer(make([]byte, 4096), 256*1024)
		for sc.Scan() {
			line := textutil.DecodeConsoleOutput(sc.Bytes())
			mu.Lock()
			dst.WriteString(line)
			dst.WriteByte('\n')
			mu.Unlock()
			if onLine != nil {
				onLine(prefix + line)
			}
		}
	}
	wg.Add(2)
	go readPipe(outPipe, stdoutBuf, "")
	go readPipe(errPipe, stderrBuf, "[stderr] ")
	wg.Wait()
	return cmd.Wait()
}
