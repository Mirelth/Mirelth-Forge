package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/ptc"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// ptcErrorOutputBytes bounds every PTC message sent back to the model,
// including JS exceptions and unhandled tool errors. Without it a script could
// throw multi-megabyte text straight into the main context.
const ptcErrorOutputBytes = 16000

func truncatePTCMessage(s string) string {
	trunc, cut := textutil.TruncateBytes(s, ptcErrorOutputBytes)
	if cut {
		return trunc + "\n…(错误信息已截断)"
	}
	return s
}

// ptcReadOnlyTools may run concurrently inside tools.parallel. Write/exec/
// network tools stay serial so approvals and snapshots keep a deterministic
// order.
var ptcReadOnlyTools = map[string]bool{
	"read_file": true,
	"grep":      true,
	"glob":      true,
	"list_dir":  true,
}

// ptcRegistryExecutor adapts a synth.ToolRegistry to the sandbox runtime.
type ptcRegistryExecutor struct {
	reg   *synth.ToolRegistry
	guard *Guard
	names []string
}

// newPTCExecutor builds the guarded tool registry for one run_code tool
// instance: read_file, grep, glob, list_dir, write_file, edit_file, bash,
// web_search. Every call is routed through the same guardedTool wrappers as a
// direct model call, so path sandboxing, approval rules, snapshots, hooks and
// audit keep applying. guard must be non-nil; the JS path fails closed
// otherwise.
func newPTCExecutor(cfg *config.Config, guard *Guard) *ptcRegistryExecutor {
	reg := synth.NewToolRegistry()
	builtins := []*simpleTool{
		newReadFileTool(cfg.Cwd, guard),
		newGrepTool(cfg.Cwd, guard),
		newGlobTool(cfg.Cwd),
		newListDirTool(cfg.Cwd),
		newWriteFileTool(cfg.Cwd, guard),
		newEditFileTool(cfg.Cwd, guard),
		newBashTool(cfg, guard),
		newWebSearchTool(cfg),
	}
	names := make([]string, 0, len(builtins))
	for _, bt := range builtins {
		wrapped := &guardedTool{inner: bt, readOnly: bt.readOnly, guard: guard}
		if err := reg.Register(wrapped); err != nil {
			continue
		}
		names = append(names, bt.name)
	}
	return &ptcRegistryExecutor{reg: reg, guard: guard, names: names}
}

func (e *ptcRegistryExecutor) Names() []string { return e.names }

// ReadOnly gates tools.parallel. In approval=all every call needs a human
// prompt, and concurrent prompts from worker goroutines would race the
// interactive UI, so parallel batches are refused there.
func (e *ptcRegistryExecutor) ReadOnly(name string) bool {
	if !ptcReadOnlyTools[name] {
		return false
	}
	if e.guard != nil && e.guard.Policy != nil && e.guard.Policy.Mode() == config.ApprovalAll {
		return false
	}
	tool, ok := e.reg.Get(name)
	return ok && tool != nil
}

func (e *ptcRegistryExecutor) Execute(ctx context.Context, name string, args map[string]any) ptc.ToolResult {
	tool, ok := e.reg.Get(name)
	if !ok {
		return ptc.ToolResult{Content: "PTC 沙箱未挂载工具：" + name, IsError: true}
	}
	if args == nil {
		args = map[string]any{}
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return ptc.ToolResult{Content: "工具参数序列化失败：" + err.Error(), IsError: true}
	}
	res, err := tool.Execute(ctx, raw)
	if err != nil {
		return ptc.ToolResult{Content: err.Error(), IsError: true}
	}
	if res == nil {
		return ptc.ToolResult{Content: "工具 " + name + " 没有返回结果", IsError: true}
	}
	return ptc.ToolResult{Content: res.Content, IsError: res.IsError}
}

// runJSPTC executes source in the in-process JS sandbox and formats the result
// for the model. Resource limits surface as explicit markers and an error
// result so the model never assumes a partially-run script finished.
func runJSPTC(ctx context.Context, code string, timeout int, exec ptc.Executor) *synth.ToolResult {
	lim := ptc.DefaultLimits()
	lim.Timeout = time.Duration(timeout) * time.Second
	res, err := ptc.Run(ctx, code, exec, lim)
	if err != nil {
		if le, ok := ptc.IsLimit(err); ok {
			label := "已终止 VM"
			switch le.Kind {
			case ptc.LimitTimeout:
				label = fmt.Sprintf("[超时 %s，已终止]", lim.Timeout)
			case ptc.LimitCanceled:
				label = "[已取消，已终止]"
			case ptc.LimitCPU:
				label = fmt.Sprintf("[CPU 时间片配额 %s 耗尽，已终止 VM]", lim.MaxCPUTime)
			case ptc.LimitMemory:
				label = "[内存超限，已终止 VM]"
			case ptc.LimitToolCalls:
				label = fmt.Sprintf("[工具调用超过配额 %d 次，已终止 VM]", lim.MaxToolCalls)
			case ptc.LimitSource:
				label = "[脚本过大，未执行]"
			default:
				label = "[" + string(le.Kind) + "，已终止]"
			}
			return synth.NewToolErrorResult(truncatePTCMessage(fmt.Sprintf("[language=javascript ptc] %s %s\n请勿假定脚本已完整执行。", label, le.Detail)))
		}
		return synth.NewToolErrorResult(truncatePTCMessage("[language=javascript ptc] [js error] " + err.Error()))
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "[language=javascript ptc] 工具调用 %d 次，耗时 %s", res.ToolCalls, res.Duration.Round(time.Millisecond))
	if res.Output != "" {
		sb.WriteString("\n" + res.Output)
	}
	return synth.NewToolResult(sb.String())
}
