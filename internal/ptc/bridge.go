package ptc

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	"github.com/Mirelth/Mirelth-Forge/js"
)

// bridge wires the sandbox globals (tools, store/load, console) to the host
// Executor. All VM access happens on the Run goroutine; tools.parallel fan-out
// goroutines only produce plain Go values.
type bridge struct {
	vm       *goja.Runtime
	exec     Executor
	ctx      context.Context
	parent   context.Context
	lim      Limits
	store    *valueStore
	activity *toolActivity

	calls           atomic.Int64
	failed          atomic.Int64
	parallelBatches atomic.Int64
	truncated       atomic.Bool
	limit           atomic.Value // *LimitError

	mu       sync.Mutex
	console  strings.Builder
	rejected map[*goja.Promise]string
}

func newBridge(vm *goja.Runtime, exec Executor, ctx, parent context.Context, lim Limits, activity *toolActivity) *bridge {
	return &bridge{
		vm:       vm,
		exec:     exec,
		ctx:      ctx,
		parent:   parent,
		lim:      lim,
		store:    newValueStore(lim.MaxStoreBytes),
		activity: activity,
		rejected: map[*goja.Promise]string{},
	}
}

func (b *bridge) install() {
	b.installTools()
	b.installStore()
	b.installConsole()
	b.vm.SetPromiseRejectionTracker(func(p *goja.Promise, op goja.PromiseRejectionOperation) {
		b.mu.Lock()
		defer b.mu.Unlock()
		switch op {
		case goja.PromiseRejectionReject:
			b.rejected[p] = renderValue(p.Result())
		case goja.PromiseRejectionHandle:
			delete(b.rejected, p)
		}
	})
}

func (b *bridge) installTools() {
	obj := b.vm.NewObject()
	names := b.exec.Names()
	for _, name := range names {
		if name == "" || strings.ContainsAny(name, ". \t") {
			continue
		}
		name := name
		_ = obj.Set(name, func(call goja.FunctionCall) goja.Value {
			args, opts := b.parseCall(call)
			return b.invoke(name, args, opts)
		})
	}
	_ = obj.Set("call", func(call goja.FunctionCall) goja.Value {
		name := strings.TrimSpace(call.Argument(0).String())
		if name == "" {
			panic(b.vm.NewTypeError("tools.call 需要工具名"))
		}
		args, opts := b.parseCallAt(call, 1)
		return b.invoke(name, args, opts)
	})
	_ = obj.Set("parallel", func(call goja.FunctionCall) goja.Value {
		return b.parallel(call)
	})
	_ = obj.Set("names", func(goja.FunctionCall) goja.Value {
		out := make([]any, 0, len(names))
		for _, n := range names {
			out = append(out, n)
		}
		return b.vm.NewArray(out...)
	})
	if sp, ok := b.exec.(ToolSchemaProvider); ok {
		_ = obj.Set("describe", func(call goja.FunctionCall) goja.Value {
			name := strings.TrimSpace(call.Argument(0).String())
			if name == "" {
				panic(b.vm.NewTypeError("tools.describe 需要工具名"))
			}
			schema := sp.ToolSchema(name)
			if schema == nil {
				return goja.Null()
			}
			return b.vm.ToValue(schema)
		})
		_ = obj.Set("signatures", func(goja.FunctionCall) goja.Value {
			out := b.vm.NewObject()
			for _, n := range names {
				if schema := sp.ToolSchema(n); schema != nil {
					_ = out.Set(n, b.vm.ToValue(schema))
				}
			}
			return out
		})
	}
	_ = b.vm.Set("tools", obj)
}

func (b *bridge) installConsole() {
	console := b.vm.NewObject()
	logFn := func(call goja.FunctionCall) goja.Value {
		parts := make([]string, 0, len(call.Arguments))
		for _, a := range call.Arguments {
			parts = append(parts, renderValue(a))
		}
		b.appendOutput(strings.Join(parts, " "))
		return goja.Undefined()
	}
	for _, name := range []string{"log", "info", "warn", "error", "debug"} {
		_ = console.Set(name, logFn)
	}
	_ = b.vm.Set("console", console)
	_ = b.vm.Set("print", logFn)
}

func (b *bridge) appendOutput(line string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.console.Len() >= b.lim.MaxOutputBytes {
		b.truncated.Store(true)
		return
	}
	b.console.WriteString(line)
	b.console.WriteByte('\n')
}

func (b *bridge) output() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.console.String()
}

// parseCall reads (args, opts) for tools.<name>(args, opts).
func (b *bridge) parseCall(call goja.FunctionCall) (map[string]any, callOpts) {
	return b.parseCallAt(call, 0)
}

func (b *bridge) parseCallAt(call goja.FunctionCall, start int) (map[string]any, callOpts) {
	var args map[string]any
	if len(call.Arguments) > start {
		args = b.exportArgs(call.Argument(start))
	}
	var opts callOpts
	if len(call.Arguments) > start+1 {
		if m, ok := call.Argument(start + 1).Export().(map[string]any); ok {
			if s, ok := m["store"].(string); ok {
				opts.Store = strings.TrimSpace(s)
			}
		}
	}
	return args, opts
}

func (b *bridge) exportArgs(v goja.Value) map[string]any {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return map[string]any{}
	}
	exported := v.Export()
	if m, ok := exported.(map[string]any); ok {
		return m
	}
	panic(b.vm.NewTypeError("工具参数必须是对象，例如 tools.read_file({path: \"a.txt\"})；收到 %s", v.String()))
}

type callOpts struct {
	// Store, when set, keeps the full (untruncated) result in the program
	// cache and returns only a short confirmation to JS.
	Store string
}

func (b *bridge) invoke(name string, args map[string]any, opts callOpts) goja.Value {
	if le := b.reserve(); le != nil {
		return goja.Undefined()
	}
	res := b.execute(name, args)
	if le := b.recordContextLimit(); le != nil {
		return goja.Undefined()
	}
	content := b.truncateResult(name, res.Content)
	if res.IsError {
		b.failed.Add(1)
		// A failed tool must never read as success: even when the caller asked
		// for {store}, keep the JS error semantics and only cache the full text.
		if opts.Store != "" {
			if n, err := b.store.put(opts.Store, res.Content); err == nil {
				panic(b.toolError(name, fmt.Sprintf("%s\n（错误全文已缓存到 %q：%d 字节，可用 load(%q) 读取）", content, opts.Store, n, opts.Store)))
			}
		}
		panic(b.toolError(name, content))
	}
	if opts.Store != "" {
		key := opts.Store
		n, err := b.store.put(key, res.Content)
		if err != nil {
			panic(b.vm.NewTypeError("%s", err.Error()))
		}
		return b.vm.ToValue(fmt.Sprintf("[结果已缓存到 %q：%d 字节，使用 load(%q) 读取]", key, n, key))
	}
	// Structured JSON returns: object/array payloads (notably mcp__* and
	// structured built-ins) become real JS values so scripts can index fields
	// directly instead of regex-parsing prose. Plain text stays a string.
	trimmed := strings.TrimSpace(content)
	if inner, ok := unwrapUntrustedPayload(trimmed); ok {
		trimmed = inner
	}
	if len(trimmed) > 1 && (trimmed[0] == '{' || trimmed[0] == '[') {
		var parsed any
		if json.Unmarshal([]byte(trimmed), &parsed) == nil {
			return b.vm.ToValue(parsed)
		}
	}
	return b.vm.ToValue(content)
}

// execute runs one tool while marking the VM as blocked, so the CPU budget
// does not charge time spent in approvals, shells or network calls.
func (b *bridge) execute(name string, args map[string]any) ToolResult {
	b.activity.enter()
	defer b.activity.exit()
	return b.exec.Execute(b.ctx, name, args)
}

func (b *bridge) truncateResult(name, content string) string {
	trunc, cut := textutil.TruncateBytes(content, b.lim.MaxResultBytes)
	if !cut {
		return content
	}
	b.truncated.Store(true)
	return trunc + fmt.Sprintf("\n…(单次工具结果过大已截断，原始 %d 字节；可用 tools.%s(args, {store: \"key\"}) 缓存全文)", len(content), name)
}

// unwrapUntrustedPayload strips security's <untrusted-data ...>...</untrusted-data>
// envelope from MCP/resource outputs so structured JSON can be parsed into a JS
// value. The taint decision already happened in Guard before the bridge ran.
func unwrapUntrustedPayload(s string) (string, bool) {
	if !strings.HasPrefix(s, "<untrusted-data") || !strings.HasSuffix(s, "</untrusted-data>") {
		return "", false
	}
	open := strings.IndexByte(s, '>')
	close := strings.LastIndex(s, "</untrusted-data>")
	if open < 0 || close <= open {
		return "", false
	}
	inner := strings.TrimSpace(s[open+1 : close])
	lines := strings.Split(inner, "\n")
	i := 0
	for i < len(lines) {
		line := strings.TrimSpace(lines[i])
		if line == "" || (strings.HasPrefix(line, "[SECURITY NOTICE") && strings.HasSuffix(line, "]")) {
			i++
			continue
		}
		break
	}
	return strings.TrimSpace(strings.Join(lines[i:], "\n")), true
}

func (b *bridge) toolError(name, msg string) *goja.Object {
	obj := b.vm.NewGoError(fmt.Errorf("%s 调用失败：%s", name, msg))
	_ = obj.Set("tool", name)
	_ = obj.Set("isError", true)
	return obj
}

// reserve claims one slot from the tool-call quota and checks the program
// deadline. Violations are uncatchable: the VM is interrupted instead of
// throwing, so a retry loop cannot swallow the limit.
func (b *bridge) reserve() *LimitError {
	if b.ctx.Err() != nil {
		return b.fail(b.ctxLimit())
	}
	if n := b.calls.Add(1); int(n) > b.lim.MaxToolCalls {
		return b.fail(&LimitError{
			Kind:   LimitToolCalls,
			Detail: fmt.Sprintf("工具调用超过配额 %d 次，已终止 VM", b.lim.MaxToolCalls),
		})
	}
	return nil
}

func (b *bridge) fail(le *LimitError) *LimitError {
	if b.limit.Load() == nil {
		b.limit.Store(le)
	}
	b.vm.Interrupt(le)
	return le
}

// ctxLimit maps a dead program context to the right limit kind using the same
// wording as the watchdog: a caller cancellation is not a wall-clock timeout.
func (b *bridge) ctxLimit() *LimitError {
	parent := b.parent
	if parent == nil {
		parent = context.Background()
	}
	return contextLimitError(parent, b.lim)
}

func (b *bridge) recordContextLimit() *LimitError {
	if b.ctx.Err() == nil {
		return nil
	}
	return b.fail(b.ctxLimit())
}

func (b *bridge) limitError() *LimitError {
	if v := b.limit.Load(); v != nil {
		return v.(*LimitError)
	}
	return nil
}

func (b *bridge) unhandledRejection() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, msg := range b.rejected {
		return msg
	}
	return ""
}

// parallelResult is the host-side outcome of one tools.parallel item.
type parallelResult struct {
	content string
	err     string
}

// parallel implements tools.parallel([{tool, args}, ...]). Read-only calls run
// concurrently on goroutines; write/exec tools are rejected so approvals and
// snapshots stay strictly ordered.
func (b *bridge) parallel(call goja.FunctionCall) goja.Value {
	arg := call.Argument(0)
	if arg == nil || goja.IsUndefined(arg) || goja.IsNull(arg) {
		panic(b.vm.NewTypeError("tools.parallel 需要 [{tool, args}, ...] 数组"))
	}
	arr := arg.ToObject(b.vm)
	length := int(arr.Get("length").ToInteger())
	if length < 0 {
		panic(b.vm.NewTypeError("tools.parallel 长度不能为负数"))
	}
	if length > b.lim.MaxToolCalls {
		panic(b.vm.NewTypeError("tools.parallel 一次最多 %d 项（工具调用配额）", b.lim.MaxToolCalls))
	}
	items := make([]parallelItem, 0, length)
	for i := 0; i < length; i++ {
		item := arr.Get(fmt.Sprintf("%d", i))
		if item == nil || goja.IsUndefined(item) || goja.IsNull(item) {
			panic(b.vm.NewTypeError("tools.parallel 第 %d 项不是对象", i))
		}
		m, ok := item.Export().(map[string]any)
		if !ok {
			panic(b.vm.NewTypeError("tools.parallel 第 %d 项不是对象", i))
		}
		name, _ := m["tool"].(string)
		if name == "" {
			name, _ = m["name"].(string)
		}
		name = strings.TrimSpace(name)
		if name == "" {
			panic(b.vm.NewTypeError("tools.parallel 第 %d 项缺少 tool 名称", i))
		}
		args := map[string]any{}
		if raw, ok := m["args"]; ok && raw != nil {
			args, _ = raw.(map[string]any)
			if args == nil {
				panic(b.vm.NewTypeError("tools.parallel 第 %d 项 args 必须是对象", i))
			}
		}
		if !b.exec.ReadOnly(name) {
			panic(b.vm.NewTypeError("tools.parallel 只支持自动放行的只读工具；%s 不能并行执行（写入/执行类，或当前审批模式下需要逐个确认），请串行调用", name))
		}
		items = append(items, parallelItem{name: name, args: args})
	}
	b.parallelBatches.Add(1)

	results := make([]parallelResult, len(items))
	sem := make(chan struct{}, b.lim.MaxParallel)
	var wg sync.WaitGroup
	for i := range items {
		i := i
		it := items[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if le := b.reserve(); le != nil {
				results[i] = parallelResult{err: le.Error()}
				return
			}
			res := b.execute(it.name, it.args)
			if b.ctx.Err() != nil {
				le := b.ctxLimit()
				b.fail(le)
				results[i] = parallelResult{err: le.Detail}
				return
			}
			if res.IsError {
				b.failed.Add(1)
				results[i] = parallelResult{err: res.Content}
				return
			}
			results[i] = parallelResult{content: b.truncateResult(it.name, res.Content)}
		}()
	}
	wg.Wait()

	out := make([]any, len(results))
	for i, r := range results {
		if r.err != "" {
			errObj := b.vm.NewObject()
			_ = errObj.Set("error", r.err)
			out[i] = errObj
			continue
		}
		out[i] = r.content
	}
	return b.vm.NewArray(out...)
}

type parallelItem struct {
	name string
	args map[string]any
}

// ---- store / load ----

func (b *bridge) installStore() {
	_ = b.vm.Set("store", func(call goja.FunctionCall) goja.Value {
		key := strings.TrimSpace(call.Argument(0).String())
		if key == "" {
			panic(b.vm.NewTypeError("store(key, value) 需要非空 key"))
		}
		if len(call.Arguments) < 2 {
			panic(b.vm.NewTypeError("store(key, value) 缺少 value"))
		}
		n, err := b.store.put(key, call.Argument(1).Export())
		if err != nil {
			panic(b.vm.NewTypeError("%s", err.Error()))
		}
		return b.vm.ToValue(n)
	})
	_ = b.vm.Set("load", func(call goja.FunctionCall) goja.Value {
		key := strings.TrimSpace(call.Argument(0).String())
		v, ok := b.store.get(key)
		if !ok {
			return goja.Undefined()
		}
		return b.vm.ToValue(v)
	})
}

// valueStore is the per-program key/value cache. Values are JSON round-tripped
// so cached data never aliases VM objects and never keeps the VM alive.
type valueStore struct {
	mu   sync.Mutex
	data map[string]json.RawMessage
	used int64
	max  int64
}

func newValueStore(max int64) *valueStore {
	return &valueStore{data: map[string]json.RawMessage{}, max: max}
}

func (s *valueStore) put(key string, value any) (int, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return 0, fmt.Errorf("store 值无法序列化为 JSON：%w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old := int64(len(s.data[key]))
	next := s.used - old + int64(len(raw))
	if s.max > 0 && next > s.max {
		return 0, fmt.Errorf("store 缓存超过上限 %s", formatBytes(s.max))
	}
	s.data[key] = raw
	s.used = next
	return len(raw), nil
}

func (s *valueStore) get(key string) (any, bool) {
	s.mu.Lock()
	raw, ok := s.data[key]
	s.mu.Unlock()
	if !ok {
		return nil, false
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, false
	}
	return v, true
}
