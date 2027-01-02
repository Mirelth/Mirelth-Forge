package browser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/ptc"
	"github.com/Mirelth/Mirelth-Forge/js"
)

const (
	// DefaultProgramTimeout bounds one browser program's wall clock.
	DefaultProgramTimeout = 120 * time.Second
	// MaxProgramTimeout is the hard cap accepted by RunProgram.
	MaxProgramTimeout = 300 * time.Second
	// DefaultProgramOps is the default per-program operation quota.
	DefaultProgramOps = 200
	// MaxProgramOps caps the configurable quota.
	MaxProgramOps = 2000
	// defaultWaitTimeout bounds one page.waitFor call.
	defaultWaitTimeout = 10 * time.Second
	maxWaitTimeout     = 30 * time.Second
	waitPollInterval   = 100 * time.Millisecond
)

// ScreenshotSaver stores a PNG and returns its path and content hash.
type ScreenshotSaver func(png []byte) (path, sum string, err error)

// ProgramOptions configures one browser program run.
type ProgramOptions struct {
	// Timeout is the wall-clock limit; zero means DefaultProgramTimeout.
	Timeout time.Duration
	// MaxOps is the operation quota; zero means DefaultProgramOps.
	MaxOps int
	// SaveScreenshot, when set, persists page.screenshot() output.
	SaveScreenshot ScreenshotSaver
}

// RunProgram executes source in the PTC goja sandbox with a page.* automation
// API. It reuses package ptc's limits, watchdog and console, and drives the
// same Session (and therefore the same Fetch SSRF filter) as the single-step
// tools. Every page operation counts against MaxOps; exceeding it terminates
// the VM with an uncatchable limit error.
func (s *Session) RunProgram(ctx context.Context, source string, opts ProgramOptions) (*ptc.Result, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultProgramTimeout
	}
	if timeout > MaxProgramTimeout {
		timeout = MaxProgramTimeout
	}
	maxOps := opts.MaxOps
	if maxOps <= 0 {
		maxOps = DefaultProgramOps
	}
	if maxOps > MaxProgramOps {
		maxOps = MaxProgramOps
	}
	lim := ptc.DefaultLimits()
	lim.Timeout = timeout
	lim.MaxOperations = maxOps
	prog := &pageProgram{sess: s, saveScreenshot: opts.SaveScreenshot}
	return ptc.RunWithProgram(ctx, source, ptc.EmptyExecutor{}, prog, lim)
}

// pageProgram installs the page.* globals.
type pageProgram struct {
	sess           *Session
	saveScreenshot ScreenshotSaver
}

func (p *pageProgram) Install(vm *goja.Runtime, host *ptc.Host) {
	page := vm.NewObject()
	_ = vm.Set("page", page)

	page.Set("goto", func(call goja.FunctionCall) goja.Value {
		rawURL := strings.TrimSpace(argString(call, 0))
		if rawURL == "" {
			panic(vm.NewTypeError("page.goto(url) 需要 URL"))
		}
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			if err := p.sess.Navigate(ctx, rawURL); err != nil {
				return nil, err
			}
			title, err := p.sess.Evaluate(ctx, "document.title")
			if err != nil {
				title = ""
			}
			return map[string]any{"url": rawURL, "title": title}, nil
		})
	})

	page.Set("click", func(call goja.FunctionCall) goja.Value {
		target := targetFrom(vm, call, 0)
		if target.Empty() {
			panic(vm.NewTypeError("page.click(target) 需要 {ref}/{selector}/{role,name}/{text}"))
		}
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			if err := p.sess.ClickTarget(ctx, target); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "target": target.describe()}, nil
		})
	})

	page.Set("fill", func(call goja.FunctionCall) goja.Value {
		target := targetFrom(vm, call, 0)
		if target.Empty() {
			panic(vm.NewTypeError("page.fill(target, text) 需要 {ref}/{selector}/{role,name}/{text}"))
		}
		text := argString(call, 1)
		submit := false
		if len(call.Arguments) > 2 {
			if opts, ok := call.Argument(2).Export().(map[string]any); ok {
				if v, ok := opts["submit"].(bool); ok {
					submit = v
				}
			}
		}
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			sensitive, err := p.sess.FillTarget(ctx, target, text, submit)
			if err != nil {
				return nil, err
			}
			// The typed text is never echoed, and password fields are marked so
			// scripts (and their logs) can tell the value stayed on the page.
			return map[string]any{"ok": true, "target": target.describe(), "redacted": sensitive}, nil
		})
	})

	page.Set("press", func(call goja.FunctionCall) goja.Value {
		key := argString(call, 0)
		if key == "" {
			panic(vm.NewTypeError("page.press(key) 需要按键名，如 Enter / Tab / Escape"))
		}
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			if err := p.sess.pressKey(ctx, key); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "key": key}, nil
		})
	})

	page.Set("waitFor", func(call goja.FunctionCall) goja.Value {
		spec, err := p.parseWait(vm, call)
		if err != nil {
			panic(vm.NewTypeError("%s", err.Error()))
		}
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			return p.wait(ctx, vm, spec)
		})
	})

	page.Set("observe", func(call goja.FunctionCall) goja.Value {
		max := 0
		if len(call.Arguments) > 0 {
			if opts, ok := call.Argument(0).Export().(map[string]any); ok {
				max = intFromAny(opts["max"])
			}
		}
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			elements, err := p.sess.Observe(ctx)
			if err != nil {
				return nil, err
			}
			if max <= 0 || max > len(elements) {
				max = len(elements)
			}
			out := make([]any, 0, max)
			for _, e := range elements[:max] {
				out = append(out, elementMap(e))
			}
			return out, nil
		})
	})

	page.Set("extract", func(call goja.FunctionCall) goja.Value {
		target := targetFrom(vm, call, 0)
		if target.Empty() {
			panic(vm.NewTypeError("page.extract(target) 需要 {ref}/{selector}/{role,name}/{text}"))
		}
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			return p.sess.ExtractTarget(ctx, target)
		})
	})

	page.Set("screenshot", func(goja.FunctionCall) goja.Value {
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			png, err := p.sess.Screenshot(ctx)
			if err != nil {
				return nil, err
			}
			sum := sha256.Sum256(png)
			out := map[string]any{
				"bytes":  len(png),
				"sha256": hex.EncodeToString(sum[:]),
			}
			if p.saveScreenshot != nil {
				path, storedSum, err := p.saveScreenshot(png)
				if err != nil {
					return nil, fmt.Errorf("保存截图失败：%w", err)
				}
				out["path"] = path
				if storedSum != "" {
					out["sha256"] = storedSum
				}
			}
			return out, nil
		})
	})
}

func elementMap(e Element) map[string]any {
	m := map[string]any{"ref": e.Ref, "role": e.Role}
	if e.Name != "" {
		m["name"] = e.Name
	}
	if e.Tag != "" {
		m["tag"] = e.Tag
	}
	if e.Type != "" {
		m["type"] = e.Type
	}
	if e.Href != "" {
		m["href"] = e.Href
	}
	if e.Disabled {
		m["disabled"] = true
	}
	if e.Checked != nil {
		m["checked"] = *e.Checked
	}
	if e.Sensitive {
		// Only the marker leaves the page.
		m["value"] = Redacted
	}
	return m
}

func hostResult(vm *goja.Runtime, host *ptc.Host, fn func(context.Context) (any, error)) goja.Value {
	v, err := host.Call(fn)
	if err != nil {
		if _, ok := ptc.IsLimit(err); ok {
			// The VM has already been interrupted; return without throwing so a
			// catch block cannot swallow the limit.
			return goja.Undefined()
		}
		panic(vm.NewGoError(err))
	}
	return vm.ToValue(v)
}

func argString(call goja.FunctionCall, i int) string {
	if len(call.Arguments) <= i {
		return ""
	}
	v := call.Argument(i)
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return ""
	}
	return v.String()
}

func intFromAny(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int64:
		return int(n)
	case int:
		return n
	}
	return 0
}

// targetFrom accepts "@e1" / CSS-selector strings and {ref|selector|role|name|text}
// objects.
func targetFrom(vm *goja.Runtime, call goja.FunctionCall, i int) Target {
	if len(call.Arguments) <= i {
		return Target{}
	}
	v := call.Argument(i)
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return Target{}
	}
	switch e := v.Export().(type) {
	case string:
		s := strings.TrimSpace(e)
		if s == "" {
			return Target{}
		}
		if strings.HasPrefix(s, "@") {
			return Target{Ref: s}
		}
		return Target{Selector: s}
	case map[string]any:
		return Target{
			Ref:      strings.TrimSpace(exportString(e["ref"])),
			Selector: strings.TrimSpace(exportString(e["selector"])),
			Role:     strings.TrimSpace(exportString(e["role"])),
			Name:     strings.TrimSpace(exportString(e["name"])),
			Text:     strings.TrimSpace(exportString(e["text"])),
		}
	}
	panic(vm.NewTypeError("target 必须是字符串（@eN 或 CSS 选择器）或对象"))
}

func exportString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// ---- waitFor ----

type waitSpec struct {
	selector string
	text     string
	ms       int
	timeout  time.Duration
	fn       goja.Callable
}

func (p *pageProgram) parseWait(vm *goja.Runtime, call goja.FunctionCall) (waitSpec, error) {
	spec := waitSpec{timeout: defaultWaitTimeout}
	if len(call.Arguments) == 0 {
		return spec, fmt.Errorf("page.waitFor(condition, options) 需要条件")
	}
	arg := call.Argument(0)
	if arg == nil || goja.IsUndefined(arg) || goja.IsNull(arg) {
		return spec, fmt.Errorf("page.waitFor(condition, options) 需要条件")
	}
	if fn, ok := goja.AssertFunction(arg); ok {
		spec.fn = fn
	} else {
		switch e := arg.Export().(type) {
		case string:
			s := strings.TrimSpace(e)
			if strings.HasPrefix(s, "text=") {
				spec.text = strings.TrimSpace(strings.TrimPrefix(s, "text="))
			} else {
				spec.selector = s
			}
		case int64:
			spec.ms = int(e)
		case float64:
			spec.ms = int(e)
		case map[string]any:
			spec.selector = strings.TrimSpace(exportString(e["selector"]))
			spec.text = strings.TrimSpace(exportString(e["text"]))
			spec.ms = intFromAny(e["ms"])
			if t := intFromAny(e["timeout"]); t > 0 {
				spec.timeout = time.Duration(t) * time.Millisecond
			}
		default:
			return spec, fmt.Errorf("page.waitFor 条件必须是毫秒数、CSS 选择器、text=... 或对象/函数")
		}
	}
	if len(call.Arguments) > 1 {
		if opts, ok := call.Argument(1).Export().(map[string]any); ok {
			if t := intFromAny(opts["timeout"]); t > 0 {
				spec.timeout = time.Duration(t) * time.Millisecond
			}
		}
	}
	if spec.timeout <= 0 {
		spec.timeout = defaultWaitTimeout
	}
	if spec.timeout > maxWaitTimeout {
		spec.timeout = maxWaitTimeout
	}
	if spec.selector == "" && spec.text == "" && spec.ms <= 0 && spec.fn == nil {
		return spec, fmt.Errorf("page.waitFor 条件为空")
	}
	return spec, nil
}

func (p *pageProgram) wait(ctx context.Context, vm *goja.Runtime, spec waitSpec) (any, error) {
	if spec.ms > 0 && spec.selector == "" && spec.text == "" && spec.fn == nil {
		if spec.ms > int(maxWaitTimeout/time.Millisecond) {
			spec.ms = int(maxWaitTimeout / time.Millisecond)
		}
		if err := sleepCtx(ctx, time.Duration(spec.ms)*time.Millisecond); err != nil {
			return nil, err
		}
		return true, nil
	}
	deadline := time.Now().Add(spec.timeout)
	for {
		ready, err := p.waitReady(ctx, vm, spec)
		if err != nil {
			return nil, err
		}
		if ready {
			return true, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("page.waitFor 超时（%s）", spec.describe())
		}
		if err := sleepCtx(ctx, waitPollInterval); err != nil {
			return nil, err
		}
	}
}

func (p *pageProgram) waitReady(ctx context.Context, vm *goja.Runtime, spec waitSpec) (bool, error) {
	switch {
	case spec.fn != nil:
		v, err := spec.fn(goja.Undefined())
		if err != nil {
			return false, fmt.Errorf("%v", err)
		}
		return v != nil && v.ToBoolean(), nil
	case spec.selector != "":
		out, err := p.sess.Evaluate(ctx, fmt.Sprintf(`/*forge:eval:wait-selector*/document.querySelector(%s) != null`, jsString(spec.selector)))
		if err != nil {
			return false, err
		}
		return out == "true", nil
	default:
		out, err := p.sess.Evaluate(ctx, fmt.Sprintf(`/*forge:eval:wait-text*/(document.body ? (document.body.innerText || '') : '').includes(%s)`, jsString(spec.text)))
		if err != nil {
			return false, err
		}
		return out == "true", nil
	}
}

func (s waitSpec) describe() string {
	switch {
	case s.fn != nil:
		return "函数条件"
	case s.selector != "":
		return "selector=" + s.selector
	default:
		return "text=" + s.text
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// ---- keyboard ----

var keyCodes = map[string]int{
	"Enter": 13, "Tab": 9, "Escape": 27, "Esc": 27, "Backspace": 8, "Delete": 46,
	"ArrowUp": 38, "ArrowDown": 40, "ArrowLeft": 37, "ArrowRight": 39,
	"Home": 36, "End": 35, "PageUp": 33, "PageDown": 34, "Space": 32,
}

func (s *Session) pressKey(ctx context.Context, key string) error {
	name := strings.TrimSpace(key)
	if name == "" {
		return fmt.Errorf("按键名不能为空")
	}
	if code, ok := keyCodes[name]; ok {
		for _, kind := range []string{"rawKeyDown", "keyUp"} {
			if _, err := s.cdp.call(ctx, "Input.dispatchKeyEvent", map[string]any{
				"type":                  kind,
				"key":                   name,
				"windowsVirtualKeyCode": code,
				"nativeVirtualKeyCode":  code,
			}); err != nil {
				return err
			}
		}
		return nil
	}
	if len([]rune(name)) == 1 {
		_, err := s.cdp.call(ctx, "Input.insertText", map[string]any{"text": name})
		return err
	}
	return fmt.Errorf("不支持的按键：%s", name)
}
