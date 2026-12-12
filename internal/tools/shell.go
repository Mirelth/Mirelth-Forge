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
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

func newBashTool(cfg *config.Config, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "bash",
		desc:     "在工作目录中执行 shell 命令（测试、构建、git 状态等）。" + shellHint(currentShell()) + " 平台支持时默认在 OS 沙箱断网执行；确需联网传 network=true；长驻服务或后台测试传 background=true 并用 task_output/kill_task 管理。",
		readOnly: false,
		params:   json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"},"timeout":{"type":"integer"},"network":{"type":"boolean"},"background":{"type":"boolean"}},"required":["command"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			command, _ := strArg(args, "command")
			if strings.TrimSpace(command) == "" {
				return synth.NewToolErrorResult("缺少 command 参数"), nil
			}
			netAllowed := boolArg(args, "network") || cfg.SandboxNetwork

			if boolArg(args, "background") {
				if guard == nil || guard.Tasks == nil {
					return synth.NewToolErrorResult("当前运行环境不支持后台任务"), nil
				}
				info, err := guard.Tasks.Start(cfg, command, netAllowed, guard.OnShellOutput)
				if err != nil {
					return synth.NewToolErrorResult("启动后台任务失败：" + err.Error()), nil
				}
				return synth.NewToolResult(fmt.Sprintf("✓ 已在后台启动任务 %s：%s\n使用 task_output(id=%q) 查看实时输出，kill_task(id=%q) 终止任务。", info.ID, info.Command, info.ID, info.ID)), nil
			}

			timeoutSec := intArg(args, "timeout", 120)
			if timeoutSec < 1 {
				timeoutSec = 1
			} else if timeoutSec > 600 {
				timeoutSec = 600
			}

			runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
			defer cancel()

			var cmd *exec.Cmd
			var note string
			if cfg.Sandbox {
				plan := security.PlanSandbox(command, security.SandboxOptions{Cwd: cfg.Cwd, DataDir: cfg.DataDir, Network: netAllowed})
				note = plan.Note
				if plan.File != "" {
					cmd = exec.CommandContext(runCtx, plan.File, plan.Args...)
				}
			}
			if cmd == nil {
				spec := currentShell()
				argv := append(append([]string{}, spec.Args...), command)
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
