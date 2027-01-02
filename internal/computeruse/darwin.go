//go:build darwin

package computeruse

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

// darwinBackend uses the built-in screencapture/osascript tools, plus cliclick
// when installed for precise pointer movement and dragging.
type darwinBackend struct {
	cliclick string

	mu    sync.Mutex
	scale float64
}

func newPlatformBackend() Backend {
	path, _ := exec.LookPath("cliclick")
	return &darwinBackend{cliclick: path}
}

func (b *darwinBackend) Name() string { return "macos-screencapture" }

func (b *darwinBackend) Available() bool {
	_, err := exec.LookPath("screencapture")
	return err == nil
}

func (b *darwinBackend) ScreenSize(ctx context.Context) (int, int, float64, error) {
	lw, lh, err := darwinLogicalScreen(ctx)
	if err != nil {
		return 0, 0, 0, err
	}
	scale := b.detectScale(ctx)
	return int(float64(lw) * scale), int(float64(lh) * scale), scale, nil
}

func (b *darwinBackend) detectScale(ctx context.Context) float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.scale > 0 {
		return b.scale
	}
	b.scale = 1
	out, err := runDarwinCmd(ctx, nil, "system_profiler", "SPDisplaysDataType")
	if err != nil {
		return b.scale
	}
	var physW, uiW int
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "Resolution:"):
			if w, _, ok := parseTwoInts(trimmed); ok {
				physW = w
			}
		case strings.HasPrefix(trimmed, "UI Looks like:"):
			if w, _, ok := parseTwoInts(trimmed); ok {
				uiW = w
			}
		}
	}
	if physW > 0 && uiW > 0 && physW >= uiW {
		b.scale = float64(physW) / float64(uiW)
	}
	return b.scale
}

func (b *darwinBackend) Displays(ctx context.Context) ([]Display, error) {
	scale := b.detectScale(ctx)
	// Enumerate every NSScreen (multi-monitor) via JXA; fall back to the
	// logical primary screen when osascript/AppKit is unavailable.
	script := `ObjC.import('AppKit');
var s = $.NSScreen.screens;
var out = [];
for (var i = 0; i < s.count; i++) {
  var f = s.objectAtIndex(i).frame;
  var sc = s.objectAtIndex(i).backingScaleFactor;
  out.push({x: f.origin.x, y: f.origin.y, w: f.size.width, h: f.size.height, scale: sc, primary: i === 0});
}
JSON.stringify(out);`
	if out, err := runDarwinCmd(ctx, nil, "osascript", "-l", "JavaScript", "-e", script); err == nil {
		if displays, perr := parseDarwinDisplaysJSON([]byte(strings.TrimSpace(out)), scale); perr == nil && len(displays) > 0 {
			return displays, nil
		}
	}
	lw, lh, err := darwinLogicalScreen(ctx)
	if err != nil {
		return nil, err
	}
	return []Display{{
		Index: 0, Name: "primary", Primary: true, X: 0, Y: 0,
		Width: int(math.Round(float64(lw) * scale)), Height: int(math.Round(float64(lh) * scale)),
	}}, nil
}

func (b *darwinBackend) Windows(ctx context.Context) ([]Window, error) {
	script := `tell application "System Events"
set out to ""
repeat with p in (every application process whose background only is false)
  set pidv to unix id of p
  set pname to name of p
  repeat with w in (every window of p)
    set wname to ""
    try
      set wname to name of w
    end try
    set pos to position of w
    set sz to size of w
    set out to out & pidv & tab & (item 1 of pos) & "," & (item 2 of pos) & "," & (item 1 of sz) & "," & (item 2 of sz) & tab & pname & tab & wname & linefeed
  end repeat
end repeat
return out
end tell`
	out, err := runDarwinCmd(ctx, nil, "osascript", "-e", script)
	if err != nil {
		return nil, err
	}
	scale := b.detectScale(ctx)
	var windows []Window
	for _, line := range strings.Split(out, "\n") {
		parts := strings.SplitN(line, "\t", 4)
		if len(parts) < 4 {
			continue
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(parts[0]))
		geo := strings.Split(parts[1], ",")
		if len(geo) != 4 {
			continue
		}
		var nums [4]int
		ok := true
		for i := range geo {
			n, err := strconv.Atoi(strings.TrimSpace(geo[i]))
			if err != nil {
				ok = false
				break
			}
			nums[i] = n
		}
		if !ok || nums[2] <= 0 || nums[3] <= 0 {
			continue
		}
		pname := sanitizeAppleField(parts[2])
		wname := sanitizeAppleField(parts[3])
		title := pname
		if wname != "" {
			title += " — " + wname
		}
		windows = append(windows, Window{
			ID:     fmt.Sprintf("%d:%s", pid, wname),
			PID:    pid,
			Title:  title,
			X:      int(math.Round(float64(nums[0]) * scale)),
			Y:      int(math.Round(float64(nums[1]) * scale)),
			Width:  int(math.Round(float64(nums[2]) * scale)),
			Height: int(math.Round(float64(nums[3]) * scale)),
		})
	}
	if windows == nil {
		return []Window{}, nil
	}
	return windows, nil
}

func (b *darwinBackend) FocusWindow(ctx context.Context, id string) error {
	pidText, windowName, _ := strings.Cut(id, ":")
	pid, err := strconv.Atoi(strings.TrimSpace(pidText))
	if err != nil {
		return fmt.Errorf("无效的 macOS 窗口 ID：%q", id)
	}
	raise := ""
	if windowName != "" {
		raise = fmt.Sprintf(`
  try
    perform action "AXRaise" of (first window of p whose name is "%s")
  end try`, appleQuote(windowName))
	}
	script := fmt.Sprintf(`tell application "System Events"
  set p to first application process whose unix id is %d
  set frontmost of p to true%s
end tell`, pid, raise)
	_, err = runDarwinCmd(ctx, nil, "osascript", "-e", script)
	return err
}

func sanitizeAppleField(s string) string {
	s = strings.ReplaceAll(s, "\t", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.ReplaceAll(s, "\n", " ")
}

func (b *darwinBackend) Capture(ctx context.Context, path string, region *Rect) error {
	args := []string{"-x", "-t", "png"}
	if region != nil {
		args = append(args, "-R", fmt.Sprintf("%d,%d,%d,%d", region.X, region.Y, region.Width, region.Height))
	}
	args = append(args, path)
	_, err := runDarwinCmd(ctx, nil, "screencapture", args...)
	return err
}

func (b *darwinBackend) Move(ctx context.Context, x, y int) error {
	if b.cliclick == "" {
		return fmt.Errorf("macOS 移动鼠标需要 cliclick（brew install cliclick）")
	}
	_, err := runDarwinCmd(ctx, nil, b.cliclick, fmt.Sprintf("m:%d,%d", x, y))
	return err
}

func (b *darwinBackend) Click(ctx context.Context, x, y int, button string, count int) error {
	command := ""
	switch button {
	case "left":
		command = "c"
	case "right":
		command = "rc"
	case "middle":
		command = "mc"
	default:
		return fmt.Errorf("不支持的鼠标按键 %q", button)
	}
	if b.cliclick != "" {
		cmds := make([]string, 0, count)
		for i := 0; i < count; i++ {
			cmds = append(cmds, fmt.Sprintf("%s:%d,%d", command, x, y))
			if i < count-1 {
				cmds = append(cmds, "w:60")
			}
		}
		_, err := runDarwinCmd(ctx, nil, b.cliclick, cmds...)
		return err
	}
	if button != "left" {
		return fmt.Errorf("macOS 非左键点击需要 cliclick（brew install cliclick）")
	}
	for i := 0; i < count; i++ {
		script := fmt.Sprintf(`tell application "System Events" to click at {%d, %d}`, x, y)
		if _, err := runDarwinCmd(ctx, nil, "osascript", "-e", script); err != nil {
			return err
		}
	}
	return nil
}

func (b *darwinBackend) Drag(ctx context.Context, fromX, fromY, toX, toY int, button string) error {
	if b.cliclick == "" {
		return fmt.Errorf("macOS 拖拽需要 cliclick（brew install cliclick）")
	}
	if button != "left" {
		return fmt.Errorf("cliclick 拖拽仅支持左键")
	}
	midX, midY := (fromX+toX)/2, (fromY+toY)/2
	_, err := runDarwinCmd(ctx, nil, b.cliclick,
		fmt.Sprintf("m:%d,%d", fromX, fromY),
		fmt.Sprintf("dd:%d,%d", fromX, fromY),
		fmt.Sprintf("dm:%d,%d", midX, midY),
		fmt.Sprintf("du:%d,%d", toX, toY),
	)
	return err
}

func (b *darwinBackend) Type(ctx context.Context, text string) error {
	prev, _ := runDarwinCmd(ctx, nil, "pbpaste")
	if err := runDarwinCmdWithInput(ctx, text, "pbcopy"); err != nil {
		return err
	}
	_, err := runDarwinCmd(ctx, nil, "osascript", "-e",
		`tell application "System Events" to keystroke "v" using {command down}`)
	if prev != "" {
		_ = runDarwinCmdWithInput(ctx, prev, "pbcopy")
	}
	return err
}

func (b *darwinBackend) Key(ctx context.Context, combo KeyCombo) error {
	mods := make([]string, 0, len(combo.Mods))
	for _, m := range combo.Mods {
		switch m {
		case "ctrl":
			mods = append(mods, "control down")
		case "alt":
			mods = append(mods, "option down")
		case "shift":
			mods = append(mods, "shift down")
		case "meta":
			mods = append(mods, "command down")
		}
	}
	var script string
	if code, ok := darwinKeyCodes[combo.Key]; ok {
		if len(mods) > 0 {
			script = fmt.Sprintf(`tell application "System Events" to key code %d using {%s}`, code, strings.Join(mods, ", "))
		} else {
			script = fmt.Sprintf(`tell application "System Events" to key code %d`, code)
		}
	} else {
		if len(mods) > 0 {
			script = fmt.Sprintf(`tell application "System Events" to keystroke "%s" using {%s}`, appleQuote(combo.Key), strings.Join(mods, ", "))
		} else {
			script = fmt.Sprintf(`tell application "System Events" to keystroke "%s"`, appleQuote(combo.Key))
		}
	}
	_, err := runDarwinCmd(ctx, nil, "osascript", "-e", script)
	return err
}

func (b *darwinBackend) Scroll(ctx context.Context, x, y, dx, dy int) error {
	if b.cliclick != "" && x != NoCoord && y != NoCoord {
		_, _ = runDarwinCmd(ctx, nil, b.cliclick, fmt.Sprintf("m:%d,%d", x, y))
	}
	key := ""
	switch {
	case dy > 0:
		key = "pageup"
	case dy < 0:
		key = "pagedown"
	case dx > 0:
		key = "right"
	case dx < 0:
		key = "left"
	default:
		return nil
	}
	steps := dx
	if dy != 0 {
		steps = dy
	}
	if steps < 0 {
		steps = -steps
	}
	if steps > 20 {
		steps = 20
	}
	combo := KeyCombo{Key: key}
	for i := 0; i < steps; i++ {
		if err := b.Key(ctx, combo); err != nil {
			return err
		}
	}
	return nil
}

// UITree reads the frontmost window's accessibility tree through JXA
// (osascript -l JavaScript, no CGO and no third-party tool needed). JXA
// positions are in logical points, so they are scaled to screenshot pixels.
func (b *darwinBackend) UITree(ctx context.Context, maxControls int) ([]Control, error) {
	if maxControls <= 0 {
		maxControls = DefaultUITreeMaxControls
	}
	if maxControls > MaxUITreeMaxControls {
		maxControls = MaxUITreeMaxControls
	}
	script := fmt.Sprintf(darwinUITreeScript, maxControls)
	out, err := runDarwinCmd(ctx, nil, "osascript", "-l", "JavaScript", "-e", script)
	if err != nil {
		return nil, fmt.Errorf("读取 macOS AX 控件树失败：%w", err)
	}
	var resp struct {
		OK    bool   `json:"ok"`
		Lines string `json:"lines"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &resp); err != nil {
		return nil, fmt.Errorf("解析 macOS AX 控件树响应失败：%w", err)
	}
	if !resp.OK {
		return nil, fmt.Errorf("读取 macOS AX 控件树失败：%s", resp.Error)
	}
	controls := parseUITreeRows(resp.Lines, maxControls)
	if scale := b.detectScale(ctx); scale > 0 && scale != 1 {
		for i := range controls {
			controls[i].X = int(math.Round(float64(controls[i].X) * scale))
			controls[i].Y = int(math.Round(float64(controls[i].Y) * scale))
			controls[i].Width = int(math.Round(float64(controls[i].Width) * scale))
			controls[i].Height = int(math.Round(float64(controls[i].Height) * scale))
		}
	}
	return controls, nil
}

const darwinUITreeScript = `(function () {
  var max = %d;
  var lines = [];
  var visited = 0;
  var interactive = {
    AXButton: 1, AXTextField: 1, AXTextArea: 1, AXSecureTextField: 1, AXSearchField: 1,
    AXCheckBox: 1, AXRadioButton: 1, AXPopUpButton: 1, AXMenuButton: 1, AXMenuItem: 1,
    AXLink: 1, AXSlider: 1, AXIncrementor: 1, AXComboBox: 1, AXDisclosureTriangle: 1
  };
  var roleMap = {
    AXButton: 'button', AXTextField: 'edit', AXTextArea: 'edit', AXSecureTextField: 'edit',
    AXSearchField: 'edit', AXCheckBox: 'checkbox', AXRadioButton: 'radiobutton',
    AXPopUpButton: 'combobox', AXMenuButton: 'menuitem', AXMenuItem: 'menuitem',
    AXLink: 'hyperlink', AXSlider: 'slider', AXIncrementor: 'spinner',
    AXComboBox: 'combobox', AXDisclosureTriangle: 'button'
  };
  function clean(v) {
    if (v === undefined || v === null) { return ''; }
    return String(v).replace(/[\t\r\n]+/g, ' ').trim();
  }
  function tryGet(el, prop) {
    try {
      var fn = el[prop];
      if (typeof fn !== 'function') { return null; }
      return fn.call(el);
    } catch (e) {
      return null;
    }
  }
  function walk(el, depth) {
    if (el === null || el === undefined || lines.length >= max || depth > 10 || visited > 800) { return; }
    visited++;
    var role = tryGet(el, 'role') || '';
    var focused = tryGet(el, 'focused') === true;
    var x = null, y = null, w = 0, h = 0;
    var pos = tryGet(el, 'position');
    if (pos && pos.length >= 2) { x = pos[0]; y = pos[1]; }
    var sz = tryGet(el, 'size');
    if (sz && sz.length >= 2) { w = sz[0]; h = sz[1]; }
    if ((interactive[role] === 1 || focused) && x !== null && y !== null && w > 0 && h > 0) {
      var text = clean(tryGet(el, 'title') || tryGet(el, 'description') || tryGet(el, 'name') || '');
      var val = '';
      if (role === 'AXSecureTextField') {
        val = '[REDACTED]';
      } else {
        var rawVal = tryGet(el, 'value');
        if (rawVal !== null && typeof rawVal !== 'object') { val = clean(rawVal); }
      }
      var flags = [];
      if (focused) { flags.push('focused'); }
      if (tryGet(el, 'enabled') === false) { flags.push('disabled'); }
      var mapped = roleMap[role] || role.toLowerCase().replace(/^ax/, '');
      lines.push([mapped, text, val, String(Math.round(x)), String(Math.round(y)), String(Math.round(w)), String(Math.round(h)), flags.join(',')].join('\t'));
    }
    var kids = tryGet(el, 'uiElements');
    if (kids && kids.length) {
      for (var i = 0; i < kids.length; i++) {
        if (lines.length >= max) { return; }
        walk(kids[i], depth + 1);
      }
    }
  }
  try {
    var se = Application('System Events');
    var procs = se.processes.whose({frontmost: true})();
    if (!procs || procs.length === 0) { throw new Error('没有前台应用'); }
    var windows = procs[0].windows();
    if (!windows || windows.length === 0) { throw new Error('前台应用没有窗口'); }
    walk(windows[0], 0);
    return JSON.stringify({ok: true, lines: lines.join('\n')});
  } catch (e) {
    return JSON.stringify({ok: false, error: String(e)});
  }
})()`

var darwinKeyCodes = map[string]int{
	"enter": 36, "tab": 48, "space": 49, "backspace": 51, "esc": 53,
	"delete": 117, "home": 115, "end": 119, "pageup": 116, "pagedown": 121,
	"left": 123, "right": 124, "down": 125, "up": 126,
	"f1": 122, "f2": 120, "f3": 99, "f4": 118, "f5": 96, "f6": 97,
	"f7": 98, "f8": 100, "f9": 101, "f10": 109, "f11": 103, "f12": 111,
}

func darwinLogicalScreen(ctx context.Context) (int, int, error) {
	out, err := runDarwinCmd(ctx, nil, "osascript", "-e",
		`tell application "Finder" to get bounds of window of desktop`)
	if err != nil {
		return 0, 0, err
	}
	w, h, ok := parseTwoInts(out)
	if !ok {
		return 0, 0, fmt.Errorf("无法解析屏幕尺寸输出：%q", strings.TrimSpace(out))
	}
	return w, h, nil
}

func parseTwoInts(s string) (int, int, bool) {
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return (r < '0' || r > '9') && r != '-'
	})
	var nums []int
	for _, f := range fields {
		if f == "-" || f == "" {
			continue
		}
		n, err := strconv.Atoi(f)
		if err != nil {
			continue
		}
		nums = append(nums, n)
	}
	if len(nums) < 2 {
		return 0, 0, false
	}
	return nums[0], nums[1], true
}

func appleQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

func runDarwinCmd(ctx context.Context, stdin []byte, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return stdout.String(), fmt.Errorf("%s 执行失败：%s", name, msg)
	}
	return stdout.String(), nil
}

func runDarwinCmdWithInput(ctx context.Context, input, name string, args ...string) error {
	_, err := runDarwinCmd(ctx, []byte(input), name, args...)
	return err
}
