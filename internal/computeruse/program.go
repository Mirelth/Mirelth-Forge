package computeruse

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/ptc"
	"github.com/Mirelth/Mirelth-Forge/js"
)

const (
	// DefaultProgramTimeout bounds one desktop program's wall clock.
	DefaultProgramTimeout = 120 * time.Second
	// MaxProgramTimeout is the hard cap accepted by RunProgram.
	MaxProgramTimeout = 300 * time.Second
	// DefaultProgramOps is the default per-program operation quota.
	DefaultProgramOps = 120
	// MaxProgramOps caps the configurable quota.
	MaxProgramOps     = 1000
	maxProgramSleepMs = 30000
)

// ScreenshotSaver stores a PNG and returns its path and content hash.
type ScreenshotSaver func(png []byte) (path, sum string, err error)

// ProgramOptions configures one desktop automation program run.
type ProgramOptions struct {
	// Timeout is the wall-clock limit; zero means DefaultProgramTimeout.
	Timeout time.Duration
	// MaxOps is the operation quota; zero means DefaultProgramOps.
	MaxOps int
	// SaveScreenshot, when set, persists computer.screenshot() output.
	SaveScreenshot ScreenshotSaver
}

// RunProgram executes source in the PTC goja sandbox with a computer.*
// automation API (click/type/key/waitSettle/diff/screenshot/uiTree). It reuses
// package ptc's limits, watchdog and console and drives the same Session (and
// therefore the same scope/coordinate conversion) as the single-step tools.
// Every computer.* call counts against MaxOps; exceeding it terminates the VM
// with an uncatchable limit error.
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
	prog := &desktopProgram{sess: s, saveScreenshot: opts.SaveScreenshot, tracker: NewChangeTracker()}
	return ptc.RunWithProgram(ctx, source, ptc.EmptyExecutor{}, prog, lim)
}

// desktopProgram installs the computer.* globals.
type desktopProgram struct {
	sess           *Session
	saveScreenshot ScreenshotSaver
	tracker        *ChangeTracker
}

func (p *desktopProgram) Install(vm *goja.Runtime, host *ptc.Host) {
	computer := vm.NewObject()
	_ = vm.Set("computer", computer)

	computer.Set("screenshot", func(call goja.FunctionCall) goja.Value {
		opts := optMap(call, 0)
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			region, err := p.regionFor(ctx, opts)
			if err != nil {
				return nil, err
			}
			data, shot, err := p.sess.CapturePNG(ctx, region)
			if err != nil {
				return nil, err
			}
			path := shot.Path
			sum := ImageSHA256(data)
			if p.saveScreenshot != nil {
				savedPath, savedSum, serr := p.saveScreenshot(data)
				if serr != nil {
					return nil, fmt.Errorf("保存截图失败：%w", serr)
				}
				if savedPath != "" {
					path = savedPath
				}
				if savedSum != "" {
					sum = savedSum
				}
			}
			p.tracker.SetBaseline(data)
			return map[string]any{
				"path":   path,
				"sha256": sum,
				"width":  shot.Width,
				"height": shot.Height,
				"bytes":  len(data),
			}, nil
		})
	})

	computer.Set("diff", func(call goja.FunctionCall) goja.Value {
		opts := optMap(call, 0)
		threshold := floatOpt(opts, "threshold", 0)
		update := boolOpt(opts, "update", false)
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			region, err := p.regionFor(ctx, opts)
			if err != nil {
				return nil, err
			}
			data, _, err := p.sess.CapturePNG(ctx, region)
			if err != nil {
				return nil, err
			}
			res, err := p.tracker.ComparePNG(data, threshold)
			if err != nil {
				return nil, err
			}
			if update {
				p.tracker.SetBaseline(data)
			}
			return res.Map(), nil
		})
	})

	computer.Set("waitSettle", func(call goja.FunctionCall) goja.Value {
		opts := optMap(call, 0)
		sopts := SettleOptions{
			Timeout:      durationMsOpt(opts, "timeout_ms", DefaultSettleTimeout),
			Interval:     durationMsOpt(opts, "interval_ms", DefaultSettleInterval),
			Threshold:    floatOpt(opts, "threshold", 0),
			StableFrames: intOpt(opts, "stable_frames", 0),
		}
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			region, err := p.regionFor(ctx, opts)
			if err != nil {
				return nil, err
			}
			res, data, shot, err := p.sess.WaitSettle(ctx, region, sopts)
			if err != nil {
				return nil, err
			}
			if !p.tracker.HasBaseline() {
				p.tracker.SetBaseline(data)
			}
			return map[string]any{
				"settled":            true,
				"polls":              res.Polls,
				"elapsed_ms":         res.Elapsed.Milliseconds(),
				"sha256":             res.SHA256,
				"width":              shot.Width,
				"height":             shot.Height,
				"stable_frames":      res.Stable,
				"last_changed_ratio": res.LastRatio,
			}, nil
		})
	})

	computer.Set("uiTree", func(call goja.FunctionCall) goja.Value {
		opts := optMap(call, 0)
		max := intOpt(opts, "max", DefaultUITreeMaxControls)
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			controls, err := p.sess.UITree(ctx, max)
			if err != nil {
				return nil, err
			}
			out := make([]any, 0, len(controls))
			for _, c := range controls {
				m := map[string]any{"role": c.Role, "x": c.X, "y": c.Y}
				if c.Text != "" {
					m["text"] = c.Text
				}
				if c.Value != "" {
					m["value"] = c.Value
				}
				if c.Width > 0 {
					m["width"] = c.Width
				}
				if c.Height > 0 {
					m["height"] = c.Height
				}
				if c.Focused {
					m["focused"] = true
				}
				if c.Disabled {
					m["disabled"] = true
				}
				out = append(out, m)
			}
			return out, nil
		})
	})

	computer.Set("windows", func(call goja.FunctionCall) goja.Value {
		filter := strings.ToLower(strings.TrimSpace(argString(call, 0)))
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			wins, err := p.sess.Windows(ctx)
			if err != nil {
				return nil, err
			}
			out := make([]any, 0, len(wins))
			for _, w := range wins {
				if filter != "" && !strings.Contains(strings.ToLower(w.Title), filter) {
					continue
				}
				out = append(out, map[string]any{
					"id": w.ID, "pid": w.PID, "title": w.Title,
					"x": w.X, "y": w.Y, "width": w.Width, "height": w.Height,
				})
				if len(out) >= 120 {
					break
				}
			}
			return out, nil
		})
	})

	computer.Set("findControl", func(call goja.FunctionCall) goja.Value {
		opts := optMap(call, 0)
		role := exportString(opts["role"])
		text := exportString(opts["text"])
		retryMS := intOpt(opts, "retry_ms", 0)
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			c, err := p.sess.FindControl(ctx, role, text, retryMS)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"role": c.Role, "text": c.Text, "value": c.Value,
				"x": c.X, "y": c.Y, "width": c.Width, "height": c.Height,
				"focused": c.Focused, "disabled": c.Disabled,
			}, nil
		})
	})

	computer.Set("clickControl", func(call goja.FunctionCall) goja.Value {
		opts := optMap(call, 0)
		role := exportString(opts["role"])
		text := exportString(opts["text"])
		button := exportString(opts["button"])
		count := intOpt(opts, "count", 1)
		retryMS := intOpt(opts, "retry_ms", 0)
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			c, err := p.sess.ClickControl(ctx, role, text, button, count, retryMS)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"role": c.Role, "text": c.Text, "x": c.X, "y": c.Y,
				"clicked": true,
			}, nil
		})
	})

	computer.Set("click", func(call goja.FunctionCall) goja.Value {
		x, xok := callInt(call, 0)
		y, yok := callInt(call, 1)
		if !xok || !yok {
			panic(vm.NewTypeError("computer.click(x, y, options?) 需要整数坐标（绝对虚拟屏幕像素）"))
		}
		opts := optMap(call, 2)
		button := stringOpt(opts, "button", "left")
		count := intOpt(opts, "count", 1)
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			if err := p.sess.Click(ctx, x, y, button, count); err != nil {
				return nil, err
			}
			btn := strings.ToLower(strings.TrimSpace(button))
			if btn == "" {
				btn = "left"
			}
			if count < 1 {
				count = 1
			}
			if count > 3 {
				count = 3
			}
			return map[string]any{"ok": true, "x": x, "y": y, "button": btn, "count": count}, nil
		})
	})

	computer.Set("move", func(call goja.FunctionCall) goja.Value {
		x, xok := callInt(call, 0)
		y, yok := callInt(call, 1)
		if !xok || !yok {
			panic(vm.NewTypeError("computer.move(x, y) 需要整数坐标"))
		}
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			if err := p.sess.Move(ctx, x, y); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "x": x, "y": y}, nil
		})
	})

	computer.Set("drag", func(call goja.FunctionCall) goja.Value {
		var fx, fy, tx, ty int
		var opts map[string]any
		if m, ok := argMap(call, 0); ok {
			fx, _ = intOK(firstPresent(m, "from_x", "fromX"))
			fy, _ = intOK(firstPresent(m, "from_y", "fromY"))
			tx, _ = intOK(firstPresent(m, "to_x", "toX"))
			ty, _ = intOK(firstPresent(m, "to_y", "toY"))
			opts = m
		} else {
			var ok1, ok2, ok3, ok4 bool
			fx, ok1 = callInt(call, 0)
			fy, ok2 = callInt(call, 1)
			tx, ok3 = callInt(call, 2)
			ty, ok4 = callInt(call, 3)
			if !ok1 || !ok2 || !ok3 || !ok4 {
				panic(vm.NewTypeError("computer.drag(fromX, fromY, toX, toY, options?) 需要整数坐标"))
			}
			opts = optMap(call, 4)
		}
		button := stringOpt(opts, "button", "left")
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			if err := p.sess.Drag(ctx, fx, fy, tx, ty, button); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "from_x": fx, "from_y": fy, "to_x": tx, "to_y": ty}, nil
		})
	})

	computer.Set("type", func(call goja.FunctionCall) goja.Value {
		text := argString(call, 0)
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			if err := p.sess.Type(ctx, text); err != nil {
				return nil, err
			}
			// Never echo typed content: it may be a password or secret.
			return map[string]any{"ok": true, "chars": len([]rune(text))}, nil
		})
	})

	computer.Set("key", func(call goja.FunctionCall) goja.Value {
		combo := strings.TrimSpace(argString(call, 0))
		if combo == "" {
			panic(vm.NewTypeError("computer.key(combo) 需要按键名，如 enter / ctrl+c / alt+tab"))
		}
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			if err := p.sess.Key(ctx, combo); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "key": combo}, nil
		})
	})

	computer.Set("scroll", func(call goja.FunctionCall) goja.Value {
		var direction string
		amount := 3
		x, y := NoCoord, NoCoord
		hasXY := false
		if m, ok := argMap(call, 0); ok {
			direction = strings.TrimSpace(exportString(m["direction"]))
			amount = intOpt(m, "amount", 3)
			if v, ok := intOK(m["x"]); ok {
				if vy, ok2 := intOK(m["y"]); ok2 {
					x, y, hasXY = v, vy, true
				}
			}
		} else {
			direction = strings.TrimSpace(argString(call, 0))
			if len(call.Arguments) > 1 {
				if m, ok := argMap(call, 1); ok {
					amount = intOpt(m, "amount", 3)
					if v, ok := intOK(m["x"]); ok {
						if vy, ok2 := intOK(m["y"]); ok2 {
							x, y, hasXY = v, vy, true
						}
					}
				} else if n, ok := intOK(call.Argument(1).Export()); ok {
					amount = n
				}
			}
			if len(call.Arguments) > 3 {
				if v, ok := intOK(call.Argument(2).Export()); ok {
					x = v
				}
				if v, ok := intOK(call.Argument(3).Export()); ok {
					y = v
					hasXY = true
				}
			}
		}
		direction = strings.ToLower(direction)
		if amount < 1 {
			amount = 1
		}
		if amount > 20 {
			amount = 20
		}
		var dx, dy int
		switch direction {
		case "up":
			dy = amount
		case "down":
			dy = -amount
		case "right":
			dx = amount
		case "left":
			dx = -amount
		default:
			panic(vm.NewTypeError("computer.scroll direction 必须是 up/down/left/right"))
		}
		if !hasXY {
			x, y = NoCoord, NoCoord
		}
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			if err := p.sess.Scroll(ctx, x, y, dx, dy); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "direction": direction, "amount": amount, "dx": dx, "dy": dy}, nil
		})
	})

	computer.Set("focus", func(call goja.FunctionCall) goja.Value {
		ref := strings.TrimSpace(argString(call, 0))
		if ref == "" {
			panic(vm.NewTypeError("computer.focus(window) 需要窗口 ID 或标题片段"))
		}
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			win, err := resolveProgramWindow(ctx, p.sess, ref)
			if err != nil {
				return nil, err
			}
			if err := p.sess.FocusWindow(ctx, win.ID); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "id": win.ID, "title": win.Title}, nil
		})
	})

	computer.Set("wait", func(call goja.FunctionCall) goja.Value {
		ms, ok := callInt(call, 0)
		if !ok || ms < 0 {
			ms = 0
		}
		if ms > maxProgramSleepMs {
			ms = maxProgramSleepMs
		}
		return hostResult(vm, host, func(ctx context.Context) (any, error) {
			if err := sleepCtx(ctx, time.Duration(ms)*time.Millisecond); err != nil {
				return nil, err
			}
			return true, nil
		})
	})
}

// regionFor resolves screenshot/diff options ({region:{x,y,width,height}} or
// {window:"title fragment"}). It may enumerate windows through the Session.
func (p *desktopProgram) regionFor(ctx context.Context, opts map[string]any) (*Rect, error) {
	if opts == nil {
		return nil, nil
	}
	if raw, ok := opts["region"]; ok && raw != nil {
		obj, ok := raw.(map[string]any)
		if !ok {
			return nil, errors.New("region 必须是包含 x/y/width/height 的对象")
		}
		w := intFromAny(obj["width"])
		h := intFromAny(obj["height"])
		if w <= 0 || h <= 0 {
			return nil, fmt.Errorf("无效 region：width/height 必须为正（收到 %dx%d）", w, h)
		}
		x, _ := intOK(obj["x"])
		y, _ := intOK(obj["y"])
		return &Rect{X: x, Y: y, Width: w, Height: h}, nil
	}
	if ref := strings.TrimSpace(exportString(opts["window"])); ref != "" {
		win, err := resolveProgramWindow(ctx, p.sess, ref)
		if err != nil {
			return nil, err
		}
		return &Rect{X: win.X, Y: win.Y, Width: win.Width, Height: win.Height}, nil
	}
	return nil, nil
}

func resolveProgramWindow(ctx context.Context, sess *Session, ref string) (Window, error) {
	windows, err := sess.Windows(ctx)
	if err != nil {
		return Window{}, fmt.Errorf("枚举窗口失败：%w", err)
	}
	for _, w := range windows {
		if w.ID == ref {
			return w, nil
		}
	}
	needle := strings.ToLower(strings.TrimSpace(ref))
	var matches []Window
	for _, w := range windows {
		if strings.Contains(strings.ToLower(w.Title), needle) {
			matches = append(matches, w)
		}
	}
	switch len(matches) {
	case 0:
		return Window{}, fmt.Errorf("未找到匹配 %q 的窗口（共 %d 个可见窗口，可调用 computer.windows() 查询）", ref, len(windows))
	case 1:
		return matches[0], nil
	default:
		var lines []string
		for i, w := range matches {
			if i >= 5 {
				break
			}
			lines = append(lines, fmt.Sprintf("id=%s %q", w.ID, w.Title))
		}
		return Window{}, fmt.Errorf("窗口 %q 匹配到 %d 个结果，请用更精确的标题或 ID：\n%s", ref, len(matches), strings.Join(lines, "\n"))
	}
}

// ---- goja helpers ----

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

func callInt(call goja.FunctionCall, i int) (int, bool) {
	if len(call.Arguments) <= i {
		return 0, false
	}
	v := call.Argument(i)
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return 0, false
	}
	return intOK(v.Export())
}

func argMap(call goja.FunctionCall, i int) (map[string]any, bool) {
	if len(call.Arguments) <= i {
		return nil, false
	}
	v := call.Argument(i)
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil, false
	}
	m, ok := v.Export().(map[string]any)
	return m, ok
}

func optMap(call goja.FunctionCall, i int) map[string]any {
	m, _ := argMap(call, i)
	return m
}

func firstPresent(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v
		}
	}
	return nil
}

func exportString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func intOK(v any) (int, bool) {
	switch n := v.(type) {
	case float64:
		return int(n), true
	case int64:
		return int(n), true
	case int:
		return n, true
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i), true
		}
		if f, err := n.Float64(); err == nil {
			return int(f), true
		}
	}
	return 0, false
}

func intFromAny(v any) int {
	n, _ := intOK(v)
	return n
}

func intOpt(opts map[string]any, key string, def int) int {
	if opts == nil {
		return def
	}
	v, ok := opts[key]
	if !ok || v == nil {
		return def
	}
	if n, ok := intOK(v); ok {
		return n
	}
	return def
}

func floatOpt(opts map[string]any, key string, def float64) float64 {
	if opts == nil {
		return def
	}
	v, ok := opts[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case float64:
		return n
	case int64:
		return float64(n)
	case int:
		return float64(n)
	}
	return def
}

func boolOpt(opts map[string]any, key string, def bool) bool {
	if opts == nil {
		return def
	}
	if v, ok := opts[key].(bool); ok {
		return v
	}
	return def
}

func stringOpt(opts map[string]any, key, def string) string {
	if opts == nil {
		return def
	}
	if v := strings.TrimSpace(exportString(opts[key])); v != "" {
		return v
	}
	return def
}

func durationMsOpt(opts map[string]any, key string, def time.Duration) time.Duration {
	if opts == nil {
		return def
	}
	ms := intOpt(opts, key, -1)
	if ms < 0 {
		alt := strings.TrimSuffix(key, "_ms")
		if alt != key {
			ms = intOpt(opts, alt, -1)
		}
	}
	if ms <= 0 {
		return def
	}
	return time.Duration(ms) * time.Millisecond
}
