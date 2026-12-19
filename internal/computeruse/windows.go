//go:build windows

package computeruse

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

// windowsBackend drives the desktop through a long-lived PowerShell helper
// process. The helper compiles a small P/Invoke shim once at startup and then
// answers one JSON request per stdin line, so repeated actions avoid the
// ~0.5-1s cost of spawning PowerShell and recompiling Add-Type each time.
type windowsBackend struct {
	mu     sync.Mutex
	helper *psHelper
}

func newPlatformBackend() Backend {
	return &windowsBackend{}
}

func (b *windowsBackend) Name() string { return "windows-gdi-helper" }

func (b *windowsBackend) Available() bool {
	_, err := exec.LookPath("powershell.exe")
	return err == nil
}

func (b *windowsBackend) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.helper != nil {
		b.helper.close()
		b.helper = nil
	}
	return nil
}

func (b *windowsBackend) call(ctx context.Context, req map[string]any) (map[string]any, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.helper == nil {
		b.helper = &psHelper{}
	}
	resp, err := b.helper.call(ctx, req)
	if err != nil {
		// The helper may be wedged; drop it so the next call starts cleanly.
		// Never retry the request itself: a failed click must not fire twice.
		b.helper.close()
		b.helper = nil
		return nil, err
	}
	return resp, nil
}

func (b *windowsBackend) ScreenSize(ctx context.Context) (int, int, float64, error) {
	resp, err := b.call(ctx, map[string]any{"op": "size"})
	if err != nil {
		return 0, 0, 0, err
	}
	w, h := jsonInt(resp, "width"), jsonInt(resp, "height")
	if w <= 0 || h <= 0 {
		return 0, 0, 0, fmt.Errorf("无法解析屏幕尺寸: %v", resp)
	}
	return w, h, 1, nil
}

func (b *windowsBackend) Displays(ctx context.Context) ([]Display, error) {
	resp, err := b.call(ctx, map[string]any{"op": "displays"})
	if err != nil {
		return nil, err
	}
	var out []Display
	for _, item := range jsonList(resp, "displays") {
		out = append(out, Display{
			Index:   jsonInt(item, "index"),
			Name:    jsonString(item, "name"),
			Primary: jsonBool(item, "primary"),
			X:       jsonInt(item, "x"),
			Y:       jsonInt(item, "y"),
			Width:   jsonInt(item, "width"),
			Height:  jsonInt(item, "height"),
		})
	}
	return out, nil
}

func (b *windowsBackend) Windows(ctx context.Context) ([]Window, error) {
	resp, err := b.call(ctx, map[string]any{"op": "windows"})
	if err != nil {
		return nil, err
	}
	var out []Window
	for _, item := range jsonList(resp, "windows") {
		out = append(out, Window{
			ID:     jsonString(item, "id"),
			PID:    jsonInt(item, "pid"),
			Title:  jsonString(item, "title"),
			X:      jsonInt(item, "x"),
			Y:      jsonInt(item, "y"),
			Width:  jsonInt(item, "width"),
			Height: jsonInt(item, "height"),
		})
	}
	return out, nil
}

func (b *windowsBackend) FocusWindow(ctx context.Context, id string) error {
	resp, err := b.call(ctx, map[string]any{"op": "focus", "id": id})
	if err != nil {
		return err
	}
	if v, ok := resp["verified"].(bool); ok && !v {
		return fmt.Errorf("failed to confirm foreground focus for window %s (it may be elevated, blocked by OS focus policy, or closed)", id)
	}
	return nil
}

func (b *windowsBackend) Capture(ctx context.Context, path string, region *Rect) error {
	req := map[string]any{"op": "capture", "path": path}
	if region != nil {
		req["x"], req["y"] = region.X, region.Y
		req["width"], req["height"] = region.Width, region.Height
	}
	_, err := b.call(ctx, req)
	return err
}

func (b *windowsBackend) Move(ctx context.Context, x, y int) error {
	_, err := b.call(ctx, map[string]any{"op": "move", "x": x, "y": y})
	return err
}

func (b *windowsBackend) Click(ctx context.Context, x, y int, button string, count int) error {
	_, err := b.call(ctx, map[string]any{"op": "click", "x": x, "y": y, "button": button, "count": count})
	return err
}

func (b *windowsBackend) Drag(ctx context.Context, fromX, fromY, toX, toY int, button string) error {
	_, err := b.call(ctx, map[string]any{"op": "drag", "fx": fromX, "fy": fromY, "tx": toX, "ty": toY, "button": button})
	return err
}

func (b *windowsBackend) Type(ctx context.Context, text string) error {
	_, err := b.call(ctx, map[string]any{"op": "type", "text": text})
	return err
}

func (b *windowsBackend) Key(ctx context.Context, combo KeyCombo) error {
	send, err := windowsSendKeys(combo)
	if err != nil {
		return err
	}
	_, err = b.call(ctx, map[string]any{"op": "key", "send": send})
	return err
}

func (b *windowsBackend) Scroll(ctx context.Context, x, y, dx, dy int) error {
	req := map[string]any{"op": "scroll", "dx": dx, "dy": dy, "px": x, "py": y}
	_, err := b.call(ctx, req)
	return err
}

func (b *windowsBackend) UITree(ctx context.Context, maxControls int) ([]Control, error) {
	if maxControls <= 0 {
		maxControls = DefaultUITreeMaxControls
	}
	if maxControls > MaxUITreeMaxControls {
		maxControls = MaxUITreeMaxControls
	}
	resp, err := b.call(ctx, map[string]any{"op": "ui_tree", "max": maxControls})
	if err != nil {
		return nil, err
	}
	return parseUITreeRows(jsonString(resp, "lines"), maxControls), nil
}

// ---- long-lived PowerShell helper ----

type psHelper struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	reader *bufio.Reader
	script string
	stderr *bytes.Buffer
}

func (h *psHelper) ensureStarted() error {
	if h.cmd != nil {
		return nil
	}
	f, err := os.CreateTemp("", "forge-ps-*.ps1")
	if err != nil {
		return fmt.Errorf("创建 PowerShell helper 脚本失败：%w", err)
	}
	h.script = f.Name()
	if _, err := f.WriteString(winHelperScript); err != nil {
		_ = f.Close()
		_ = os.Remove(h.script)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(h.script)
		return err
	}
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-STA", "-File", h.script)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = os.Remove(h.script)
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = os.Remove(h.script)
		return err
	}
	h.stderr = &bytes.Buffer{}
	cmd.Stderr = h.stderr
	if err := cmd.Start(); err != nil {
		_ = os.Remove(h.script)
		return fmt.Errorf("启动 PowerShell helper 失败：%w", err)
	}
	h.cmd = cmd
	h.stdin = stdin
	h.reader = bufio.NewReaderSize(stdout, 64*1024)
	return nil
}

func (h *psHelper) call(ctx context.Context, req map[string]any) (map[string]any, error) {
	if err := h.ensureStarted(); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	if _, err := h.stdin.Write(append(raw, '\n')); err != nil {
		return nil, fmt.Errorf("写入 PowerShell helper 失败：%w", err)
	}
	type readResult struct {
		line string
		err  error
	}
	ch := make(chan readResult, 1)
	go func() {
		line, rerr := h.reader.ReadString('\n')
		ch <- readResult{line: line, err: rerr}
	}()
	select {
	case <-ctx.Done():
		h.close()
		return nil, ctx.Err()
	case r := <-ch:
		if r.err != nil {
			msg := strings.TrimSpace(h.stderr.String())
			if msg == "" {
				msg = r.err.Error()
			}
			return nil, fmt.Errorf("PowerShell helper 退出：%s", msg)
		}
		var resp map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(r.line)), &resp); err != nil {
			return nil, fmt.Errorf("PowerShell helper 响应无法解析：%q", strings.TrimSpace(r.line))
		}
		if ok, _ := resp["ok"].(bool); !ok {
			msg := jsonString(resp, "error")
			if msg == "" {
				msg = "unknown error"
			}
			return nil, fmt.Errorf("PowerShell helper: %s", msg)
		}
		return resp, nil
	}
}

func (h *psHelper) close() {
	if h.stdin != nil {
		_ = h.stdin.Close()
	}
	if h.cmd != nil && h.cmd.Process != nil {
		_ = h.cmd.Process.Kill()
		_, _ = h.cmd.Process.Wait()
	}
	if h.script != "" {
		_ = os.Remove(h.script)
	}
	h.cmd = nil
	h.stdin = nil
	h.reader = nil
	h.script = ""
}

func jsonInt(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		n, _ := strconv.Atoi(v)
		return n
	}
	return 0
}

func jsonString(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func jsonBool(m map[string]any, key string) bool {
	b, _ := m[key].(bool)
	return b
}

func jsonList(m map[string]any, key string) []map[string]any {
	raw, _ := m[key].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if obj, ok := item.(map[string]any); ok {
			out = append(out, obj)
		}
	}
	return out
}

func windowsSendKeys(combo KeyCombo) (string, error) {
	var b strings.Builder
	for _, mod := range combo.Mods {
		switch mod {
		case "ctrl":
			b.WriteByte('^')
		case "alt":
			b.WriteByte('%')
		case "shift":
			b.WriteByte('+')
		case "meta":
			return "", fmt.Errorf("Windows SendKeys 不支持 Win/Meta 键，请改用其他快捷键")
		}
	}
	named := map[string]string{
		"enter": "{ENTER}", "tab": "{TAB}", "esc": "{ESC}", "space": " ",
		"backspace": "{BACKSPACE}", "delete": "{DELETE}", "insert": "{INSERT}",
		"home": "{HOME}", "end": "{END}", "pageup": "{PGUP}", "pagedown": "{PGDN}",
		"up": "{UP}", "down": "{DOWN}", "left": "{LEFT}", "right": "{RIGHT}",
		"f1": "{F1}", "f2": "{F2}", "f3": "{F3}", "f4": "{F4}", "f5": "{F5}",
		"f6": "{F6}", "f7": "{F7}", "f8": "{F8}", "f9": "{F9}", "f10": "{F10}",
		"f11": "{F11}", "f12": "{F12}", "f13": "{F13}", "f14": "{F14}", "f15": "{F15}",
		"f16": "{F16}", "f17": "{F17}", "f18": "{F18}", "f19": "{F19}", "f20": "{F20}",
		"f21": "{F21}", "f22": "{F22}", "f23": "{F23}", "f24": "{F24}",
	}
	if v, ok := named[combo.Key]; ok {
		b.WriteString(v)
		return b.String(), nil
	}
	if len([]rune(combo.Key)) == 1 {
		if strings.ContainsAny(combo.Key, "+^%~()[]{}") {
			return "", fmt.Errorf("SendKeys 无法直接发送字符 %q，请改用 computer_type", combo.Key)
		}
		b.WriteString(combo.Key)
		return b.String(), nil
	}
	return "", fmt.Errorf("不支持的按键 %q", combo.Key)
}

const winHelperScript = `$ErrorActionPreference = 'Stop'
try { [Console]::InputEncoding = New-Object System.Text.UTF8Encoding $false } catch {}
try { [Console]::OutputEncoding = New-Object System.Text.UTF8Encoding $false } catch {}
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
Add-Type -TypeDefinition @'
using System;
using System.Text;
using System.Collections.Generic;
using System.Runtime.InteropServices;

public static class Desktop {
    [DllImport("user32.dll")] public static extern bool SetProcessDpiAwarenessContext(IntPtr value);
    [DllImport("user32.dll")] public static extern bool SetProcessDPIAware();
    [DllImport("user32.dll")] public static extern bool SetCursorPos(int x, int y);
    // dx/dy/d are declared int so negative wheel deltas (scroll down/left)
    // marshal as the correct two's-complement DWORD bit pattern.
    [DllImport("user32.dll")] public static extern void mouse_event(uint f, int dx, int dy, int d, IntPtr e);
    [DllImport("user32.dll")] public static extern bool ShowWindow(IntPtr h, int c);
    [DllImport("user32.dll")] public static extern bool BringWindowToTop(IntPtr h);
    [DllImport("user32.dll")] public static extern bool IsWindow(IntPtr h);
    [DllImport("user32.dll")] public static extern bool SetForegroundWindow(IntPtr h);
    [DllImport("user32.dll")] public static extern bool IsWindowVisible(IntPtr h);
    [DllImport("user32.dll")] public static extern IntPtr GetForegroundWindow();
    [DllImport("user32.dll")] public static extern int GetWindowTextLength(IntPtr h);
    [DllImport("user32.dll")] public static extern int GetWindowText(IntPtr h, StringBuilder s, int n);
    [DllImport("user32.dll")] public static extern bool GetWindowRect(IntPtr h, out RECT r);
    [DllImport("user32.dll")] public static extern uint GetWindowThreadProcessId(IntPtr h, out uint pid);
    [DllImport("user32.dll")] public static extern bool EnumWindows(EnumProc cb, IntPtr l);
    public delegate bool EnumProc(IntPtr h, IntPtr l);

    [StructLayout(LayoutKind.Sequential)] public struct RECT {
        public int Left, Top, Right, Bottom;
    }

    public static string[] ListWindows() {
        var list = new List<string>();
        EnumWindows(delegate(IntPtr h, IntPtr l) {
            if (!IsWindowVisible(h)) return true;
            int len = GetWindowTextLength(h);
            if (len <= 0) return true;
            var sb = new StringBuilder(len + 1);
            GetWindowText(h, sb, sb.Capacity);
            RECT r;
            if (!GetWindowRect(h, out r)) return true;
            uint pid;
            GetWindowThreadProcessId(h, out pid);
            int w = r.Right - r.Left;
            int ht = r.Bottom - r.Top;
            if (w <= 0 || ht <= 0) return true;
            list.Add(h.ToInt64().ToString() + "\t" + pid.ToString() + "\t" + r.Left + "\t" + r.Top + "\t" + w + "\t" + ht + "\t" + sb.ToString());
            return true;
        }, IntPtr.Zero);
        return list.ToArray();
    }
}
'@
try {
    if (-not [Desktop]::SetProcessDpiAwarenessContext([IntPtr](-4))) {
        [Desktop]::SetProcessDPIAware() | Out-Null
    }
} catch {
    [Desktop]::SetProcessDPIAware() | Out-Null
}

function Send-Result($obj) {
    Write-Output ($obj | ConvertTo-Json -Compress -Depth 6)
}

while ($true) {
    $line = [Console]::In.ReadLine()
    if ($null -eq $line) { break }
    try {
        $r = $line | ConvertFrom-Json
        switch ($r.op) {
            'size' {
                $b = [System.Windows.Forms.Screen]::PrimaryScreen.Bounds
                Send-Result @{ ok = $true; width = $b.Width; height = $b.Height }
            }
            'displays' {
                $arr = @()
                $i = 0
                foreach ($sc in [System.Windows.Forms.Screen]::AllScreens) {
                    $arr += @{ index = $i; name = $sc.DeviceName; primary = [bool]$sc.Primary; x = $sc.Bounds.X; y = $sc.Bounds.Y; width = $sc.Bounds.Width; height = $sc.Bounds.Height }
                    $i++
                }
                Send-Result @{ ok = $true; displays = $arr }
            }
            'windows' {
                $arr = @()
                foreach ($s in [Desktop]::ListWindows()) {
                    $p = $s.Split([char]9)
                    if ($p.Length -lt 7) { continue }
                    $arr += @{ id = $p[0]; pid = [int]$p[1]; x = [int]$p[2]; y = [int]$p[3]; width = [int]$p[4]; height = [int]$p[5]; title = $p[6] }
                }
                Send-Result @{ ok = $true; windows = $arr }
            }
            'focus' {
                $h = [IntPtr]([long]$r.id)
                if (-not [Desktop]::IsWindow($h)) {
                    Send-Result @{ ok = $false; error = "window handle is no longer valid: $($r.id)" }
                    continue
                }
                $focused = $false
                $verified = $false
                for ($attempt = 0; $attempt -lt 3; $attempt++) {
                    [void][Desktop]::ShowWindow($h, 9)
                    [void][Desktop]::BringWindowToTop($h)
                    $focused = [Desktop]::SetForegroundWindow($h)
                    Start-Sleep -Milliseconds 80
                    if ([Desktop]::GetForegroundWindow() -eq $h) {
                        $verified = $true
                        break
                    }
                }
                Send-Result @{ ok = $true; focused = [bool]$focused; verified = [bool]$verified }
            }
            'capture' {
                $left = 0; $top = 0; $w = 0; $h = 0
                if ($null -ne $r.x) { $left = [int]$r.x; $top = [int]$r.y; $w = [int]$r.width; $h = [int]$r.height }
                if ($w -le 0 -or $h -le 0) {
                    $b = [System.Windows.Forms.Screen]::PrimaryScreen.Bounds
                    $left = $b.X; $top = $b.Y; $w = $b.Width; $h = $b.Height
                }
                $bmp = New-Object System.Drawing.Bitmap($w, $h)
                $g = [System.Drawing.Graphics]::FromImage($bmp)
                $g.CopyFromScreen($left, $top, 0, 0, (New-Object System.Drawing.Size($w, $h)))
                $bmp.Save([string]$r.path, [System.Drawing.Imaging.ImageFormat]::Png)
                $g.Dispose(); $bmp.Dispose()
                Send-Result @{ ok = $true; width = $w; height = $h }
            }
            'move' {
                [Desktop]::SetCursorPos([int]$r.x, [int]$r.y) | Out-Null
                Send-Result @{ ok = $true }
            }
            'click' {
                [Desktop]::SetCursorPos([int]$r.x, [int]$r.y) | Out-Null
                Start-Sleep -Milliseconds 30
                $down = 0x0002; $up = 0x0004
                if ($r.button -eq 'right') { $down = 0x0008; $up = 0x0010 }
                if ($r.button -eq 'middle') { $down = 0x0020; $up = 0x0040 }
                for ($i = 0; $i -lt [int]$r.count; $i++) {
                    [Desktop]::mouse_event($down, 0, 0, 0, [IntPtr]::Zero)
                    [Desktop]::mouse_event($up, 0, 0, 0, [IntPtr]::Zero)
                    Start-Sleep -Milliseconds 60
                }
                Send-Result @{ ok = $true }
            }
            'drag' {
                [Desktop]::SetCursorPos([int]$r.fx, [int]$r.fy) | Out-Null
                Start-Sleep -Milliseconds 30
                $down = 0x0002; $up = 0x0004
                if ($r.button -eq 'right') { $down = 0x0008; $up = 0x0010 }
                if ($r.button -eq 'middle') { $down = 0x0020; $up = 0x0040 }
                [Desktop]::mouse_event($down, 0, 0, 0, [IntPtr]::Zero)
                for ($i = 1; $i -le 12; $i++) {
                    $x = [int]([int]$r.fx + ([int]$r.tx - [int]$r.fx) * $i / 12)
                    $y = [int]([int]$r.fy + ([int]$r.ty - [int]$r.fy) * $i / 12)
                    [Desktop]::SetCursorPos($x, $y) | Out-Null
                    Start-Sleep -Milliseconds 20
                }
                [Desktop]::mouse_event($up, 0, 0, 0, [IntPtr]::Zero)
                Send-Result @{ ok = $true }
            }
            'scroll' {
                # -1073741824 is computeruse.NoCoord: omit the pointer move.
                if ([int]$r.px -ne -1073741824 -and [int]$r.py -ne -1073741824) {
                    [Desktop]::SetCursorPos([int]$r.px, [int]$r.py) | Out-Null
                    Start-Sleep -Milliseconds 30
                }
                if ([int]$r.dy -ne 0) { [Desktop]::mouse_event(0x0800, 0, 0, (120 * [int]$r.dy), [IntPtr]::Zero) }
                if ([int]$r.dx -ne 0) { [Desktop]::mouse_event(0x01000, 0, 0, (120 * [int]$r.dx), [IntPtr]::Zero) }
                Send-Result @{ ok = $true }
            }
            'type' {
                $prev = $null
                try { $prev = Get-Clipboard -Raw -ErrorAction Stop } catch {}
                Set-Clipboard -Value ([string]$r.text)
                Start-Sleep -Milliseconds 40
                [System.Windows.Forms.SendKeys]::SendWait('^v')
                Start-Sleep -Milliseconds 220
                try { if ($null -ne $prev) { Set-Clipboard -Value $prev } } catch {}
                Send-Result @{ ok = $true }
            }
            'key' {
                [System.Windows.Forms.SendKeys]::SendWait([string]$r.send)
                Send-Result @{ ok = $true }
            }
            'ui_tree' {
                $lines = New-Object System.Collections.Generic.List[string]
                $max = 120
                if ($null -ne $r.max -and [int]$r.max -gt 0) { $max = [int]$r.max }
                if ($max -gt 400) { $max = 400 }
                $tab = [string][char]9
                $cleanField = {
                    param($s)
                    if ($null -eq $s) { return '' }
                    return (([string]$s) -replace '[\t\r\n]+', ' ').Trim()
                }
                $failed = $null
                try {
                    Add-Type -AssemblyName UIAutomationClient
                    Add-Type -AssemblyName UIAutomationTypes
                    $hwnd = [Desktop]::GetForegroundWindow()
                    if ($hwnd -eq [IntPtr]::Zero) { throw 'no foreground window' }
                    $root = [System.Windows.Automation.AutomationElement]::FromHandle($hwnd)
                    if ($null -eq $root) { throw 'cannot read foreground window UIAutomation root' }
                    $interactive = @('Button','Edit','ComboBox','CheckBox','RadioButton','Hyperlink','ListItem','MenuItem','TabItem','Slider','Spinner','TreeItem','SplitButton','DataItem','Menu','List','Tree','Tab','MenuBar')
                    $all = $root.FindAll([System.Windows.Automation.TreeScope]::Descendants, [System.Windows.Automation.Condition]::TrueCondition)
                    $scanned = 0
                    foreach ($el in $all) {
                        if ($lines.Count -ge $max -or $scanned -ge 3000) { break }
                        $scanned++
                        try {
                            $cur = $el.Current
                            $ct = $cur.ControlType.ProgrammaticName
                            if ($null -eq $ct) { continue }
                            $typeName = $ct -replace '^ControlType\.', ''
                            $role = $typeName.ToLower()
                            $focused = [bool]$cur.HasKeyboardFocus
                            if (-not $focused -and -not ($interactive -contains $typeName)) { continue }
                            if ([bool]$cur.IsOffscreen -and -not $focused) { continue }
                            $rect = $cur.BoundingRectangle
                            $w = [int]$rect.Width
                            $h = [int]$rect.Height
                            if ($w -le 0 -or $h -le 0) { continue }
                            $text = & $cleanField $cur.Name
                            $val = ''
                            try {
                                if ([bool]$cur.IsPassword) {
                                    $val = '[REDACTED]'
                                } else {
                                    $vp = $null
                                    if ($el.TryGetCurrentPattern([System.Windows.Automation.ValuePattern]::Pattern, [ref]$vp)) {
                                        $val = & $cleanField $vp.Current.Value
                                    }
                                }
                            } catch {}
                            $flags = @()
                            if ($focused) { $flags += 'focused' }
                            if (-not [bool]$cur.IsEnabled) { $flags += 'disabled' }
                            $row = @($role, $text, $val, [string]([int]$rect.X), [string]([int]$rect.Y), [string]$w, [string]$h, ($flags -join ','))
                            $lines.Add(($row -join $tab))
                        } catch {}
                    }
                } catch {
                    $failed = $_.Exception.Message
                }
                if ($null -ne $failed) {
                    Send-Result @{ ok = $false; error = $failed }
                } else {
                    Send-Result @{ ok = $true; lines = [string]::Join([string][char]10, $lines) }
                }
            }
            default {
                Send-Result @{ ok = $false; error = "unknown op: $($r.op)" }
            }
        }
    } catch {
        Send-Result @{ ok = $false; error = $_.Exception.Message }
    }
}
`
