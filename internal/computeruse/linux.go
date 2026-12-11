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
	input := ""
	if _, err := exec.LookPath("xdotool"); err == nil {
		input = "xdotool"
	}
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
	if b.input != "xdotool" {
		return errors.New("未找到 xdotool，请安装（Debian/Ubuntu: apt install xdotool；Arch: pacman -S xdotool）")
	}
	return nil
}

func (b *linuxBackend) Move(ctx context.Context, x, y int) error {
	if err := b.requireInput(); err != nil {
		return err
	}
	_, err := runLinuxCmd(ctx, nil, "xdotool", "mousemove", strconv.Itoa(x), strconv.Itoa(y))
	return err
}

func (b *linuxBackend) Click(ctx context.Context, x, y int, button string, count int) error {
	if err := b.requireInput(); err != nil {
		return err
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
	if err := b.requireInput(); err != nil {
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
	_, err := runLinuxCmd(ctx, nil, "xdotool", "type", "--clearmodifiers", "--delay", "12", "--", text)
	return err
}

func (b *linuxBackend) Key(ctx context.Context, combo KeyCombo) error {
	if err := b.requireInput(); err != nil {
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
	if err := b.requireInput(); err != nil {
		return err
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
