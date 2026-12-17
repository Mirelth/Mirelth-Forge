//go:build manual && windows

package computeruse

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestManualWindowsInputRoundTrip drives a throwaway WinForms window through
// the real backend: move, click, Unicode type, shortcut key, then click Done.
// It verifies the full PowerShell helper + user32 input path on a real desktop.
//
// Run with: go test -tags manual -run TestManualWindowsInputRoundTrip -v ./internal/computeruse
func TestManualWindowsInputRoundTrip(t *testing.T) {
	dir := t.TempDir()
	script := strings.ReplaceAll(winHarnessScript, "__DIR__", psQuote(dir))
	scriptPath := filepath.Join(dir, "harness.ps1")
	if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-STA", "-File", scriptPath)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动 WinForms 测试窗口失败: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()

	readyPath := filepath.Join(dir, "ready.json")
	waitForFile(t, readyPath, 15*time.Second)
	raw, err := os.ReadFile(readyPath)
	if err != nil {
		t.Fatal(err)
	}
	var coords struct {
		TextX   int `json:"textX"`
		TextY   int `json:"textY"`
		ButtonX int `json:"buttonX"`
		ButtonY int `json:"buttonY"`
	}
	if err := json.Unmarshal(raw, &coords); err != nil {
		t.Fatalf("解析 ready.json 失败: %v (%s)", err, raw)
	}

	sess := New(dir)
	defer sess.Close()
	w, h, scale, err := sess.ScreenInfo(context.Background())
	if err != nil {
		t.Fatalf("ScreenInfo: %v", err)
	}
	t.Logf("screen=%dx%d scale=%.2f text=(%d,%d) button=(%d,%d)", w, h, scale, coords.TextX, coords.TextY, coords.ButtonX, coords.ButtonY)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := sess.Move(ctx, coords.TextX, coords.TextY); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if err := sess.Click(ctx, coords.TextX, coords.TextY, "left", 1); err != nil {
		t.Fatalf("Click textbox: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if err := sess.Type(ctx, "Forge 你好 123"); err != nil {
		t.Fatalf("Type: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	// Combo delivery is exercised by Type itself (Ctrl+V paste). Named keys are
	// exercised here: Home moves the caret to 0, so the next paste must prepend.
	// (WinForms TextBox ignores synthetic Ctrl+A because SelectAll is an
	// application-level shortcut rather than a native edit-control one.)
	if err := sess.Key(ctx, "home"); err != nil {
		t.Fatalf("Key home: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if err := sess.Type(ctx, ">>"); err != nil {
		t.Fatalf("Type prefix: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	if err := sess.Key(ctx, "end"); err != nil {
		t.Fatalf("Key end: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if err := sess.Key(ctx, "backspace"); err != nil {
		t.Fatalf("Key backspace: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	// Exercise both scroll branches: omit the pointer coordinates, then move to
	// a (possibly negative-capable) absolute position first.
	if err := sess.Scroll(ctx, NoCoord, NoCoord, 0, 1); err != nil {
		t.Fatalf("Scroll (no coords): %v", err)
	}
	if err := sess.Scroll(ctx, coords.TextX, coords.TextY, 0, -1); err != nil {
		t.Fatalf("Scroll (with coords): %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if err := sess.Click(ctx, coords.ButtonX, coords.ButtonY, "left", 1); err != nil {
		t.Fatalf("Click Done: %v", err)
	}

	resultPath := filepath.Join(dir, "result.txt")
	waitForFile(t, resultPath, 10*time.Second)
	result, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.TrimSpace(string(result))
	want := ">>Forge 你好 12"
	if got != want {
		t.Fatalf("文本框内容 = %q, 期望 %q（说明输入/按键/点击链路有误）", got, want)
	}
	t.Log("Windows 真机输入回环验证通过：move → click → type(Unicode) → key(home/end/backspace) → type → click")
}

// TestManualWindowsActionLatency measures steady-state latency of the persistent
// PowerShell helper (no per-call process spawn). Run with:
//
//	go test -tags manual -run TestManualWindowsActionLatency -v ./internal/computeruse
func TestManualWindowsActionLatency(t *testing.T) {
	sess := New(t.TempDir())
	defer sess.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Warm up: first call pays for helper start + Add-Type compilation.
	if err := sess.Move(ctx, 100, 100); err != nil {
		t.Fatalf("warmup Move: %v", err)
	}

	const n = 30
	start := time.Now()
	for i := 0; i < n; i++ {
		if err := sess.Move(ctx, 100+i, 100+i); err != nil {
			t.Fatalf("Move %d: %v", i, err)
		}
	}
	avg := time.Since(start) / n
	t.Logf("常驻 helper 单次 Move 平均延迟 = %v (%d 次)", avg, n)
	if avg > 150*time.Millisecond {
		t.Fatalf("平均延迟 %v 超过 150ms，常驻 helper 可能退化为每次拉起进程", avg)
	}
}

// psQuote escapes a value for a single-quoted PowerShell string.
func psQuote(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}

func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("等待文件超时：%s", path)
}

const winHarnessScript = `$ErrorActionPreference='Stop'
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
Add-Type -MemberDefinition '[DllImport("user32.dll")] public static extern bool SetProcessDPIAware();' -Name Dpi -Namespace Forge
[Forge.Dpi]::SetProcessDPIAware() | Out-Null

$dir = '__DIR__'
$form = New-Object System.Windows.Forms.Form
$form.Text = 'Forge Computer Use Test'
$form.StartPosition = 'Manual'
$form.Location = New-Object System.Drawing.Point(300, 300)
$form.Size = New-Object System.Drawing.Size(440, 190)
$form.TopMost = $true

$text = New-Object System.Windows.Forms.TextBox
$text.Location = New-Object System.Drawing.Point(20, 20)
$text.Width = 380

$btn = New-Object System.Windows.Forms.Button
$btn.Text = 'Done'
$btn.Location = New-Object System.Drawing.Point(20, 70)
$btn.Size = New-Object System.Drawing.Size(110, 34)
$btn.Add_Click({
    [System.IO.File]::WriteAllText((Join-Path $dir 'result.txt'), $text.Text)
    $form.Close()
})

$form.Controls.Add($text)
$form.Controls.Add($btn)
$form.Add_Shown({
    $form.Activate()
    $text.Focus()
    Start-Sleep -Milliseconds 250
    $tp = $text.PointToScreen((New-Object System.Drawing.Point(0, 0)))
    $bp = $btn.PointToScreen((New-Object System.Drawing.Point(0, 0)))
    $tx = $tp.X + [int]($text.Width / 2)
    $ty = $tp.Y + [int]($text.Height / 2)
    $bx = $bp.X + [int]($btn.Width / 2)
    $by = $bp.Y + [int]($btn.Height / 2)
    $json = '{"textX":' + $tx + ',"textY":' + $ty + ',"buttonX":' + $bx + ',"buttonY":' + $by + '}'
    [System.IO.File]::WriteAllText((Join-Path $dir 'ready.json'), $json)
})

[System.Windows.Forms.Application]::Run($form)
`

// TestManualWindowsUITree exercises the real PowerShell UIAutomation ui_tree
// op against the current foreground window.
//
// Run with: go test -tags manual -run TestManualWindowsUITree -v ./internal/computeruse
func TestManualWindowsUITree(t *testing.T) {
	sess := New(t.TempDir())
	defer sess.Close()
	if !sess.Available() {
		t.Skip("PowerShell backend unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	controls, err := sess.UITree(ctx, 20)
	if err != nil {
		t.Fatalf("UITree: %v", err)
	}
	t.Logf("backend=%s controls=%d", sess.BackendName(), len(controls))
	for i, c := range controls {
		if i >= 5 {
			break
		}
		t.Logf("#%d role=%s text=%q value=%q center=(%d,%d) size=%dx%d focused=%v disabled=%v",
			i+1, c.Role, c.Text, c.Value, c.X, c.Y, c.Width, c.Height, c.Focused, c.Disabled)
	}
	if len(controls) == 0 {
		t.Log("no interactive controls in the current foreground window")
	}
	for _, c := range controls {
		if c.Role == "" || c.Width <= 0 || c.Height <= 0 {
			t.Fatalf("invalid control: %+v", c)
		}
	}
}
