package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

const runCodeBaseDescription = "执行一段脚本完成多步操作（数据处理、批量文件变换、计算），只产生一次工具往返。语言支持 python（默认）/ node / bash。"

// runCodePlanner resolves the OS sandbox plan for a run_code invocation.
// It is injectable so tests can exercise both the real-sandbox wrapping path
// and the unsandboxed forced-approval path deterministically.
type runCodePlanner func(command string, opts security.SandboxOptions) security.SandboxPlan

// newRunCodeTool implements programmatic tool use: one call can run a whole
// script (loops, parsing, file transforms) instead of dozens of tool round
// trips. It is opt-in via --run-code / FORGE_RUN_CODE=1 because it executes
// host interpreters.
func newRunCodeTool(cfg *config.Config, guard *Guard) *simpleTool {
	return newRunCodeToolWithPlanner(cfg, guard, security.PlanSandbox)
}

func newRunCodeToolWithPlanner(cfg *config.Config, guard *Guard, planner runCodePlanner) *simpleTool {
	if planner == nil {
		planner = security.PlanSandbox
	}
	initialPlan := planner("", security.SandboxOptions{Cwd: cfg.Cwd, DataDir: cfg.DataDir, Network: false})
	return &simpleTool{
		name:     "run_code",
		desc:     runCodeDescription(initialPlan),
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"language":{"type":"string","enum":["python","node","bash"],"description":"脚本语言，默认 python"},
				"code":{"type":"string","description":"要执行的脚本内容"},
				"timeout":{"type":"integer","description":"超时秒数（默认 60，上限 300）"}
			},
			"required":["code"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			code, _ := strArg(args, "code")
			if strings.TrimSpace(code) == "" {
				return synth.NewToolErrorResult("缺少 code 参数"), nil
			}
			lang, _ := strArg(args, "language")
			lang = strings.ToLower(strings.TrimSpace(lang))
			if lang == "" {
				lang = "python"
			}
			timeout := intArg(args, "timeout", 60)
			if timeout < 1 {
				timeout = 1
			} else if timeout > 300 {
				timeout = 300
			}

			ext := ".py"
			var argv []string
			switch lang {
			case "python":
				py, err := exec.LookPath("python")
				if err != nil {
					if py3, e2 := exec.LookPath("python3"); e2 == nil {
						py = py3
					} else {
						return synth.NewToolErrorResult("未找到 python 解释器"), nil
					}
				}
				argv = []string{py}
			case "node":
				node, err := exec.LookPath("node")
				if err != nil {
					return synth.NewToolErrorResult("未找到 node 解释器"), nil
				}
				ext = ".mjs"
				argv = []string{node}
			case "bash":
				spec := currentShell()
				ext = ".sh"
				if spec.Kind == "cmd" {
					return synth.NewToolErrorResult("当前平台没有可用的 bash；改用 language=python 或安装 Git Bash"), nil
				}
				argv = []string{spec.Path}
			default:
				return synth.NewToolErrorResult("不支持的 language：" + lang), nil
			}

			dir, err := os.MkdirTemp("", "forge-run-code-*")
			if err != nil {
				return synth.NewToolErrorResult("创建临时目录失败：" + err.Error()), nil
			}
			defer os.RemoveAll(dir)
			script := filepath.Join(dir, "script"+ext)
			argv = append(argv, script)

			plan := planner(runCodeShellCommand(argv), security.SandboxOptions{
				Cwd:           cfg.Cwd,
				DataDir:       cfg.DataDir,
				Network:       false,
				ExtraWritable: []string{dir},
			})
			if !plan.HasRealIsolation() {
				if !runCodeApproveUnisolated(cfg, guard, lang, code, plan) {
					return synth.NewToolErrorResult(runCodeDeniedMessage(cfg, plan)), nil
				}
			}
			if err := os.WriteFile(script, []byte(code), 0o600); err != nil {
				return synth.NewToolErrorResult("写入脚本失败：" + err.Error()), nil
			}

			runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
			defer cancel()

			var cmd *exec.Cmd
			if plan.HasRealIsolation() {
				cmd = exec.CommandContext(runCtx, plan.File, plan.Args...)
			} else {
				cmd = exec.CommandContext(runCtx, argv[0], argv[1:]...)
			}
			cmd.Dir = cfg.Cwd
			cmd.Env = security.SanitizeChildEnv(os.Environ())
			configureProcessTree(cmd)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			runErr := cmd.Run()
			exit := 0
			if runErr != nil {
				if ee, ok := runErr.(*exec.ExitError); ok {
					exit = ee.ExitCode()
				} else {
					exit = -1
				}
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "[exit %d] language=%s", exit, lang)
			if note := strings.TrimSpace(plan.Note); note != "" {
				sb.WriteString("\n[" + note + "]")
			}
			if stdout.Len() > 0 {
				sb.WriteString("\n" + textutil.DecodeConsoleOutput(stdout.Bytes()))
			}
			if stderr.Len() > 0 {
				sb.WriteString("\n[stderr]\n" + textutil.DecodeConsoleOutput(stderr.Bytes()))
			}
			if runCtx.Err() == context.DeadlineExceeded {
				fmt.Fprintf(&sb, "\n[超时 %ds，已终止]", timeout)
			}
			out := strings.TrimSpace(sb.String())
			if trunc, ok := textutil.TruncateBytes(out, 16000); ok {
				out = trunc + "\n…(输出已截断)"
			}
			if runErr != nil {
				return &synth.ToolResult{Content: out, IsError: true}, nil
			}
			return synth.NewToolResult(out), nil
		},
	}
}

// runCodeDescription states the isolation actually in effect. Platforms without
// a real FS/network sandbox must not advertise the old "workdir-only, offline"
// guarantee.
func runCodeDescription(plan security.SandboxPlan) string {
	var sb strings.Builder
	sb.WriteString(runCodeBaseDescription)
	if plan.HasRealIsolation() {
		sb.WriteString("脚本在 OS 沙箱内执行（")
		sb.WriteString(runCodeIsolationNote(plan))
		sb.WriteString("）：文件写入受限，默认禁止联网。")
	} else {
		sb.WriteString("当前平台没有真实的文件系统/网络 OS 隔离（")
		sb.WriteString(runCodeIsolationNote(plan))
		sb.WriteString("）：脚本以当前用户权限直接在宿主机运行，可读写工作目录外的文件并访问网络。交互式会话中每次调用都会强制人工审批；无人工确认通道的运行模式（approval=never / --yes，含 MCP 自动允许）会直接拒绝执行。该工具默认关闭，需 --run-code 或 FORGE_RUN_CODE=1 显式开启。")
	}
	sb.WriteString("返回 stdout+stderr 与退出码。")
	return sb.String()
}

func runCodeIsolationNote(plan security.SandboxPlan) string {
	if note := strings.TrimSpace(plan.Note); note != "" {
		return note
	}
	return "未检测到可用的 OS 沙箱"
}

func runCodeApprovalPreview(code string, plan security.SandboxPlan) string {
	trimmed := strings.TrimSpace(code)
	if trunc, ok := textutil.TruncateRunes(trimmed, 4000); ok {
		trimmed = trunc + "\n…(脚本已截断)"
	}
	return "实际隔离级别：" + runCodeIsolationNote(plan) + "\n\n" + trimmed
}

// runCodeApproveUnisolated always asks a human in interactive approval modes.
// approval=never (--yes, and the MCP allowAll mapping) has no human channel, so
// it is refused outright instead of trusting a Confirmer that returns Yes; a
// nil guard or missing Confirm fails closed.
func runCodeApproveUnisolated(cfg *config.Config, guard *Guard, lang, code string, plan security.SandboxPlan) bool {
	if cfg.Approval == config.ApprovalNever {
		return false
	}
	choice := guard.confirm(ApprovalPrompt{
		ToolName: "run_code",
		Detail:   fmt.Sprintf("当前平台无真实沙箱隔离，执行 %s 脚本（高风险：可读写工作目录外的文件并联网）", lang),
		Preview:  runCodeApprovalPreview(code, plan),
	})
	switch choice {
	case ChoiceYes, ChoiceAlways, ChoicePersist:
		return true
	default:
		return false
	}
}

func runCodeDeniedMessage(cfg *config.Config, plan security.SandboxPlan) string {
	if cfg.Approval == config.ApprovalNever {
		return "已拒绝执行 run_code：当前审批模式没有人工确认通道（approval=never / --yes），而当前平台没有真实的文件系统/网络 OS 隔离（" + runCodeIsolationNote(plan) + "）。请勿假定脚本已执行；请在交互式会话中（approval=all 或 writes）针对本次调用明确批准。"
	}
	return "已拒绝执行 run_code：当前平台没有真实的文件系统/网络 OS 隔离（" + runCodeIsolationNote(plan) + "），且未获得人工批准。请勿假定脚本已执行；如确需运行，请在交互式会话中针对本次调用明确批准。"
}

// runCodeShellCommand builds the /bin/sh -c payload consumed by the
// seatbelt/bubblewrap plans.
func runCodeShellCommand(argv []string) string {
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = posixSingleQuote(arg)
	}
	return strings.Join(quoted, " ")
}

func posixSingleQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// runCodeEnabled reports whether the opt-in run_code tool is enabled.
func runCodeEnabled(cfg *config.Config) bool {
	if cfg != nil && cfg.RunCode {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_RUN_CODE"))) {
	case "1", "on", "true", "yes":
		return true
	}
	return false
}
