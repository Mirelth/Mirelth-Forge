//go:build darwin

package computeruse

import (
	"bytes"
	"context"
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
	lw, lh, err := darwinLogicalScreen(ctx)
	if err != nil {
		return nil, err
	}
	scale := b.detectScale(ctx)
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
