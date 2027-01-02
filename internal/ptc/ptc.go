// Package ptc implements Forge's in-process Programmatic Tool Calling (PTC)
// runtime. It embeds a pure-Go JavaScript VM (github.com/dop251/goja, no CGO)
// and bridges a small set of Forge tools back into the sandbox. The VM itself
// has no file system, network, process, or Go-runtime access; every side
// effect has to go through an Executor, which in Forge is backed by the normal
// synth.ToolRegistry so path sandboxing, approvals, snapshots and audit keep
// applying exactly as for direct tool calls.
package ptc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	"github.com/Mirelth/Mirelth-Forge/js"
)

const (
	DefaultTimeout        = 60 * time.Second
	MaxTimeout            = 300 * time.Second
	DefaultMaxMemoryBytes = 128 << 20
	DefaultMaxCPUTime     = 60 * time.Second
	DefaultMaxToolCalls   = 200
	DefaultMaxParallel    = 8
	DefaultMaxResultBytes = 4 << 20
	DefaultMaxOutputBytes = 16 << 10
	DefaultMaxSourceBytes = 256 << 10
	DefaultMaxStoreBytes  = 64 << 20
	DefaultMaxCallStack   = 1024
)

// ToolResult is what an Executor returns for one bridged tool call. IsError
// mirrors synth.ToolResult.IsError: the tool ran but reported a failure.
type ToolResult struct {
	Content string
	IsError bool
}

// Executor runs a Forge tool on behalf of a sandboxed script. Implementations
// must enforce their own policy (Guard); the PTC runtime never touches the
// file system itself.
// ToolSchemaProvider is an optional Executor extension that exposes tool
// descriptions and JSON parameter schemas to scripts via tools.describe(name)
// and tools.signatures().
type ToolSchemaProvider interface {
	ToolSchema(name string) map[string]any
}

type Executor interface {
	// Names lists the tool names exposed as tools.<name>.
	Names() []string
	// ReadOnly reports whether a tool may run inside tools.parallel.
	ReadOnly(name string) bool
	// Execute runs one call. ctx carries the program deadline.
	Execute(ctx context.Context, name string, args map[string]any) ToolResult
}

// LimitKind identifies which hard resource limit terminated the VM.
type LimitKind string

const (
	LimitTimeout   LimitKind = "timeout"
	LimitCanceled  LimitKind = "canceled"
	LimitMemory    LimitKind = "memory"
	LimitCPU       LimitKind = "cpu"
	LimitToolCalls LimitKind = "tool_calls"
	LimitSource    LimitKind = "source"
	LimitStore     LimitKind = "store"
	// LimitOperations is the quota for Program operations (for example browser
	// page.* calls). It is separate from LimitToolCalls so a browser program's
	// budget does not mix with the tools.* quota.
	LimitOperations LimitKind = "operations"
)

// LimitError reports a hard resource limit that stopped the program. It is
// returned as a Go error, never as a catchable JS exception, so script code
// cannot swallow it.
type LimitError struct {
	Kind   LimitKind
	Detail string
}

func (e *LimitError) Error() string { return e.Detail }

// IsLimit reports whether err is a LimitError and returns it.
func IsLimit(err error) (*LimitError, bool) {
	var le *LimitError
	if errors.As(err, &le) {
		return le, true
	}
	return nil, false
}

// Limits are the hard resource bounds applied to one program. Zero values fall
// back to the Default* constants.
type Limits struct {
	Timeout time.Duration
	// MaxCPUTime is the CPU time-slice budget: the amount of wall time the VM
	// may spend executing JavaScript (time blocked inside tool calls is not
	// charged). It is the step-quota equivalent for pure-computation loops and
	// is enforced only when strictly tighter than Timeout; otherwise the wall
	// clock governs and a pure loop reports a plain timeout.
	MaxCPUTime     time.Duration
	MaxMemoryBytes int64
	MaxToolCalls   int
	MaxParallel    int
	MaxResultBytes int
	MaxOutputBytes int
	MaxSourceBytes int
	MaxStoreBytes  int64
	MaxCallStack   int
	// MaxOperations bounds Program host calls (browser page.* operations).
	// Zero means unlimited; run_code leaves it at zero.
	MaxOperations int
}

// DefaultLimits returns the runtime defaults used by run_code.
func DefaultLimits() Limits {
	return Limits{
		Timeout:        DefaultTimeout,
		MaxCPUTime:     DefaultMaxCPUTime,
		MaxMemoryBytes: DefaultMaxMemoryBytes,
		MaxToolCalls:   DefaultMaxToolCalls,
		MaxParallel:    DefaultMaxParallel,
		MaxResultBytes: DefaultMaxResultBytes,
		MaxOutputBytes: DefaultMaxOutputBytes,
		MaxSourceBytes: DefaultMaxSourceBytes,
		MaxStoreBytes:  DefaultMaxStoreBytes,
		MaxCallStack:   DefaultMaxCallStack,
	}
}

func (l Limits) normalized() Limits {
	d := DefaultLimits()
	if l.Timeout <= 0 {
		l.Timeout = d.Timeout
	}
	if l.Timeout > MaxTimeout {
		l.Timeout = MaxTimeout
	}
	if l.MaxCPUTime <= 0 {
		l.MaxCPUTime = DefaultMaxCPUTime
	}
	if l.MaxCPUTime > l.Timeout {
		l.MaxCPUTime = l.Timeout
	}
	if l.MaxMemoryBytes <= 0 {
		l.MaxMemoryBytes = d.MaxMemoryBytes
	}
	if l.MaxToolCalls <= 0 {
		l.MaxToolCalls = d.MaxToolCalls
	}
	if l.MaxParallel <= 0 {
		l.MaxParallel = d.MaxParallel
	}
	if l.MaxResultBytes <= 0 {
		l.MaxResultBytes = d.MaxResultBytes
	}
	if l.MaxOutputBytes <= 0 {
		l.MaxOutputBytes = d.MaxOutputBytes
	}
	if l.MaxSourceBytes <= 0 {
		l.MaxSourceBytes = d.MaxSourceBytes
	}
	if l.MaxStoreBytes <= 0 {
		l.MaxStoreBytes = d.MaxStoreBytes
	}
	if l.MaxCallStack <= 0 {
		l.MaxCallStack = d.MaxCallStack
	}
	return l
}

// Result is the outcome of one successful program run.
type Result struct {
	// Output is console output followed by the rendered final value,
	// truncated to MaxOutputBytes.
	Output string
	// ToolCalls counts every bridged call, including tools.parallel items.
	ToolCalls int
	// FailedToolCalls is the subset of ToolCalls that returned IsError.
	FailedToolCalls int
	// ParallelBatches counts tools.parallel batches that were accepted and run.
	ParallelBatches int
	// Operations counts Program host calls (0 for plain tool scripts).
	Operations int
	// Truncated reports whether a tool result or the final output was cut.
	Truncated bool
	// Duration is the wall-clock time spent inside the VM.
	Duration time.Duration
}

// EmptyExecutor exposes no tools; useful for pure-computation scripts.
type EmptyExecutor struct{}

func (EmptyExecutor) Names() []string      { return nil }
func (EmptyExecutor) ReadOnly(string) bool { return true }
func (EmptyExecutor) Execute(context.Context, string, map[string]any) ToolResult {
	return ToolResult{Content: "PTC 运行时没有挂载任何工具", IsError: true}
}

// Run executes source in a fresh sandbox VM. Returning an error means the
// program failed (JS exception, unhandled rejection, or a hard limit); a
// non-nil Result is always a completed run.
func Run(ctx context.Context, source string, exec Executor, lim Limits) (*Result, error) {
	return run(ctx, source, exec, nil, lim)
}

// RunWithProgram executes source with an extra Program's globals installed
// (for example a browser page.* automation API). Everything else—limits,
// watchdog, tool bridge, output rendering—is identical to Run.
func RunWithProgram(ctx context.Context, source string, exec Executor, prog Program, lim Limits) (*Result, error) {
	return run(ctx, source, exec, prog, lim)
}

func run(ctx context.Context, source string, exec Executor, prog Program, lim Limits) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if exec == nil {
		exec = EmptyExecutor{}
	}
	lim = lim.normalized()
	if err := ctx.Err(); err != nil {
		return nil, contextLimitError(ctx, lim)
	}
	if len(source) > lim.MaxSourceBytes {
		return nil, &LimitError{
			Kind:   LimitSource,
			Detail: fmt.Sprintf("脚本过大：%d 字节，上限 %d 字节", len(source), lim.MaxSourceBytes),
		}
	}

	runCtx, cancel := context.WithTimeout(ctx, lim.Timeout)
	defer cancel()

	vm := goja.New()
	vm.SetMaxCallStackSize(lim.MaxCallStack)

	activity := &toolActivity{}
	b := newBridge(vm, exec, runCtx, ctx, lim, activity)
	b.install()
	// The host must exist before the watchdog starts so a Program that blocks
	// during Install cannot outlive the deadline unnoticed.
	var host *Host
	if prog != nil {
		host = newHost(vm, b, runCtx, lim.MaxOperations, activity)
		prog.Install(vm, host)
	}

	wd := newWatchdog(vm, lim, runCtx, ctx, activity)
	wd.start()

	start := time.Now()
	value, runErr := func() (v goja.Value, err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("脚本执行异常: %v", r)
			}
		}()
		return vm.RunString(source)
	}()
	var rendered string
	var renderErr error
	if runErr == nil {
		// finalValue re-enters user JS (thenable.then, getters via Export), so it
		// must run while the watchdog is still armed; otherwise a custom thenable
		// or getter can loop forever with no limit and no cancellation.
		rendered, renderErr = b.renderFinal(value)
	}
	elapsed := time.Since(start)
	wd.stop()

	if le := firstLimit(wd.limitError(), b.limitError()); le != nil {
		return nil, le
	}
	if runErr != nil {
		return nil, runtimeError(runErr)
	}
	if renderErr != nil {
		return nil, renderErr
	}
	if rej := b.unhandledRejection(); rej != "" {
		return nil, fmt.Errorf("未处理的 Promise 拒绝：%s", rej)
	}

	out := strings.TrimRight(b.output(), "\n")
	if rendered != "" {
		if out != "" {
			out += "\n"
		}
		out += rendered
	}
	truncated := b.truncated.Load()
	if trunc, cut := textutil.TruncateBytes(out, lim.MaxOutputBytes); cut {
		out = trunc + "\n…(输出已截断)"
		truncated = true
	}
	return &Result{
		Output:          strings.TrimSpace(out),
		ToolCalls:       int(b.calls.Load()),
		FailedToolCalls: int(b.failed.Load()),
		ParallelBatches: int(b.parallelBatches.Load()),
		Operations:      hostOps(host),
		Truncated:       truncated,
		Duration:        elapsed,
	}, nil
}

func hostOps(h *Host) int {
	if h == nil {
		return 0
	}
	return h.ops
}

func firstLimit(errs ...*LimitError) *LimitError {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// contextLimitError distinguishes a caller cancellation (Ctrl+C, turn abort)
// from the program's own wall-clock deadline. It is the single source of the
// limit wording used by both the watchdog and the tool bridge.
func contextLimitError(ctx context.Context, lim Limits) *LimitError {
	if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
		return &LimitError{Kind: LimitCanceled, Detail: "脚本已取消（调用方 context 取消），已终止 VM"}
	}
	return &LimitError{Kind: LimitTimeout, Detail: fmt.Sprintf("脚本执行超过墙钟上限 %s，已终止 VM", lim.Timeout)}
}

// runtimeError turns a goja exception or interrupt into a readable error.
func runtimeError(err error) error {
	var interrupted *goja.InterruptedError
	if errors.As(err, &interrupted) {
		if le, ok := IsLimit(err); ok {
			return le
		}
		return fmt.Errorf("脚本被中断：%v", interrupted)
	}
	var exception *goja.Exception
	if errors.As(err, &exception) {
		msg := strings.TrimSpace(exception.Value().String())
		if msg == "" {
			msg = exception.Error()
		}
		return fmt.Errorf("%s", msg)
	}
	return err
}

// renderValue renders a JS value as text for the model: strings verbatim,
// everything else as JSON when possible.
func renderValue(v goja.Value) string {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return ""
	}
	exported := v.Export()
	if s, ok := exported.(string); ok {
		return s
	}
	if b, err := json.Marshal(exported); err == nil {
		return string(b)
	}
	return v.String()
}

// renderFinal resolves and renders the final value. Both steps can re-enter
// user JavaScript (thenable.then, or a getter read by Export), so goja panics
// there — including uncatchable interrupts — are converted to Go errors.
func (b *bridge) renderFinal(v goja.Value) (out string, err error) {
	defer func() {
		if r := recover(); r != nil {
			switch p := r.(type) {
			case error:
				err = p
			case goja.Value:
				err = fmt.Errorf("%s", p.String())
			default:
				err = fmt.Errorf("%v", p)
			}
		}
	}()
	return b.finalValue(v)
}

// finalValue resolves the script's last expression. Thenable results (for
// example `Promise.all([...])`) are awaited by attaching a handler and letting
// goja drain its microtask queue, so `.then` chains have already run.
func (b *bridge) finalValue(v goja.Value) (string, error) {
	resolved, err := b.await(v)
	if err != nil {
		return "", err
	}
	return renderValue(resolved), nil
}

func (b *bridge) await(v goja.Value) (goja.Value, error) {
	for depth := 0; depth < 8; depth++ {
		if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
			return v, nil
		}
		obj, ok := v.(*goja.Object)
		if !ok {
			return v, nil
		}
		thenV := obj.Get("then")
		if thenV == nil || goja.IsUndefined(thenV) || goja.IsNull(thenV) {
			return v, nil
		}
		thenFn, ok := goja.AssertFunction(thenV)
		if !ok {
			return v, nil
		}
		var settled bool
		var result goja.Value
		var rejectErr error
		onFulfilled := func(call goja.FunctionCall) goja.Value {
			settled = true
			result = call.Argument(0)
			return goja.Undefined()
		}
		onRejected := func(call goja.FunctionCall) goja.Value {
			settled = true
			rejectErr = fmt.Errorf("Promise 被拒绝：%s", renderValue(call.Argument(0)))
			return goja.Undefined()
		}
		if _, err := thenFn(obj, b.vm.ToValue(onFulfilled), b.vm.ToValue(onRejected)); err != nil {
			return nil, runtimeError(err)
		}
		// goja runs queued promise jobs when the JS stack returns to the host;
		// an extra top-level call flushes anything still queued.
		if _, err := b.vm.RunString("void 0"); err != nil {
			return nil, runtimeError(err)
		}
		if rejectErr != nil {
			return nil, rejectErr
		}
		if !settled {
			return nil, errors.New("脚本返回了尚未完成的 Promise；PTC 工具调用是同步的，请直接返回结果或使用 Promise.all")
		}
		v = result
	}
	return v, nil
}
