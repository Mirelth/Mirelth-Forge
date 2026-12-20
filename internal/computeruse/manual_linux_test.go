//go:build manual && linux

package computeruse

import (
	"context"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestManualLinuxInputRoundTrip drives a real X session (Xvfb is fine):
// pointer move, xterm window discovery, focus, type, Enter, then screenshot.
//
//	Xvfb :99 -screen 0 1280x800x24 -noreset &
//	DISPLAY=:99 go test -tags manual -run TestManualLinuxInputRoundTrip -v ./internal/computeruse
//
// CI installs xdotool, xterm, x11-utils and imagemagick and runs it under xvfb-run.
func TestManualLinuxInputRoundTrip(t *testing.T) {
	sess := New(t.TempDir())
	defer sess.Close()
	if !sess.Available() {
		t.Skip("当前环境没有可用的桌面后端（缺少 xdotool/截图工具或 DISPLAY）")
	}
	if _, err := exec.LookPath("xdotool"); err != nil {
		t.Skip("缺少 xdotool")
	}
	if _, err := exec.LookPath("xterm"); err != nil {
		t.Skip("缺少 xterm")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// 1) Pointer move must be observable on the X server.
	if err := sess.Move(ctx, 120, 140); err != nil {
		t.Fatalf("Move: %v", err)
	}
	loc, err := exec.Command("xdotool", "getmouselocation", "--shell").Output()
	if err != nil {
		t.Fatalf("getmouselocation: %v", err)
	}
	x, y := -1, -1
	for _, line := range strings.Split(string(loc), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "X="); ok {
			x, _ = strconv.Atoi(v)
		}
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "Y="); ok {
			y, _ = strconv.Atoi(v)
		}
	}
	if x != 120 || y != 140 {
		t.Fatalf("指针位置 = (%d,%d), 期望 (120,140)", x, y)
	}

	// 2) Window discovery + focus + type + Enter, observed through a file write.
	dir := t.TempDir()
	outPath := filepath.Join(dir, "out.txt")
	script := filepath.Join(dir, "read.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nIFS= read -r line\nprintf '%s' \"$line\" > \"$1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	term := exec.Command("xterm", "-T", "forge-linux-test", "-e", script, outPath)
	term.Stdout = nil
	term.Stderr = os.Stderr
	if err := term.Start(); err != nil {
		t.Fatalf("启动 xterm 失败: %v", err)
	}
	defer func() {
		_ = term.Process.Kill()
		_, _ = term.Process.Wait()
	}()

	var win Window
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && win.ID == "" {
		windows, err := sess.Windows(ctx)
		if err != nil {
			t.Fatalf("Windows: %v", err)
		}
		for _, w := range windows {
			if strings.Contains(w.Title, "forge-linux-test") {
				win = w
				break
			}
		}
		if win.ID == "" {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if win.ID == "" {
		t.Fatal("超时：未发现 forge-linux-test 窗口")
	}
	t.Logf("window id=%s title=%q bounds=%d,%d %dx%d pid=%d", win.ID, win.Title, win.X, win.Y, win.Width, win.Height, win.PID)
	if err := sess.FocusWindow(ctx, win.ID); err != nil {
		t.Fatalf("FocusWindow: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if err := sess.Type(ctx, "hello-forge"); err != nil {
		t.Fatalf("Type: %v", err)
	}
	time.Sleep(250 * time.Millisecond)
	if err := sess.Key(ctx, "enter"); err != nil {
		t.Fatalf("Key enter: %v", err)
	}

	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(outPath); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("xterm 未写入结果文件: %v", err)
	}
	if string(got) != "hello-forge" {
		t.Fatalf("xterm 收到 %q, 期望 \"hello-forge\"", got)
	}

	// 3) Displays and screenshot agree with the X screen.
	displays, err := sess.Displays(ctx)
	if err != nil {
		t.Fatalf("Displays: %v", err)
	}
	if len(displays) == 0 || displays[0].Width <= 0 || displays[0].Height <= 0 {
		t.Fatalf("Displays 结果无效: %+v", displays)
	}
	shot, err := sess.Screenshot(ctx, nil)
	if err != nil {
		t.Fatalf("Screenshot: %v", err)
	}
	f, err := os.Open(shot.Path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := png.DecodeConfig(f)
	_ = f.Close()
	if err != nil {
		t.Fatalf("截图不是有效 PNG: %v", err)
	}
	w, h, _, err := sess.ScreenInfo(ctx)
	if err != nil {
		t.Fatalf("ScreenInfo: %v", err)
	}
	if cfg.Width != w || cfg.Height != h {
		t.Fatalf("截图 %dx%d 与屏幕 %dx%d 不一致", cfg.Width, cfg.Height, w, h)
	}
	t.Log("Linux 真机/Xvfb 输入回环验证通过：move → windows → focus → type → key → screenshot")
}
