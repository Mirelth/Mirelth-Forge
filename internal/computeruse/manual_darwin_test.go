//go:build manual && darwin

package computeruse

import (
	"context"
	"image/png"
	"os"
	"testing"
)

// TestManualDarwinEnvironment verifies the macOS backend where the environment
// allows it. Hosted CI runners normally have no GUI session and no TCC grants,
// so missing screen-recording/accessibility permissions are reported as skips
// rather than failures; run this on a real Mac for full coverage.
func TestManualDarwinEnvironment(t *testing.T) {
	sess := New(t.TempDir())
	defer sess.Close()
	if !sess.Available() {
		t.Skip("未找到 screencapture/osascript/cliclick")
	}

	ctx := context.Background()
	w, h, scale, err := sess.ScreenInfo(ctx)
	if err != nil {
		t.Skipf("无图形会话或 osascript 不可用（CI 上属预期）: %v", err)
	}
	t.Logf("screen=%dx%d scale=%.2f backend=%s", w, h, scale, sess.BackendName())
	if w <= 0 || h <= 0 {
		t.Skipf("屏幕尺寸无效: %dx%d", w, h)
	}

	if displays, err := sess.Displays(ctx); err != nil {
		t.Logf("Displays 不可用: %v", err)
	} else {
		t.Logf("displays=%+v", displays)
	}
	if windows, err := sess.Windows(ctx); err != nil {
		t.Logf("Windows 不可用（通常缺少辅助功能权限）: %v", err)
	} else {
		t.Logf("visible windows=%d", len(windows))
	}

	shot, err := sess.Screenshot(ctx, nil)
	if err != nil {
		t.Skipf("截屏不可用（CI 上通常缺少屏幕录制权限，本机运行请在系统设置中授权）: %v", err)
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
	if cfg.Width != w || cfg.Height != h {
		t.Fatalf("截图 %dx%d 与屏幕 %dx%d 不一致", cfg.Width, cfg.Height, w, h)
	}
	t.Log("macOS 后端冒烟验证通过：screen → displays → windows → screenshot")
}
