//go:build linux

package computeruse

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// linuxBackend uses existing CLI tools: grim/gnome-screenshot/ImageMagick/scrot
// for capture and xdotool for pointer/keyboard input. No CGO, no X11 headers.
type linuxBackend struct {
	capture string
	input   string
}

func newPlatformBackend() Backend {
	capture := ""
	for _, candidate := range []string{"grim", "gnome-screenshot", "import", "scrot", "spectacle"} {
		if _, err := exec.LookPath(candidate); err == nil {
			capture = candidate
			break
		}
	}
	input := chooseLinuxInputBackend(exec.LookPath, linuxWaylandSession())
	return &linuxBackend{capture: capture, input: input}
}

func (b *linuxBackend) Name() string {
	return fmt.Sprintf("linux-%s/%s", orNone(b.capture), orNone(b.input))
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func (b *linuxBackend) Available() bool {
	return b.capture != "" || b.input != ""
}

func (b *linuxBackend) ScreenSize(ctx context.Context) (int, int, float64, error) {
	if b.input != "xdotool" {
		// Query without moving the pointer: ydotool has no read-only size
		// query, so try xrandr under XWayland and otherwise report unknown.
		if w, h, ok := linuxXRandRScreenSize(ctx); ok {
			return w, h, 1, nil
		}
		return 0, 0, 1, nil
	}
	out, err := runLinuxCmd(ctx, nil, "xdotool", "getdisplaygeometry")
	if err != nil {
		return 0, 0, 1, nil
	}
	fields := strings.Fields(out)
	if len(fields) < 2 {
		return 0, 0, 1, nil
	}
	w, err1 := strconv.Atoi(fields[0])
	h, err2 := strconv.Atoi(fields[1])
	if err1 != nil || err2 != nil {
		return 0, 0, 1, nil
	}
	return w, h, 1, nil
}

var xrandrCurrentRe = regexp.MustCompile(`current\s+(\d+)\s*x\s*(\d+)`)

// linuxXRandRScreenSize reads the XRandR current mode without moving the mouse
// or mutating any Wayland state. ok is false when xrandr is unavailable.
func linuxXRandRScreenSize(ctx context.Context) (int, int, bool) {
	out, err := runLinuxCmd(ctx, nil, "xrandr", "--current")
	if err != nil {
		return 0, 0, false
	}
	m := xrandrCurrentRe.FindStringSubmatch(out)
	if len(m) != 3 {
		return 0, 0, false
	}
	w, err1 := strconv.Atoi(m[1])
	h, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil || w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

var xrandrMonitorRe = regexp.MustCompile(`^\s*(\d+):\s+(\S+)\s+(\d+)/\d+x(\d+)/\d+\+(-?\d+)\+(-?\d+)`)

func (b *linuxBackend) Displays(ctx context.Context) ([]Display, error) {
	if out, err := runLinuxCmd(ctx, nil, "xrandr", "--listmonitors"); err == nil {
		var displays []Display
		for _, line := range strings.Split(out, "\n") {
			m := xrandrMonitorRe.FindStringSubmatch(line)
			if len(m) != 7 {
				continue
			}
			index, _ := strconv.Atoi(m[1])
			width, _ := strconv.Atoi(m[3])
			height, _ := strconv.Atoi(m[4])
			x, _ := strconv.Atoi(m[5])
			y, _ := strconv.Atoi(m[6])
			name := strings.TrimLeft(m[2], "+*")
			displays = append(displays, Display{
				Index: index, Name: name, Primary: strings.Contains(m[2], "*"),
				X: x, Y: y, Width: width, Height: height,
			})
		}
		if len(displays) > 0 {
			return displays, nil
		}
	}
	if b.capture == "" && b.input != "xdotool" {
		return nil, ErrUnavailable
	}
	w, h, _, _ := b.ScreenSize(ctx)
	return []Display{{Index: 0, Name: "primary", Primary: true, X: 0, Y: 0, Width: w, Height: h}}, nil
}

func (b *linuxBackend) Windows(ctx context.Context) ([]Window, error) {
	if err := b.requireInput(); err != nil {
		return nil, err
	}
	out, err := runLinuxCmd(ctx, nil, "xdotool", "search", "--onlyvisible", "--name", ".*")
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(out)
	if len(ids) > 300 {
		ids = ids[:300]
	}
	windows := make([]Window, 0, len(ids))
	for _, id := range ids {
		nameOut, err := runLinuxCmd(ctx, nil, "xdotool", "getwindowname", id)
		if err != nil {
			continue
		}
		title := strings.TrimSpace(nameOut)
		if title == "" {
			continue
		}
		geo, err := runLinuxCmd(ctx, nil, "xdotool", "getwindowgeometry", "--shell", id)
		if err != nil {
			continue
		}
		win := Window{ID: id, Title: title}
		for _, line := range strings.Split(geo, "\n") {
			key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
			if !ok {
				continue
			}
			n, _ := strconv.Atoi(value)
			switch key {
			case "X":
				win.X = n
			case "Y":
				win.Y = n
			case "WIDTH":
				win.Width = n
			case "HEIGHT":
				win.Height = n
			}
		}
		if win.Width <= 0 || win.Height <= 0 {
			continue
		}
		if pidOut, perr := runLinuxCmd(ctx, nil, "xdotool", "getwindowpid", id); perr == nil {
			win.PID, _ = strconv.Atoi(strings.TrimSpace(pidOut))
		}
		windows = append(windows, win)
	}
	return windows, nil
}

func (b *linuxBackend) FocusWindow(ctx context.Context, id string) error {
	if err := b.requireInput(); err != nil {
		return err
	}
	if b.input != "xdotool" {
		return fmt.Errorf("Wayland 输入后端 %s 不支持窗口置前（需要 xdotool/X11）", b.input)
	}
	if _, err := runLinuxCmd(ctx, nil, "xdotool", "windowraise", id); err != nil {
		return err
	}
	// windowactivate needs an EWMH window manager; windowfocus still works under
	// bare Xvfb, so fall back to it when activation is unavailable.
	if _, err := runLinuxCmd(ctx, nil, "xdotool", "windowactivate", "--sync", id); err != nil {
		if _, ferr := runLinuxCmd(ctx, nil, "xdotool", "windowfocus", "--sync", id); ferr != nil {
			return err
		}
	}
	return nil
}

func (b *linuxBackend) Capture(ctx context.Context, path string, region *Rect) error {
	if b.capture == "" {
		return errors.New("未找到截图工具，请安装 grim（Wayland）、gnome-screenshot、ImageMagick(import) 或 scrot")
	}
	switch b.capture {
	case "grim":
		if region != nil {
			_, err := runLinuxCmd(ctx, nil, "grim", "-g", fmt.Sprintf("%d,%d %dx%d", region.X, region.Y, region.Width, region.Height), path)
			return err
		}
		_, err := runLinuxCmd(ctx, nil, "grim", path)
		return err
	case "import":
		if region != nil {
			_, err := runLinuxCmd(ctx, nil, "import", "-window", "root", "-crop", fmt.Sprintf("%dx%d+%d+%d", region.Width, region.Height, region.X, region.Y), path)
			return err
		}
		_, err := runLinuxCmd(ctx, nil, "import", "-window", "root", path)
		return err
	case "scrot":
		if region != nil {
			_, err := runLinuxCmd(ctx, nil, "scrot", "-a", fmt.Sprintf("%d,%d,%d,%d", region.X, region.Y, region.Width, region.Height), "-o", path)
			return err
		}
		_, err := runLinuxCmd(ctx, nil, "scrot", "-o", path)
		return err
	case "gnome-screenshot", "spectacle":
		if region != nil {
			return fmt.Errorf("%s 不支持区域截图，请安装 grim、ImageMagick(import) 或 scrot", b.capture)
		}
		if b.capture == "gnome-screenshot" {
			_, err := runLinuxCmd(ctx, nil, "gnome-screenshot", "-f", path)
			return err
		}
		_, err := runLinuxCmd(ctx, nil, "spectacle", "-b", "-n", "-o", path)
		return err
	}
	return fmt.Errorf("不支持的截图工具 %s", b.capture)
}

func (b *linuxBackend) requireInput() error {
	if b.input == "" {
		return errors.New("未找到输入工具，请安装 xdotool（X11）或 ydotool/wtype（Wayland）")
	}
	return nil
}

func (b *linuxBackend) requirePointerInput() error {
	if err := b.requireInput(); err != nil {
		return err
	}
	if b.input == "wtype" {
		return errors.New("wtype 仅支持 Wayland 文本输入；鼠标/按键组合操作请安装 ydotool")
	}
	return nil
}

func (b *linuxBackend) Move(ctx context.Context, x, y int) error {
	if err := b.requirePointerInput(); err != nil {
		return err
	}
	if b.input == "ydotool" {
		_, err := runLinuxCmd(ctx, nil, "ydotool", "mousemove", "--absolute", "-x", strconv.Itoa(x), "-y", strconv.Itoa(y))
		return err
	}
	_, err := runLinuxCmd(ctx, nil, "xdotool", "mousemove", "--sync", strconv.Itoa(x), strconv.Itoa(y))
	return err
}

func (b *linuxBackend) Click(ctx context.Context, x, y int, button string, count int) error {
	if err := b.requirePointerInput(); err != nil {
		return err
	}
	if b.input == "ydotool" {
		code := "0xC0"
		switch strings.ToLower(strings.TrimSpace(button)) {
		case "right":
			code = "0xC1"
		case "middle":
			code = "0xC2"
		}
		if _, err := runLinuxCmd(ctx, nil, "ydotool", "mousemove", "--absolute", "-x", strconv.Itoa(x), "-y", strconv.Itoa(y)); err != nil {
			return err
		}
		for i := 0; i < count; i++ {
			if _, err := runLinuxCmd(ctx, nil, "ydotool", "click", code); err != nil {
				return err
			}
		}
		return nil
	}
	btn, err := xdotoolButton(button)
	if err != nil {
		return err
	}
	_, err = runLinuxCmd(ctx, nil, "xdotool", "mousemove", strconv.Itoa(x), strconv.Itoa(y),
		"click", "--repeat", strconv.Itoa(count), btn)
	return err
}

func (b *linuxBackend) Drag(ctx context.Context, fromX, fromY, toX, toY int, button string) error {
	if err := b.requirePointerInput(); err != nil {
		return err
	}
	if b.input == "ydotool" {
		if err := b.Move(ctx, fromX, fromY); err != nil {
			return err
		}
		down, up := "0x40", "0x80"
		if strings.ToLower(strings.TrimSpace(button)) == "right" {
			down, up = "0x41", "0x81"
		}
		if _, err := runLinuxCmd(ctx, nil, "ydotool", "click", down); err != nil {
			return err
		}
		if _, err := runLinuxCmd(ctx, nil, "ydotool", "mousemove", "--absolute", "-x", strconv.Itoa(toX), "-y", strconv.Itoa(toY)); err != nil {
			_, _ = runLinuxCmd(ctx, nil, "ydotool", "click", up)
			return err
		}
		_, err := runLinuxCmd(ctx, nil, "ydotool", "click", up)
		return err
	}
	btn, err := xdotoolButton(button)
	if err != nil {
		return err
	}
	_, err = runLinuxCmd(ctx, nil, "xdotool",
		"mousemove", strconv.Itoa(fromX), strconv.Itoa(fromY),
		"mousedown", btn,
		"mousemove", "--sync", strconv.Itoa(toX), strconv.Itoa(toY),
		"mouseup", btn,
	)
	return err
}

func (b *linuxBackend) Type(ctx context.Context, text string) error {
	if err := b.requireInput(); err != nil {
		return err
	}
	switch b.input {
	case "wtype":
		_, err := runLinuxCmd(ctx, nil, "wtype", "--", text)
		return err
	case "ydotool":
		_, err := runLinuxCmd(ctx, nil, "ydotool", "type", "--", text)
		return err
	}
	_, err := runLinuxCmd(ctx, nil, "xdotool", "type", "--clearmodifiers", "--delay", "12", "--", text)
	return err
}

func (b *linuxBackend) Key(ctx context.Context, combo KeyCombo) error {
	if err := b.requirePointerInput(); err != nil {
		return err
	}
	if b.input == "ydotool" {
		_, err := runLinuxCmd(ctx, nil, "ydotool", "key", ydotoolKeySpec(combo))
		return err
	}
	parts := make([]string, 0, len(combo.Mods)+1)
	for _, mod := range combo.Mods {
		if mod == "meta" {
			parts = append(parts, "super")
			continue
		}
		parts = append(parts, mod)
	}
	key := combo.Key
	if mapped, ok := xdotoolKeys[key]; ok {
		key = mapped
	}
	parts = append(parts, key)
	_, err := runLinuxCmd(ctx, nil, "xdotool", "key", "--clearmodifiers", strings.Join(parts, "+"))
	return err
}

func (b *linuxBackend) Scroll(ctx context.Context, x, y, dx, dy int) error {
	if err := b.requirePointerInput(); err != nil {
		return err
	}
	if b.input == "ydotool" {
		code := ""
		steps := 0
		switch {
		case dy > 0:
			code, steps = "0xC4", dy
		case dy < 0:
			code, steps = "0xC5", -dy
		case dx > 0:
			code, steps = "0xC6", dx
		case dx < 0:
			code, steps = "0xC7", -dx
		default:
			return nil
		}
		if steps > 20 {
			steps = 20
		}
		if x != NoCoord && y != NoCoord {
			if err := b.Move(ctx, x, y); err != nil {
				return err
			}
		}
		for i := 0; i < steps; i++ {
			if _, err := runLinuxCmd(ctx, nil, "ydotool", "click", code); err != nil {
				return err
			}
		}
		return nil
	}
	button := ""
	steps := 0
	switch {
	case dy > 0:
		button, steps = "4", dy
	case dy < 0:
		button, steps = "5", -dy
	case dx > 0:
		button, steps = "7", dx
	case dx < 0:
		button, steps = "6", -dx
	default:
		return nil
	}
	if steps > 20 {
		steps = 20
	}
	args := []string{}
	if x != NoCoord && y != NoCoord {
		args = append(args, "mousemove", strconv.Itoa(x), strconv.Itoa(y))
	}
	args = append(args, "click", "--repeat", strconv.Itoa(steps), button)
	_, err := runLinuxCmd(ctx, nil, "xdotool", args...)
	return err
}

// UITree enumerates the focused window's controls via AT-SPI (python3 +
// pyatspi, no CGO). When pyatspi is unavailable it falls back to xdotool,
// which can only report the active window itself as a single control.
func (b *linuxBackend) UITree(ctx context.Context, maxControls int) ([]Control, error) {
	if maxControls <= 0 {
		maxControls = DefaultUITreeMaxControls
	}
	if maxControls > MaxUITreeMaxControls {
		maxControls = MaxUITreeMaxControls
	}
	if _, err := exec.LookPath("python3"); err == nil {
		if out, err := runLinuxCmd(ctx, nil, "python3", "-c", linuxATSPIScript, strconv.Itoa(maxControls)); err == nil {
			return parseUITreeRows(out, maxControls), nil
		}
	}
	if b.input == "xdotool" {
		return b.xdotoolUITree(ctx)
	}
	if _, err := exec.LookPath("xdotool"); err == nil {
		b.input = "xdotool"
		return b.xdotoolUITree(ctx)
	}
	return nil, errors.New("Linux UI 控件树需要 AT-SPI（安装 python3-pyatspi）或 xdotool")
}

func (b *linuxBackend) xdotoolUITree(ctx context.Context) ([]Control, error) {
	idOut, err := runLinuxCmd(ctx, nil, "xdotool", "getactivewindow")
	if err != nil {
		idOut, err = runLinuxCmd(ctx, nil, "xdotool", "getwindowfocus")
	}
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(idOut)
	if len(ids) == 0 {
		return nil, errors.New("xdotool 未返回活动窗口 ID")
	}
	id := ids[0]
	title, _ := runLinuxCmd(ctx, nil, "xdotool", "getwindowname", id)
	title = strings.Join(strings.Fields(strings.ReplaceAll(title, "\t", " ")), " ")
	geo, err := runLinuxCmd(ctx, nil, "xdotool", "getwindowgeometry", "--shell", id)
	if err != nil {
		return nil, err
	}
	x, y, w, h := 0, 0, 0, 0
	for _, line := range strings.Split(geo, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		n, _ := strconv.Atoi(value)
		switch key {
		case "X":
			x = n
		case "Y":
			y = n
		case "WIDTH":
			w = n
		case "HEIGHT":
			h = n
		}
	}
	if w <= 0 || h <= 0 {
		return []Control{}, nil
	}
	row := fmt.Sprintf("window\t%s\t\t%d\t%d\t%d\t%d\tfocused", title, x, y, w, h)
	return parseUITreeRows(row, 1), nil
}

const linuxATSPIScript = `import sys
try:
    import pyatspi
except Exception:
    sys.exit(3)

max_controls = 120
try:
    if len(sys.argv) > 1:
        max_controls = max(1, min(400, int(sys.argv[1])))
except Exception:
    pass

ROLE_MAP = {
    'push button': 'button', 'toggle button': 'togglebutton', 'check box': 'checkbox',
    'radio button': 'radiobutton', 'text': 'edit', 'entry': 'edit', 'password text': 'edit',
    'combo box': 'combobox', 'list item': 'listitem', 'menu item': 'menuitem',
    'check menu item': 'menuitem', 'radio menu item': 'menuitem', 'link': 'hyperlink',
    'slider': 'slider', 'spin button': 'spinner', 'page tab': 'tabitem', 'tree item': 'treeitem',
    'menu': 'menu', 'menu bar': 'menubar',
}
INTERACTIVE = set(ROLE_MAP.keys()) | {'menu list'}

def state_has(acc, state):
    try:
        return acc.getState().contains(state)
    except Exception:
        return False

def clean(v):
    if v is None:
        return ''
    return ' '.join(str(v).replace('\t', ' ').replace('\r', ' ').replace('\n', ' ').split())

try:
    desktop = pyatspi.Registry.getDesktop(0)
except Exception:
    sys.exit(4)

active = None
fallback = None
for app in desktop:
    if app is None:
        continue
    try:
        for win in app:
            if win is None:
                continue
            if fallback is None:
                fallback = win
            if state_has(win, pyatspi.STATE_ACTIVE) or state_has(win, pyatspi.STATE_FOCUSED):
                active = win
                break
    except Exception:
        continue
    if active is not None:
        break
root = active or fallback
if root is None:
    sys.exit(4)

lines = []
visited = [0]

def walk(acc, depth):
    if len(lines) >= max_controls or depth > 12 or visited[0] > 800:
        return
    visited[0] += 1
    try:
        role = acc.getRoleName() or ''
    except Exception:
        role = ''
    focused = state_has(acc, pyatspi.STATE_FOCUSED)
    showing = state_has(acc, pyatspi.STATE_SHOWING)
    if (role in INTERACTIVE or focused) and showing:
        x = y = w = h = 0
        try:
            ext = acc.queryComponent().getExtents(pyatspi.DESKTOP_COORDS)
            x, y, w, h = int(ext.x), int(ext.y), int(ext.width), int(ext.height)
        except Exception:
            w = h = 0
        if w > 0 and h > 0:
            text = clean(getattr(acc, 'name', '') or '')
            val = ''
            if role == 'password text':
                val = '[REDACTED]'
            else:
                try:
                    t = acc.queryText()
                    val = clean(t.getText(0, t.characterCount))
                except Exception:
                    try:
                        val = clean(acc.queryValue().currentValue)
                    except Exception:
                        val = ''
            flags = []
            if focused:
                flags.append('focused')
            if not state_has(acc, pyatspi.STATE_ENABLED):
                flags.append('disabled')
            lines.append('\t'.join([ROLE_MAP.get(role, role.replace(' ', '')), text, val, str(x), str(y), str(w), str(h), ','.join(flags)]))
    try:
        child_count = acc.childCount
    except Exception:
        child_count = 0
    for i in range(child_count):
        if len(lines) >= max_controls:
            break
        try:
            child = acc.getChildAtIndex(i)
        except Exception:
            continue
        if child is not None:
            walk(child, depth + 1)

walk(root, 0)
print('\n'.join(lines))
`

var xdotoolKeys = map[string]string{
	"enter": "Return", "tab": "Tab", "esc": "Escape", "space": "space",
	"backspace": "BackSpace", "delete": "Delete", "insert": "Insert",
	"home": "Home", "end": "End", "pageup": "Page_Up", "pagedown": "Page_Down",
	"up": "Up", "down": "Down", "left": "Left", "right": "Right",
	"f1": "F1", "f2": "F2", "f3": "F3", "f4": "F4", "f5": "F5", "f6": "F6",
	"f7": "F7", "f8": "F8", "f9": "F9", "f10": "F10", "f11": "F11", "f12": "F12",
	"f13": "F13", "f14": "F14", "f15": "F15", "f16": "F16", "f17": "F17",
	"f18": "F18", "f19": "F19", "f20": "F20", "f21": "F21", "f22": "F22",
	"f23": "F23", "f24": "F24",
}

func xdotoolButton(button string) (string, error) {
	switch button {
	case "left":
		return "1", nil
	case "middle":
		return "2", nil
	case "right":
		return "3", nil
	default:
		return "", fmt.Errorf("不支持的鼠标按键 %q", button)
	}
}

func runLinuxCmd(ctx context.Context, stdin []byte, name string, args ...string) (string, error) {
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
