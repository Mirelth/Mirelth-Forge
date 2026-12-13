package ptc

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeExecutor is an in-memory stand-in for the Forge tool registry.
type fakeExecutor struct {
	mu    sync.Mutex
	files map[string]string
	delay time.Duration
	calls int32
}

func newFakeExecutor(files map[string]string) *fakeExecutor {
	return &fakeExecutor{files: files}
}

func (f *fakeExecutor) Names() []string {
	return []string{"read_file", "grep", "glob", "list_dir", "edit_file", "bash", "web_search"}
}

func (f *fakeExecutor) ReadOnly(name string) bool {
	switch name {
	case "read_file", "grep", "glob", "list_dir":
		return true
	}
	return false
}

func (f *fakeExecutor) Execute(ctx context.Context, name string, args map[string]any) ToolResult {
	atomic.AddInt32(&f.calls, 1)
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return ToolResult{Content: "已取消", IsError: true}
		}
	}
	switch name {
	case "read_file":
		path, _ := args["path"].(string)
		content, ok := f.files[path]
		if !ok {
			return ToolResult{Content: "未找到文件：" + path, IsError: true}
		}
		return ToolResult{Content: content}
	case "grep", "glob", "list_dir":
		return ToolResult{Content: name + ":" + fmt.Sprint(args["pattern"])}
	case "edit_file":
		path, _ := args["path"].(string)
		f.mu.Lock()
		f.files[path] = fmt.Sprint(args["new_str"])
		f.mu.Unlock()
		return ToolResult{Content: "已修改 " + path}
	case "bash":
		return ToolResult{Content: "fake bash", IsError: true}
	default:
		return ToolResult{Content: "unknown tool", IsError: true}
	}
}

func (f *fakeExecutor) file(path string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.files[path]
}

func runT(t *testing.T, exec Executor, src string, lim Limits) *Result {
	t.Helper()
	res, err := Run(context.Background(), src, exec, lim)
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if res == nil {
		t.Fatal("nil result")
	}
	return res
}

func TestToolBridgeReadsAndStoreLoad(t *testing.T) {
	exec := newFakeExecutor(map[string]string{
		"a.txt":   "alpha",
		"big.txt": strings.Repeat("x", 100_000),
	})
	res := runT(t, exec, `
const a = tools.read_file({path: "a.txt"});
const n = store("big", tools.read_file({path: "big.txt"}));
const again = load("big");
a + "|" + again.length + "|" + (n > 100000)
`, Limits{})
	if res.Output != "alpha|100000|true" {
		t.Fatalf("unexpected output: %q", res.Output)
	}
	if res.ToolCalls != 2 {
		t.Fatalf("expected 2 tool calls, got %d", res.ToolCalls)
	}
}

func TestToolsStoreOptionKeepsLargeResultsOut(t *testing.T) {
	exec := newFakeExecutor(map[string]string{"big.txt": strings.Repeat("y", 50_000)})
	res := runT(t, exec, `
const summary = tools.read_file({path: "big.txt"}, {store: "big"});
summary.length < 200 && load("big").length === 50000
`, Limits{})
	if res.Output != "true" {
		t.Fatalf("store option did not keep the result out of the script: %q", res.Output)
	}
}

func TestPromiseAllBatchesReadOnlyTools(t *testing.T) {
	exec := newFakeExecutor(map[string]string{"a.txt": "A", "b.txt": "B"})
	res := runT(t, exec, `
Promise.all([
  tools.read_file({path: "a.txt"}),
  tools.read_file({path: "b.txt"}),
]).then(v => v.join("+"))
`, Limits{})
	if res.Output != "A+B" {
		t.Fatalf("Promise.all result mismatch: %q", res.Output)
	}
}

func TestAsyncAwaitInsideSandbox(t *testing.T) {
	exec := newFakeExecutor(map[string]string{"a.txt": "A", "b.txt": "B"})
	res := runT(t, exec, `
(async () => {
  const v = await Promise.all([
    tools.read_file({path: "a.txt"}),
    tools.read_file({path: "b.txt"}),
  ]);
  return v.join("-");
})()
`, Limits{})
	if res.Output != "A-B" {
		t.Fatalf("async/await result mismatch: %q", res.Output)
	}
}

func TestParallelRunsReadOnlyCallsConcurrently(t *testing.T) {
	exec := newFakeExecutor(map[string]string{"a.txt": "A", "b.txt": "B", "c.txt": "C", "d.txt": "D"})
	exec.delay = 150 * time.Millisecond
	start := time.Now()
	res := runT(t, exec, `
tools.parallel([
  {tool: "read_file", args: {path: "a.txt"}},
  {tool: "read_file", args: {path: "b.txt"}},
  {tool: "read_file", args: {path: "c.txt"}},
  {tool: "read_file", args: {path: "d.txt"}},
]).join(",")
`, Limits{MaxParallel: 4})
	elapsed := time.Since(start)
	if res.Output != "A,B,C,D" {
		t.Fatalf("parallel result mismatch: %q", res.Output)
	}
	if elapsed > 450*time.Millisecond {
		t.Fatalf("tools.parallel did not overlap calls: %s for 4x150ms", elapsed)
	}
	if res.ToolCalls != 4 {
		t.Fatalf("expected 4 tool calls, got %d", res.ToolCalls)
	}
	if res.ParallelBatches != 1 {
		t.Fatalf("expected 1 parallel batch, got %d", res.ParallelBatches)
	}
	if res.FailedToolCalls != 0 {
		t.Fatalf("expected no failed calls, got %d", res.FailedToolCalls)
	}
}

func TestResultCountsFailedBridgedCalls(t *testing.T) {
	exec := newFakeExecutor(map[string]string{"a.txt": "A"})
	res := runT(t, exec, `
try { tools.read_file({path: "missing.txt"}); } catch (e) {}
tools.read_file({path: "a.txt"})
`, Limits{})
	if res.Output != "A" || res.ToolCalls != 2 || res.FailedToolCalls != 1 || res.ParallelBatches != 0 {
		t.Fatalf("unexpected result stats: output=%q calls=%d failed=%d batches=%d",
			res.Output, res.ToolCalls, res.FailedToolCalls, res.ParallelBatches)
	}
}

func TestParallelRejectsMutatingTools(t *testing.T) {
	exec := newFakeExecutor(nil)
	_, err := Run(context.Background(), `tools.parallel([{tool: "edit_file", args: {path: "x"}}])`, exec, Limits{})
	if err == nil || !strings.Contains(err.Error(), "只读") {
		t.Fatalf("expected read-only rejection, got %v", err)
	}
	if exec.file("x") != "" {
		t.Fatal("edit_file must not run inside tools.parallel")
	}
}

func TestToolErrorIsCatchable(t *testing.T) {
	exec := newFakeExecutor(nil)
	res := runT(t, exec, `
try {
  tools.read_file({path: "missing.txt"});
  "not thrown";
} catch (e) {
  "caught:" + e.isError + ":" + e.tool;
}
`, Limits{})
	if res.Output != "caught:true:read_file" {
		t.Fatalf("tool error not catchable: %q", res.Output)
	}

	if _, err := Run(context.Background(), `tools.read_file({path: "missing.txt"})`, exec, Limits{}); err == nil {
		t.Fatal("uncaught tool error must fail the program")
	}
}

func TestTimeoutInterruptsInfiniteLoop(t *testing.T) {
	exec := newFakeExecutor(nil)
	start := time.Now()
	_, err := Run(context.Background(), `while (true) {}`, exec, Limits{Timeout: 150 * time.Millisecond})
	if err == nil {
		t.Fatal("infinite loop must be interrupted")
	}
	le, ok := IsLimit(err)
	if !ok || le.Kind != LimitTimeout {
		t.Fatalf("expected timeout limit, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("timeout took too long: %s", elapsed)
	}
}

func TestToolQuotaTerminatesVM(t *testing.T) {
	exec := newFakeExecutor(map[string]string{"a.txt": "A"})
	_, err := Run(context.Background(), `
for (let i = 0; i < 50; i++) {
  try { tools.read_file({path: "a.txt"}); } catch (e) {}
}
"done"
`, exec, Limits{MaxToolCalls: 5})
	le, ok := IsLimit(err)
	if !ok || le.Kind != LimitToolCalls {
		t.Fatalf("expected tool-call quota, got %v", err)
	}
}

func TestMemoryLimitTerminatesVM(t *testing.T) {
	exec := newFakeExecutor(nil)
	_, err := Run(context.Background(), `
const keep = [];
while (true) {
  keep.push("x".repeat(64 * 1024) + keep.length);
}
`, exec, Limits{MaxMemoryBytes: 16 << 20, Timeout: 20 * time.Second})
	le, ok := IsLimit(err)
	if !ok || le.Kind != LimitMemory {
		t.Fatalf("expected memory limit, got %v", err)
	}
}

func TestOutputAndResultTruncation(t *testing.T) {
	exec := newFakeExecutor(map[string]string{"big.txt": strings.Repeat("z", 200_000)})
	res := runT(t, exec, `
console.log("x".repeat(100000));
tools.read_file({path: "big.txt"}).length
`, Limits{})
	if len(res.Output) > DefaultMaxOutputBytes+64 {
		t.Fatalf("output not truncated: %d bytes", len(res.Output))
	}
	if !strings.Contains(res.Output, "输出已截断") {
		t.Fatalf("missing truncation marker: %q", res.Output[:80])
	}
	if !res.Truncated {
		t.Fatal("Truncated flag not set")
	}
}

func TestResultTruncationMarksCall(t *testing.T) {
	exec := newFakeExecutor(map[string]string{"huge.txt": strings.Repeat("z", 5<<20)})
	res := runT(t, exec, `tools.read_file({path: "huge.txt"}).length`, Limits{})
	length := 0
	if _, err := fmt.Sscanf(res.Output, "%d", &length); err != nil {
		t.Fatalf("unexpected output: %q", res.Output)
	}
	if length < DefaultMaxResultBytes || length > (5<<20) {
		t.Fatalf("tool result cap not applied: %d", length)
	}
	if !res.Truncated {
		t.Fatal("Truncated flag not set for oversized tool result")
	}
}

func TestSandboxHasNoHostGlobals(t *testing.T) {
	res := runT(t, EmptyExecutor{}, `
[typeof require, typeof process, typeof Deno, typeof globalThis.imports].join(",")
`, Limits{})
	if res.Output != "undefined,undefined,undefined,undefined" {
		t.Fatalf("host globals leaked into the sandbox: %q", res.Output)
	}
}

func TestSourceSizeLimit(t *testing.T) {
	_, err := Run(context.Background(), strings.Repeat("1", 2048), EmptyExecutor{}, Limits{MaxSourceBytes: 1024})
	le, ok := IsLimit(err)
	if !ok || le.Kind != LimitSource {
		t.Fatalf("expected source limit, got %v", err)
	}
}

func TestUnhandledRejectionFails(t *testing.T) {
	_, err := Run(context.Background(), `Promise.reject(new Error("boom")); 1`, EmptyExecutor{}, Limits{})
	if err == nil || !strings.Contains(err.Error(), "未处理") {
		t.Fatalf("expected unhandled rejection error, got %v", err)
	}
}

func TestConsoleAndFinalValueOutput(t *testing.T) {
	res := runT(t, EmptyExecutor{}, `console.log("hello", 42); ({ok: true})`, Limits{})
	if !strings.Contains(res.Output, "hello 42") || !strings.Contains(res.Output, `{"ok":true}`) {
		t.Fatalf("unexpected output: %q", res.Output)
	}
}

func TestContextCancelInterruptsVM(t *testing.T) {
	exec := newFakeExecutor(nil)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err := Run(ctx, `let n = 0; while (true) { n = (n + 1) % 1000; }`, exec, Limits{Timeout: 30 * time.Second})
	le, ok := IsLimit(err)
	if !ok || le.Kind != LimitCanceled {
		t.Fatalf("expected canceled limit, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("cancellation did not interrupt promptly: %s", elapsed)
	}
}

func TestContextCancelDuringToolCall(t *testing.T) {
	exec := newFakeExecutor(map[string]string{"a.txt": "A"})
	exec.delay = 5 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err := Run(ctx, `tools.read_file({path: "a.txt"})`, exec, Limits{Timeout: 30 * time.Second})
	le, ok := IsLimit(err)
	if !ok || le.Kind != LimitCanceled {
		t.Fatalf("expected canceled limit during tool call, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("cancellation waited for the tool: %s", elapsed)
	}
}

func TestCPUTimeBudgetInterruptsPureComputation(t *testing.T) {
	exec := newFakeExecutor(nil)
	start := time.Now()
	_, err := Run(context.Background(),
		`let n = 0; while (true) { n = (n * 3 + 1) % 1000003; }`,
		exec, Limits{MaxCPUTime: 150 * time.Millisecond, Timeout: 10 * time.Second})
	le, ok := IsLimit(err)
	if !ok || le.Kind != LimitCPU {
		t.Fatalf("expected CPU budget limit, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("CPU budget took too long to fire: %s", elapsed)
	}
}

func TestCPUBudgetIgnoresToolWait(t *testing.T) {
	exec := newFakeExecutor(map[string]string{"a.txt": "A"})
	exec.delay = 80 * time.Millisecond
	// 6 x 80ms of tool waiting exceeds the 200ms CPU budget if tool time were
	// charged; the script must still complete.
	res := runT(t, exec,
		`let out = []; for (let i = 0; i < 6; i++) out.push(tools.read_file({path: "a.txt"})); out.length`,
		Limits{MaxCPUTime: 200 * time.Millisecond, Timeout: 10 * time.Second})
	if res.Output != "6" {
		t.Fatalf("tool wait consumed the CPU budget: %q", res.Output)
	}
}

func TestStoreOptionDoesNotSwallowToolErrors(t *testing.T) {
	exec := newFakeExecutor(nil)
	res := runT(t, exec, `
try {
  tools.bash({command: "echo hi"}, {store: "err"});
  "no-error";
} catch (e) {
  [e.isError, e.message.indexOf("已缓存") >= 0, load("err")].join("|");
}
`, Limits{})
	if res.Output != "true|true|fake bash" {
		t.Fatalf("store must not turn a tool error into success: %q", res.Output)
	}
}

func TestThenableLoopIsInterruptedByCPU(t *testing.T) {
	start := time.Now()
	_, err := Run(context.Background(),
		`({then: function () { while (true) {} }})`,
		EmptyExecutor{},
		Limits{Timeout: 10 * time.Second, MaxCPUTime: 200 * time.Millisecond})
	le, ok := IsLimit(err)
	if !ok || le.Kind != LimitCPU {
		t.Fatalf("thenable loop escaped the CPU budget: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("thenable loop was not interrupted promptly: %s", elapsed)
	}
}

func TestThenableLoopIsInterruptedByWallClock(t *testing.T) {
	// A tool wait is not charged to the CPU budget, so only the wall clock can
	// end this thenable. The fake tool honours the program deadline.
	exec := newFakeExecutor(map[string]string{"a.txt": "A"})
	exec.delay = 5 * time.Second
	start := time.Now()
	_, err := Run(context.Background(),
		`({then: function () { tools.read_file({path: "a.txt"}); }})`,
		exec,
		Limits{Timeout: 300 * time.Millisecond, MaxCPUTime: 10 * time.Second})
	le, ok := IsLimit(err)
	if !ok || le.Kind != LimitTimeout {
		t.Fatalf("thenable escaped the wall clock: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("wall-clock limit did not fire promptly: %s", elapsed)
	}
}

func TestThenableLoopIsInterruptedByCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err := Run(ctx,
		`({then: function () { while (true) {} }})`,
		EmptyExecutor{},
		Limits{Timeout: 30 * time.Second, MaxCPUTime: 30 * time.Second})
	le, ok := IsLimit(err)
	if !ok || le.Kind != LimitCanceled {
		t.Fatalf("thenable loop escaped cancellation: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("cancellation did not interrupt the thenable: %s", elapsed)
	}
}

func TestGetterLoopIsInterrupted(t *testing.T) {
	start := time.Now()
	_, err := Run(context.Background(),
		`({get value() { while (true) {} }})`,
		EmptyExecutor{},
		Limits{Timeout: 10 * time.Second, MaxCPUTime: 200 * time.Millisecond})
	le, ok := IsLimit(err)
	if !ok || le.Kind != LimitCPU {
		t.Fatalf("final-value getter escaped the CPU budget: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("getter loop was not interrupted promptly: %s", elapsed)
	}
}
