//go:build manual

package computeruse

import (
	"context"
	"testing"
)

func TestManualRealCapture(t *testing.T) {
	s := New(t.TempDir())
	if !s.Available() {
		t.Skip("当前平台没有可用的桌面后端")
	}
	w, h, scale, err := s.ScreenInfo(context.Background())
	if err != nil {
		t.Fatalf("ScreenInfo: %v", err)
	}
	t.Logf("screen=%dx%d scale=%.2f backend=%s", w, h, scale, s.BackendName())
	shot, err := s.Screenshot(context.Background(), nil)
	if err != nil {
		t.Fatalf("Screenshot: %v", err)
	}
	t.Logf("shot=%s dims=%dx%d bytes=%d", shot.Path, shot.Width, shot.Height, shot.Bytes)
	if shot.Width != w || shot.Height != h {
		t.Fatalf("截图尺寸 %dx%d 与屏幕 %dx%d 不一致", shot.Width, shot.Height, w, h)
	}
	if shot.Bytes == 0 {
		t.Fatal("截图文件为空")
	}
}
