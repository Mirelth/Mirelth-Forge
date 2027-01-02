package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/ptc"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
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

// PTCUsageSnapshot separates the two call layers an A/B run must report:
// model-issued run_code invocations and the tools.* calls the sandbox bridges
// back into Forge. One program can contain many bridged calls, so counting
// only tool calls (or only run_code calls) hides whether PTC batched anything.
type PTCUsageSnapshot struct {
	// RunCodeCalls counts model-initiated run_code invocations that reached PTC.
	RunCodeCalls int
	// BridgedCalls counts tools.* calls actually executed through the bridge.
	BridgedCalls int
	// FailedBridgedCalls is the subset of BridgedCalls that returned an error.
	FailedBridgedCalls int
	// ParallelBatches counts tools.parallel batches that were accepted and run.
	ParallelBatches int
}

// ptcUsage is the per-run_code-instance counter behind PTCUsageSnapshot. It
// lives with the tool instance for the session; no package-global state.
type ptcUsage struct {
	runCodeCalls       atomic.Int64
	bridgedCalls       atomic.Int64
	failedBridgedCalls atomic.Int64
	parallelBatches    atomic.Int64
}

func (u *ptcUsage) snapshot() PTCUsageSnapshot {
	if u == nil {
		return PTCUsageSnapshot{}
	}
	return PTCUsageSnapshot{
		RunCodeCalls:       int(u.runCodeCalls.Load()),
		BridgedCalls:       int(u.bridgedCalls.Load()),
		FailedBridgedCalls: int(u.failedBridgedCalls.Load()),
		ParallelBatches:    int(u.parallelBatches.Load()),
	}
}

func (u *ptcUsage) addParallelBatches(n int) {
	if u != nil && n > 0 {
		u.parallelBatches.Add(int64(n))
	}
}

// ptcReadOnlyTools may run concurrently inside tools.parallel. Write/exec/
// network tools stay serial so approvals and snapshots keep a deterministic
// order.
var ptcReadOnlyTools = map[string]bool{
	"read_file":  true,
	"grep":       true,
	"glob":       true,
	"list_dir":   true,
	"batch_read": true,
}

// ptcOptionalBridgeTools are exposed under tools.<name> only when their
// factory is registered by name. progress_note (S1-2) may not be compiled in
// yet; unregistered optional tools are skipped so the bridge still builds.
var ptcOptionalBridgeTools = []string{"progress_note"}

var (
	ptcBridgeToolMu        sync.RWMutex
	ptcBridgeToolFactories = map[string]func(*config.Config, *Guard) *simpleTool{}
)

// registerPTCBridgeTool registers a guarded factory for an optional bridge
// tool. The factory must return a tool whose name equals the registered name.
func registerPTCBridgeTool(name string, factory func(*config.Config, *Guard) *simpleTool) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || factory == nil {
		return
	}
	ptcBridgeToolMu.Lock()
	ptcBridgeToolFactories[name] = factory
	ptcBridgeToolMu.Unlock()
}

func lookupPTCBridgeTool(name string) func(*config.Config, *Guard) *simpleTool {
	ptcBridgeToolMu.RLock()
	defer ptcBridgeToolMu.RUnlock()
	return ptcBridgeToolFactories[name]
}

// ptcRegistryExecutor adapts a synth.ToolRegistry to the sandbox runtime.
type ptcRegistryExecutor struct {
	mu     sync.RWMutex
	reg    *synth.ToolRegistry
	guard  *Guard
	names  []string
	fixed  map[string]bool
	usage  *ptcUsage
	synced *synth.ToolRegistry
}

// newPTCExecutor builds the guarded tool registry for one run_code tool
// instance: read_file, grep, glob, list_dir, batch_read, write_file, edit_file,
// bash, web_search, plus any registered optional tool (progress_note). Every
// call is routed through the same guardedTool wrappers as a direct model call,
// so path sandboxing, approval rules, snapshots, hooks and audit keep
// applying. guard must be non-nil; the JS path fails closed otherwise.
func newPTCExecutor(cfg *config.Config, guard *Guard) *ptcRegistryExecutor {
	reg := synth.NewToolRegistry()
	builtins := []*simpleTool{
		newReadFileTool(cfg.Cwd, guard),
		newGrepTool(cfg.Cwd, guard),
		newGlobTool(cfg.Cwd),
		newListDirTool(cfg.Cwd),
		newBatchReadTool(cfg.Cwd, guard),
		newWriteFileTool(cfg.Cwd, guard),
		newEditFileTool(cfg.Cwd, guard),
		newBashTool(cfg, guard),
		newWebSearchTool(cfg),
	}
	for _, name := range ptcOptionalBridgeTools {
		factory := lookupPTCBridgeTool(name)
		if factory == nil {
			continue
		}
		tool := factory(cfg, guard)
		if tool == nil || tool.name != name {
			continue
		}
		builtins = append(builtins, tool)
	}
	names := make([]string, 0, len(builtins))
	fixed := make(map[string]bool, len(builtins))
	for _, bt := range builtins {
		wrapped := &guardedTool{inner: bt, readOnly: bt.readOnly, guard: guard}
		if err := reg.Register(wrapped); err != nil {
			continue
		}
		names = append(names, bt.name)
		fixed[bt.name] = true
	}
	return &ptcRegistryExecutor{reg: reg, guard: guard, names: names, fixed: fixed, usage: &ptcUsage{}}
}

// syncDynamic mirrors tools from the active Guard registry (MCP mcp__*, LSP,
// repo_map, multi_edit, web_fetch, ...) into the PTC bridge. The mirrored tools
// are already guardedTool wrappers from RegisterAll, so path sandboxing,
// approvals, taint escalation and audit still apply exactly as for direct
// calls. run_code itself is excluded to prevent recursion.
func (e *ptcRegistryExecutor) syncDynamic() {
	if e == nil || e.guard == nil {
		return
	}
	main := e.guard.ToolRegistry()
	if main == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.synced == main {
		return
	}
	for _, name := range main.List() {
		if name == "" || name == "run_code" {
			continue
		}
		if _, exists := e.reg.Get(name); exists {
			continue
		}
		tool, ok := main.Get(name)
		if !ok || tool == nil {
			continue
		}
		if err := e.reg.Register(tool); err != nil {
			continue
		}
		e.names = append(e.names, name)
	}
	e.synced = main
}

func (e *ptcRegistryExecutor) Names() []string {
	e.syncDynamic()
	e.mu.RLock()
	defer e.mu.RUnlock()
	return append([]string(nil), e.names...)
}

// ToolSchema exposes a bridged tool's description and parameter schema for
// tools.describe(name) / tools.signatures() introspection.
func (e *ptcRegistryExecutor) ToolSchema(name string) map[string]any {
	e.syncDynamic()
	e.mu.RLock()
	reg := e.reg
	e.mu.RUnlock()
	tool, ok := reg.Get(name)
	if !ok || tool == nil {
		return nil
	}
	schema := map[string]any{"name": name, "description": tool.Description()}
	if raw := tool.Parameters(); len(raw) > 0 {
		var params any
		if json.Unmarshal(raw, &params) == nil {
			schema["parameters"] = params
		} else {
			schema["parameters"] = string(raw)
		}
	}
	return schema
}

// UsageSnapshot reports the session counters for this run_code instance.
func (e *ptcRegistryExecutor) UsageSnapshot() PTCUsageSnapshot {
	if e == nil {
		return PTCUsageSnapshot{}
	}
	return e.usage.snapshot()
}

// ReadOnly gates tools.parallel. In approval=all every call needs a human
// prompt, and concurrent prompts from worker goroutines would race the
// interactive UI, so parallel batches are refused there.
func (e *ptcRegistryExecutor) ReadOnly(name string) bool {
	if e.guard != nil && e.guard.Policy != nil && e.guard.Policy.Mode() == config.ApprovalAll {
		return false
	}
	e.mu.RLock()
	fixed := e.fixed[name]
	e.mu.RUnlock()
	if fixed {
		// Built-in fixed tools keep the explicit PTC parallel allowlist.
		if !ptcReadOnlyTools[name] {
			return false
		}
		e.mu.RLock()
		defer e.mu.RUnlock()
		tool, ok := e.reg.Get(name)
		return ok && tool != nil
	}
	// Dynamic tools (mcp__*, lsp_*, repo_map, ...) declare read-only capability
	// through guardedTool.IsReadOnly; only those may enter tools.parallel.
	e.syncDynamic()
	e.mu.RLock()
	defer e.mu.RUnlock()
	tool, ok := e.reg.Get(name)
	if !ok || tool == nil {
		return false
	}
	if ro, ok := tool.(interface{ IsReadOnly() bool }); ok {
		return ro.IsReadOnly()
	}
	return false
}

func (e *ptcRegistryExecutor) Execute(ctx context.Context, name string, args map[string]any) ptc.ToolResult {
	e.syncDynamic()
	e.mu.RLock()
	reg := e.reg
	e.mu.RUnlock()
	tool, ok := reg.Get(name)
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
	e.usage.bridgedCalls.Add(1)
	res, err := tool.Execute(ctx, raw)
	if err != nil {
		e.usage.failedBridgedCalls.Add(1)
		return ptc.ToolResult{Content: err.Error(), IsError: true}
	}
	if res == nil {
		e.usage.failedBridgedCalls.Add(1)
		return ptc.ToolResult{Content: "工具 " + name + " 没有返回结果", IsError: true}
	}
	if res.IsError {
		e.usage.failedBridgedCalls.Add(1)
	}
	return ptc.ToolResult{Content: res.Content, IsError: res.IsError}
}

// runJSPTC executes source in the in-process JS sandbox and formats the result
// for the model. Resource limits surface as explicit markers and an error
// result so the model never assumes a partially-run script finished.
//
// The result header reports both call layers: the cumulative model-issued
// run_code sequence number and the bridge calls this program actually made.
// Seeing "run_code 第 N 次" is a self-correction signal: repeated wrappers
// around single tool calls are the documented anti-pattern.
func runJSPTC(ctx context.Context, code string, timeout int, exec ptc.Executor) *synth.ToolResult {
	usage := ptcUsageOf(exec)
	var runCodeCall int64
	if usage != nil {
		runCodeCall = usage.runCodeCalls.Add(1)
	}
	lim := ptc.DefaultLimits()
	lim.Timeout = time.Duration(timeout) * time.Second
	res, err := ptc.Run(ctx, code, exec, lim)
	prefix := "[language=javascript ptc] "
	if runCodeCall > 0 {
		prefix = fmt.Sprintf("[language=javascript ptc] run_code 第 %d 次；", runCodeCall)
	}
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
			return synth.NewToolErrorResult(truncatePTCMessage(fmt.Sprintf("%s%s %s\n请勿假定脚本已完整执行。", prefix, label, le.Detail)))
		}
		msg := prefix + "[js error] " + err.Error()
		if strings.Contains(err.Error(), "SyntaxError") {
			msg += "\n提示：这是脚本语法错误。单次读/写/编辑/搜索请直接使用原生工具；批量脚本请修正一次后重试，不要反复试错。"
		}
		return synth.NewToolErrorResult(truncatePTCMessage(msg))
	}
	if usage != nil {
		usage.addParallelBatches(res.ParallelBatches)
	}
	var sb strings.Builder
	if runCodeCall > 0 {
		fmt.Fprintf(&sb, "[language=javascript ptc] run_code 第 %d 次；本次内部桥接调用 %d 次（失败 %d，parallel %d 批），耗时 %s",
			runCodeCall, res.ToolCalls, res.FailedToolCalls, res.ParallelBatches, res.Duration.Round(time.Millisecond))
	} else {
		fmt.Fprintf(&sb, "[language=javascript ptc] 本次内部桥接调用 %d 次（失败 %d，parallel %d 批），耗时 %s",
			res.ToolCalls, res.FailedToolCalls, res.ParallelBatches, res.Duration.Round(time.Millisecond))
	}
	if res.Output != "" {
		sb.WriteString("\n" + res.Output)
	}
	return synth.NewToolResult(sb.String())
}

// ptcUsageOf returns the counters for the registry-backed executor. Test
// executors without counters simply omit the model-sequence label.
func ptcUsageOf(exec ptc.Executor) *ptcUsage {
	if e, ok := exec.(*ptcRegistryExecutor); ok {
		return e.usage
	}
	return nil
}
