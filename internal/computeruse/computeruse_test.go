package computeruse

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeBackend struct {
	available bool
	scale     float64
	width     int
	height    int

	lastMove   [2]int
	lastClick  [3]int // x, y, count
	lastBtn    string
	lastDrag   [4]int
	lastType   string
	lastKey    KeyCombo
	lastScroll [4]int

	uiControls []Control
	uiErr      error
}

func (f *fakeBackend) Name() string    { return "fake" }
func (f *fakeBackend) Available() bool { return f.available }

func (f *fakeBackend) UITree(context.Context, int) ([]Control, error) {
	if f.uiErr != nil {
		return nil, f.uiErr
	}
	return f.uiControls, nil
}

func (f *fakeBackend) ScreenSize(context.Context) (int, int, float64, error) {
	return f.width, f.height, f.scale, nil
}

func (f *fakeBackend) Displays(context.Context) ([]Display, error) {
	return []Display{{Index: 0, Name: "primary", Primary: true, Width: f.width, Height: f.height}}, nil
}

func (f *fakeBackend) Windows(context.Context) ([]Window, error) {
	return []Window{{ID: "1", Title: "Fake Window", X: 10, Y: 20, Width: 100, Height: 50}}, nil
}

func (f *fakeBackend) FocusWindow(context.Context, string) error { return nil }

func (f *fakeBackend) Capture(_ context.Context, path string, _ *Rect) error {
	img := image.NewRGBA(image.Rect(0, 0, 10, 5))
	img.Set(0, 0, color.RGBA{R: 1, G: 2, B: 3, A: 255})
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()
	return png.Encode(out, img)
}

func (f *fakeBackend) Move(_ context.Context, x, y int) error {
	f.lastMove = [2]int{x, y}
	return nil
}

func (f *fakeBackend) Click(_ context.Context, x, y int, button string, count int) error {
	f.lastClick = [3]int{x, y, count}
	f.lastBtn = button
	return nil
}

func (f *fakeBackend) Drag(_ context.Context, fx, fy, tx, ty int, button string) error {
	f.lastDrag = [4]int{fx, fy, tx, ty}
	f.lastBtn = button
	return nil
}

func (f *fakeBackend) Type(_ context.Context, text string) error {
	f.lastType = text
	return nil
}

func (f *fakeBackend) Key(_ context.Context, combo KeyCombo) error {
	f.lastKey = combo
	return nil
}

func (f *fakeBackend) Scroll(_ context.Context, x, y, dx, dy int) error {
	f.lastScroll = [4]int{x, y, dx, dy}
	return nil
}

func TestParseKeyCombo(t *testing.T) {
	cases := []struct {
		raw    string
		mods   []string
		key    string
		hasErr bool
	}{
		{"ctrl+c", []string{"ctrl"}, "c", false},
		{"Ctrl+Shift+T", []string{"ctrl", "shift"}, "t", false},
		{"cmd+space", []string{"meta"}, "space", false},
		{"alt+tab", []string{"alt"}, "tab", false},
		{"enter", nil, "enter", false},
		{"F5", nil, "f5", false},
		{"ctrl++", nil, "", true},
		{"hyper+x", nil, "", true},
		{"ctrl+notakey", nil, "", true},
		{"", nil, "", true},
	}
	for _, tc := range cases {
		combo, err := ParseKeyCombo(tc.raw)
		if tc.hasErr {
			if err == nil {
				t.Errorf("ParseKeyCombo(%q) 预期失败，实际成功: %+v", tc.raw, combo)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseKeyCombo(%q): %v", tc.raw, err)
			continue
		}
		if combo.Key != tc.key || strings.Join(combo.Mods, ",") != strings.Join(tc.mods, ",") {
			t.Errorf("ParseKeyCombo(%q) = %+v, 期望 mods=%v key=%s", tc.raw, combo, tc.mods, tc.key)
		}
	}
}

func TestScreenshotConvertsRegionAndPrunes(t *testing.T) {
	dir := t.TempDir()
	fake := &fakeBackend{available: true, scale: 2, width: 200, height: 100}
	sess := NewWithBackend(dir, fake)
	if !sess.Available() {
		t.Fatal("fake backend 应可用")
	}
	shot, err := sess.Screenshot(context.Background(), &Rect{X: 10, Y: 20, Width: 100, Height: 50})
	if err != nil {
		t.Fatalf("Screenshot: %v", err)
	}
	if shot.Width != 10 || shot.Height != 5 {
		t.Fatalf("截图尺寸 = %dx%d, 期望 10x5", shot.Width, shot.Height)
	}
	if shot.Scale != 2 || shot.OriginX != 10 || shot.OriginY != 20 {
		t.Fatalf("截图元数据异常: %+v", shot)
	}
	if _, err := os.Stat(shot.Path); err != nil {
		t.Fatalf("截图文件不存在: %v", err)
	}

	// Pre-fill the ring beyond the cap, then take one more screenshot.
	for i := 0; i < 60; i++ {
		p := filepath.Join(sess.ScreenshotDir(), fmt.Sprintf("shot-20000101-000000-%04d.png", i))
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sess.Screenshot(context.Background(), nil); err != nil {
		t.Fatalf("Screenshot: %v", err)
	}
	entries, err := os.ReadDir(sess.ScreenshotDir())
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "shot-") && strings.HasSuffix(e.Name(), ".png") {
			count++
		}
	}
	if count > maxScreenshots {
		t.Fatalf("截图数量 = %d, 超过上限 %d", count, maxScreenshots)
	}
}

func TestInputCoordinatesUseScale(t *testing.T) {
	dir := t.TempDir()
	fake := &fakeBackend{available: true, scale: 2, width: 200, height: 100}
	sess := NewWithBackend(dir, fake)
	ctx := context.Background()

	if err := sess.Move(ctx, 100, 50); err != nil {
		t.Fatal(err)
	}
	if fake.lastMove != [2]int{50, 25} {
		t.Fatalf("Move 坐标 = %v, 期望 [50 25]", fake.lastMove)
	}
	if err := sess.Click(ctx, 100, 50, "right", 2); err != nil {
		t.Fatal(err)
	}
	if fake.lastClick != [3]int{50, 25, 2} || fake.lastBtn != "right" {
		t.Fatalf("Click = %v button=%s", fake.lastClick, fake.lastBtn)
	}
	if err := sess.Drag(ctx, 100, 50, 40, 20, "left"); err != nil {
		t.Fatal(err)
	}
	if fake.lastDrag != [4]int{50, 25, 20, 10} {
		t.Fatalf("Drag = %v", fake.lastDrag)
	}
	if err := sess.Type(ctx, "你好，world"); err != nil {
		t.Fatal(err)
	}
	if fake.lastType != "你好，world" {
		t.Fatalf("Type = %q", fake.lastType)
	}
	if err := sess.Key(ctx, "ctrl+shift+t"); err != nil {
		t.Fatal(err)
	}
	if fake.lastKey.String() != "ctrl+shift+t" {
		t.Fatalf("Key = %q", fake.lastKey.String())
	}
	if err := sess.Scroll(ctx, 10, 20, 0, 3); err != nil {
		t.Fatal(err)
	}
	if fake.lastScroll != [4]int{5, 10, 0, 3} {
		t.Fatalf("Scroll = %v", fake.lastScroll)
	}
	// Negative coordinates are valid on multi-monitor setups.
	if err := sess.Click(ctx, -100, 50, "left", 1); err != nil {
		t.Fatalf("负坐标点击应被支持: %v", err)
	}
	if fake.lastClick != [3]int{-50, 25, 1} {
		t.Fatalf("负坐标换算 = %v, 期望 [-50 25 1]", fake.lastClick)
	}
}

func TestTypeRejectsOversizedText(t *testing.T) {
	fake := &fakeBackend{available: true, scale: 1, width: 100, height: 100}
	sess := NewWithBackend(t.TempDir(), fake)
	err := sess.Type(context.Background(), strings.Repeat("a", maxTypedRunes+1))
	if err == nil {
		t.Fatal("超长文本应被拒绝")
	}
	if fake.lastType != "" {
		t.Fatal("超长文本不应传递给后端")
	}
}

func TestUnavailableBackend(t *testing.T) {
	sess := NewWithBackend(t.TempDir(), &fakeBackend{available: false})
	if sess.Available() {
		t.Fatal("不可用后端不应报告可用")
	}
	if _, err := sess.Screenshot(context.Background(), nil); err == nil {
		t.Fatal("不可用后端截图应失败")
	}
	if err := sess.Click(context.Background(), 1, 1, "left", 1); err == nil {
		t.Fatal("不可用后端点击应失败")
	}
}
