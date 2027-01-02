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
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

const runCodeBaseDescription = "仅用于高 ROI 批量场景的 opt-in 脚本工具（默认关闭，需 --run-code 或 FORGE_RUN_CODE=1 显式开启）：多文件聚合、大日志分析、批量变换，用一个脚本调用替代 N 次工具往返。" +
	"默认 language=javascript（别名 js）走 PTC 主路径：脚本在 Forge 进程内的纯 Go JS VM（goja，零 CGO）中执行，不启动宿主 python/node 进程；" +
	"可用 tools.<name>(args) 调用 Forge 工具（含 tools.batch_read，以及注册后挂载的 tools.progress_note）、Promise.all 做同步批量编排（顺序执行，无实际重叠）、tools.parallel([{tool,args},...]) 做真正并发的只读批处理、store(key,value)/load(key) 在单次程序内缓存大结果。" +
	"language=python/node/bash 仍在宿主解释器中运行，受 OS 沙箱与审批策略约束。"

// runCodeUsageGuidance is the applicability boundary the model needs: PTC only
// pays off in high-ROI batch scenarios where one program replaces many tool
// round trips. Wrapping a single native call (or retrying syntax) adds a round
// trip and token overhead without reducing bridge calls, which is exactly the
// degradation seen in the realworld baseline.
const runCodeUsageGuidance = "仅在这些高 ROI 场景使用：多文件聚合（跨多个文件/目录的 grep/glob/read_file/batch_read 合并检索、过滤、去重、计数、排序）、大日志分析（对数万行日志批量匹配、统计与摘录，只回传摘要）、批量变换（对多个文件执行重复的格式化/改写/计算）；把 N 次工具调用合并成一次模型往返。" +
	"不适用（直接调用原生工具）：单次读取/写入/编辑/搜索、只需一个 read_file/write_file/edit_file/grep/glob/list_dir/batch_read 即可完成的任务；不要为了“统一入口”用 run_code 包一层。" +
	"批量脚本优先 tools.parallel([{tool,args},...]) 并发只读调用，并用 store(key,value)/load(key) 或 tools.<name>(args,{store:\"key\"}) 把大结果留在程序内，只把过滤/聚合后的摘要返回。" +
	"脚本保持短小、一次写对；遇到语法错误时修正一次或改回原生工具，不要反复试错。"

// runCodePTCDescription states the JS sandbox boundary: the VM itself has no
// host capabilities, and every tool call re-enters the normal Guard path.
const runCodePTCDescription = "JS PTC 隔离边界：VM 自身没有文件系统、网络、进程或 Go 运行时访问能力；所有读写与命令只能经 tools.read_file / tools.grep / tools.glob / tools.list_dir / tools.batch_read / tools.progress_note（未注册时自动省略）/ tools.write_file / tools.edit_file / tools.bash / tools.web_search 发起。" +
	"这些调用与直接调用工具走完全相同的 Guard 路径：路径沙箱、审批策略（写文件与执行命令照常按规则询问）、写前快照与审计。" +
	"资源上限：墙钟超时（默认 60s，上限 300s）、CPU 时间片配额（默认 60s，只在执行 JS 时计时，比墙钟更紧时才会先触发）、工具调用配额、采样式内存上限（非硬上限，单次超大分配可能在采样前越过）、单次工具结果（4MB）与总输出（16KB 级）截断；超限会终止 VM 并返回明确错误。"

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
	planOpts := security.SandboxOptions{Cwd: cfg.Cwd, DataDir: cfg.DataDir, Network: false}
	initialPlan := planner(runCodeNativeProbe(), planOpts)
	desc := runCodeDescription(initialPlan)
	desc += runCodeLanguageCaveats(planner, planOpts, initialPlan)
	var ptcExec *ptcRegistryExecutor
	if guard != nil {
		ptcExec = newPTCExecutor(cfg, guard)
	}
	return &simpleTool{
		name:     "run_code",
		desc:     desc,
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"language":{"type":"string","enum":["javascript","js","python","node","bash"],"description":"脚本语言，默认 javascript（PTC 进程内沙箱）"},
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
				lang = "javascript"
			}
			timeout := intArg(args, "timeout", 60)
			if timeout < 1 {
				timeout = 1
			} else if timeout > 300 {
				timeout = 300
			}

			// PTC 主路径：进程内纯 Go JS VM，不启动宿主解释器；工具副作用仍
			// 全部经 Guard（路径沙箱/审批/快照/审计）。
			if lang == "javascript" || lang == "js" {
				if ptcExec == nil {
					return synth.NewToolErrorResult("PTC 沙箱不可用：缺少 Guard 上下文，已拒绝执行"), nil
				}
				// This call already runs under the guardedTool write barrier;
				// tell nested PTC tool calls not to re-acquire it. Host python/
				// node/bash modes keep the original lock semantics.
				return runJSPTC(withNestedGuardLock(ctx, guard), code, timeout, ptcExec), nil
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

			// Any plan with a launcher is used, including write-only levels such
			// as the Windows restricted token: the approval gate above decides
			// whether the script may run, the plan decides how it runs.
			var cmd *exec.Cmd
			if plan.File != "" {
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

// runCodeNativeProbe builds a native-looking, POSIX-quoted command used only to
// ask the planner which isolation applies to direct argv execution. The real
// command is planned again once the interpreter and script are known.
func runCodeNativeProbe() string {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return ""
	}
	return runCodeShellCommand([]string{exe, "run_code_probe"})
}

// runCodeDescription states the isolation actually in effect. Platforms without
// a real FS/network sandbox must not advertise the old "workdir-only, offline"
// guarantee, and a write-only level must not be advertised as full isolation.
func runCodeDescription(plan security.SandboxPlan) string {
	var sb strings.Builder
	sb.WriteString(runCodeBaseDescription)
	sb.WriteString(runCodeUsageGuidance)
	sb.WriteString(runCodePTCDescription)
	sb.WriteString("宿主解释器（python/node/bash）：")
	switch {
	case plan.HasRealIsolation():
		sb.WriteString("脚本在 OS 沙箱内执行（")
		sb.WriteString(runCodeIsolationNote(plan))
		sb.WriteString("）：文件写入受限，默认禁止联网。")
	case plan.WriteIsolated():
		// Partial isolation: the exact write/read/network boundary varies by
		// level (Windows allows Everyone-writable dirs, Landlock confines reads
		// but not UDP), so defer to the plan note instead of hardcoding one.
		sb.WriteString("脚本在部分隔离的沙箱内执行（")
		sb.WriteString(runCodeIsolationNote(plan))
		sb.WriteString("）：可写/可读/联网边界以上述说明为准。交互式会话中每次调用仍会强制人工审批；无人工确认通道的运行模式（approval=never / --yes，含 MCP 自动允许）会直接拒绝执行。该工具默认关闭，需 --run-code 或 FORGE_RUN_CODE=1 显式开启。")
	default:
		sb.WriteString("当前平台没有真实的文件系统/网络 OS 隔离（")
		sb.WriteString(runCodeIsolationNote(plan))
		sb.WriteString("）：脚本以当前用户权限直接在宿主机运行，可读写工作目录外的文件并访问网络。交互式会话中每次调用都会强制人工审批；无人工确认通道的运行模式（approval=never / --yes，含 MCP 自动允许）会直接拒绝执行。该工具默认关闭，需 --run-code 或 FORGE_RUN_CODE=1 显式开启。")
	}
	sb.WriteString("返回脚本输出与最终表达式值；宿主模式另含退出码。")
	return sb.String()
}

// runCodeLanguageCaveats names every language whose interpreter cannot be
// sandboxed on this host while the native plan is isolated. The static tool
// description is shared across languages, so it must not let "partial
// isolation" overstate e.g. Windows Git Bash or Node.js.
func runCodeLanguageCaveats(planner runCodePlanner, opts security.SandboxOptions, nativePlan security.SandboxPlan) string {
	if !nativePlan.WriteIsolated() && !nativePlan.HasRealIsolation() {
		return "" // the description already states there is no isolation
	}
	interpreters := []struct{ language, path string }{
		{"python", runCodePythonPath()},
		{"node", runCodeNodePath()},
		{"bash", currentShell().Path},
	}
	if currentShell().Kind == "cmd" {
		interpreters[2].path = ""
	}
	seen := map[string]bool{}
	var sb strings.Builder
	for _, interp := range interpreters {
		if interp.path == "" || seen[interp.path] {
			continue
		}
		seen[interp.path] = true
		plan := planner(runCodeShellCommand([]string{interp.path, "run_code_probe"}), opts)
		if plan.WriteIsolated() || plan.HasRealIsolation() {
			continue
		}
		sb.WriteString("注意：language=" + interp.language + " 在当前平台无法套用沙箱隔离")
		if note := strings.TrimSpace(plan.Note); note != "" {
			sb.WriteString("（" + note + "）")
		}
		sb.WriteString("，实际为无隔离执行，每次调用仍需人工审批。")
	}
	return sb.String()
}

func runCodePythonPath() string {
	if p, err := exec.LookPath("python"); err == nil {
		return p
	}
	if p, err := exec.LookPath("python3"); err == nil {
		return p
	}
	return ""
}

func runCodeNodePath() string {
	if p, err := exec.LookPath("node"); err == nil {
		return p
	}
	return ""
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
	detail := fmt.Sprintf("当前平台无真实沙箱隔离，执行 %s 脚本（高风险：可读写工作目录外的文件并联网）", lang)
	if plan.WriteIsolated() {
		detail = fmt.Sprintf("脚本只做了部分隔离（具体边界见下方说明），执行 %s 脚本", lang)
	}
	choice := guard.confirm(ApprovalPrompt{
		ToolName: "run_code",
		Detail:   detail,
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
		return "已拒绝执行 run_code：当前审批模式没有人工确认通道（approval=never / --yes），而当前沙箱没有完整的文件系统/网络隔离（" + runCodeIsolationNote(plan) + "）。请勿假定脚本已执行；请在交互式会话中（approval=all 或 writes）针对本次调用明确批准。"
	}
	return "已拒绝执行 run_code：当前沙箱没有完整的文件系统/网络隔离（" + runCodeIsolationNote(plan) + "），且未获得人工批准。请勿假定脚本已执行；如确需运行，请在交互式会话中针对本次调用明确批准。"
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
