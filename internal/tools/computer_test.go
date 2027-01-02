package tools

import (
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/computeruse"
	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

type fakeComputerBackend struct {
	scale      float64
	width      int
	height     int
	clicks     int
	lastClickX int
	lastClickY int
	lastText   string
	lastRegion *computeruse.Rect
	focused    string
	uiControls []computeruse.Control
}

func (f *fakeComputerBackend) Name() string    { return "fake" }
func (f *fakeComputerBackend) Available() bool { return true }

func (f *fakeComputerBackend) UITree(context.Context, int) ([]computeruse.Control, error) {
	if f.uiControls != nil {
		return f.uiControls, nil
	}
	return []computeruse.Control{
		{Role: "button", Text: "Submit", X: 60, Y: 50, Width: 40, Height: 20, Focused: true},
		{Role: "edit", Text: "Search", Value: "hello", X: 120, Y: 40, Width: 80, Height: 24},
		{Role: "button", Text: "Disabled", X: 200, Y: 40, Width: 60, Height: 24, Disabled: true},
	}, nil
}

func (f *fakeComputerBackend) ScreenSize(context.Context) (int, int, float64, error) {
	return f.width, f.height, f.scale, nil
}

func (f *fakeComputerBackend) Displays(context.Context) ([]computeruse.Display, error) {
	return []computeruse.Display{{Index: 0, Name: "primary", Primary: true, Width: f.width, Height: f.height}}, nil
}

func (f *fakeComputerBackend) Windows(context.Context) ([]computeruse.Window, error) {
	return []computeruse.Window{{ID: "win-1", Title: "Fake Window", X: 20, Y: 30, Width: 200, Height: 100}}, nil
}

func (f *fakeComputerBackend) FocusWindow(_ context.Context, id string) error {
	f.focused = id
	return nil
}

func (f *fakeComputerBackend) Capture(_ context.Context, path string, region *computeruse.Rect) error {
	if region != nil {
		cp := *region
		f.lastRegion = &cp
	}
	img := image.NewRGBA(image.Rect(0, 0, 8, 4))
	img.Set(0, 0, color.RGBA{R: 1, A: 255})
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()
	return png.Encode(out, img)
}

func (f *fakeComputerBackend) Move(context.Context, int, int) error { return nil }

func (f *fakeComputerBackend) Click(_ context.Context, x, y int, _ string, _ int) error {
	f.clicks++
	f.lastClickX, f.lastClickY = x, y
	return nil
}

func (f *fakeComputerBackend) Drag(context.Context, int, int, int, int, string) error { return nil }
func (f *fakeComputerBackend) Type(_ context.Context, text string) error {
	f.lastText = text
	return nil
}
func (f *fakeComputerBackend) Key(context.Context, computeruse.KeyCombo) error { return nil }
func (f *fakeComputerBackend) Scroll(context.Context, int, int, int, int) error {
	return nil
}

func newComputerTestGuard(t *testing.T, confirm ConfirmFunc) (*synth.ToolExecutor, *Guard, *fakeComputerBackend, string) {
	t.Helper()
	return newComputerTestGuardWithOverrides(t, confirm, config.Overrides{})
}

func newComputerTestGuardWithOverrides(t *testing.T, confirm ConfirmFunc, ov config.Overrides) (*synth.ToolExecutor, *Guard, *fakeComputerBackend, string) {
	t.Helper()
	reg, guard, fake, home := newComputerTestRegistryWithOverrides(t, confirm, ov)
	return synth.NewToolExecutor(reg), guard, fake, home
}

func newComputerTestRegistryWithOverrides(t *testing.T, confirm ConfirmFunc, ov config.Overrides) (*synth.ToolRegistry, *Guard, *fakeComputerBackend, string) {
	t.Helper()
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	ov.Provider = "demo"
	ov.Cwd = cwd
	ov.DataDir = home
	cfg := config.Load(ov)
	fake := &fakeComputerBackend{scale: 2, width: 200, height: 100}
	sess := computeruse.NewWithBackend(home, fake)
	guard := &Guard{
		Cfg:      &cfg,
		Policy:   security.NewPolicy(cfg.Approval),
		Computer: sess,
		Confirm:  confirm,
	}
	reg, err := RegisterAll(&cfg, guard, nil, nil)
	if err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	return reg, guard, fake, home
}

func TestComputerToolsRegisteredAndConsentOnce(t *testing.T) {
	consentPrompts := 0
	escalations := 0
	var sawConsent bool
	exec, _, fake, _ := newComputerTestGuard(t, func(req ApprovalPrompt) ApprovalChoice {
		if req.ToolName == "computer_use" {
			consentPrompts++
			sawConsent = true
		}
		if strings.Contains(req.Preview, "污点安全升级") {
			escalations++
		}
		return ChoiceYes
	})

	res := mustExec(t, exec, "computer_screenshot", map[string]any{})
	if res.IsError || !strings.Contains(res.Content, "[screenshot]") {
		t.Fatalf("截图工具失败: %+v", res)
	}
	if !sawConsent || consentPrompts != 1 {
		t.Fatalf("首次使用应触发一次授权，consentPrompts=%d sawConsent=%v", consentPrompts, sawConsent)
	}

	// Second screenshot must not prompt again (session consent).
	if r := mustExec(t, exec, "computer_screenshot", map[string]any{}); r.IsError {
		t.Fatalf("第二次截图失败: %+v", r)
	}
	if consentPrompts != 1 {
		t.Fatalf("会话内不应重复授权，consentPrompts=%d", consentPrompts)
	}

	// Screenshot pixels are converted to native units (scale 2). The screenshot
	// tainted the session, so the input action escalates to an explicit approval
	// prompt instead of relying on session consent.
	if r := mustExec(t, exec, "computer_click", map[string]any{"x": 100, "y": 50}); r.IsError {
		t.Fatalf("点击失败: %+v", r)
	}
	if fake.clicks != 1 || fake.lastClickX != 50 || fake.lastClickY != 25 {
		t.Fatalf("点击坐标 = (%d,%d) clicks=%d, 期望 (50,25) 1", fake.lastClickX, fake.lastClickY, fake.clicks)
	}
	if consentPrompts != 1 {
		t.Fatalf("点击不应再次请求会话授权，consentPrompts=%d", consentPrompts)
	}
	if escalations != 1 {
		t.Fatalf("截图污点后的点击应触发一次审批升级，escalations=%d", escalations)
	}
}

func TestComputerToolsDeniedConsentIsSticky(t *testing.T) {
	prompts := 0
	exec, _, fake, _ := newComputerTestGuard(t, func(ApprovalPrompt) ApprovalChoice {
		prompts++
		return ChoiceNo
	})
	res := mustExec(t, exec, "computer_click", map[string]any{"x": 10, "y": 10})
	if !res.IsError || !strings.Contains(res.Content, "未授权") {
		t.Fatalf("拒绝授权后应失败: %+v", res)
	}
	// A retrying agent must not spam the consent dialog.
	if r := mustExec(t, exec, "computer_screenshot", map[string]any{}); !r.IsError {
		t.Fatalf("拒绝后截图也应失败: %+v", r)
	}
	if prompts != 1 {
		t.Fatalf("拒绝应粘滞到本会话，prompts=%d", prompts)
	}
	if fake.clicks != 0 {
		t.Fatal("拒绝授权后不应执行点击")
	}
}

func TestComputerToolsNotRegisteredWithoutSession(t *testing.T) {
	root := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: root, DataDir: root})
	guard := &Guard{Cfg: &cfg, Policy: security.NewPolicy(cfg.Approval)}
	reg, err := RegisterAll(&cfg, guard, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name := range computerToolOps {
		if _, ok := reg.Get(name); ok {
			t.Fatalf("未启用 computer-use 时不应注册 %s", name)
		}
	}
}

func TestComputerScreenshotRejectsInvalidRegion(t *testing.T) {
	exec, _, _, _ := newComputerTestGuard(t, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	res := mustExec(t, exec, "computer_screenshot", map[string]any{
		"region": map[string]any{"x": 0, "y": 0, "width": 0, "height": 10},
	})
	if !res.IsError || !strings.Contains(res.Content, "无效截图区域") {
		t.Fatalf("非法区域应被拒绝: %+v", res)
	}
}

func TestAuditTargetComputerTools(t *testing.T) {
	if got := auditTarget("computer_type", map[string]any{"text": "my-secret-password"}); got != "[typed 18 chars]" {
		t.Fatalf("computer_type 审计目标 = %q，不应泄漏输入内容", got)
	}
	if got := auditTarget("computer_click", map[string]any{"x": 12, "y": 34, "button": "right"}); !strings.Contains(got, "12,34") || !strings.Contains(got, "right") {
		t.Fatalf("computer_click 审计目标 = %q", got)
	}
	if got := auditTarget("computer_key", map[string]any{"key": "ctrl+c"}); got != "ctrl+c" {
		t.Fatalf("computer_key 审计目标 = %q", got)
	}
}

func TestComputerScopeFiltersTools(t *testing.T) {
	cases := []struct {
		scope   string
		present []string
		absent  []string
	}{
		{config.ComputerScopeCapture,
			[]string{"computer_screenshot", "computer_displays", "computer_windows"},
			[]string{"computer_click", "computer_type", "computer_focus"}},
		{config.ComputerScopeControl,
			[]string{"computer_screenshot", "computer_click", "computer_focus"},
			[]string{"computer_type", "computer_key"}},
		{config.ComputerScopeFull,
			[]string{"computer_screenshot", "computer_click", "computer_type", "computer_key"},
			nil},
	}
	for _, tc := range cases {
		reg, _, _, _ := newComputerTestRegistryWithOverrides(t, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes },
			config.Overrides{ComputerUse: true, ComputerUseScope: tc.scope})
		for _, name := range tc.present {
			if _, ok := reg.Get(name); !ok {
				t.Errorf("scope=%s 应注册 %s", tc.scope, name)
			}
		}
		for _, name := range tc.absent {
			if _, ok := reg.Get(name); ok {
				t.Errorf("scope=%s 不应注册 %s", tc.scope, name)
			}
		}
	}
}

func TestComputerConfirmAlwaysAsksPerAction(t *testing.T) {
	prompts := 0
	exec, _, _, _ := newComputerTestGuardWithOverrides(t, func(req ApprovalPrompt) ApprovalChoice {
		prompts++
		if req.ToolName == "computer_use" {
			t.Errorf("always 模式不应弹出会话级授权框")
		}
		return ChoiceYes
	}, config.Overrides{ComputerUse: true, ComputerUseConfirm: config.ComputerConfirmAlways})

	if r := mustExec(t, exec, "computer_screenshot", map[string]any{}); r.IsError {
		t.Fatalf("截图失败: %+v", r)
	}
	if prompts != 1 {
		t.Fatalf("always 模式每次截图应确认，prompts=%d", prompts)
	}
	if r := mustExec(t, exec, "computer_click", map[string]any{"x": 5, "y": 5}); r.IsError {
		t.Fatalf("点击失败: %+v", r)
	}
	if prompts != 2 {
		t.Fatalf("always 模式每次点击应确认，prompts=%d", prompts)
	}
	// Pure enumeration exposes no pixels and should not prompt.
	if r := mustExec(t, exec, "computer_displays", map[string]any{}); r.IsError {
		t.Fatalf("显示器枚举失败: %+v", r)
	}
	if prompts != 2 {
		t.Fatalf("显示器枚举不应要求确认，prompts=%d", prompts)
	}
}

func TestComputerScreenshotTargetsWindowAndDisplay(t *testing.T) {
	exec, _, fake, _ := newComputerTestGuard(t, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })

	res := mustExec(t, exec, "computer_screenshot", map[string]any{"window": "Fake"})
	if res.IsError {
		t.Fatalf("窗口截图失败: %+v", res)
	}
	// Backend receives native units: fake scale=2, so pixel bounds 20,30,200x100
	// become 10,15,100x50.
	if fake.lastRegion == nil || *fake.lastRegion != (computeruse.Rect{X: 10, Y: 15, Width: 100, Height: 50}) {
		t.Fatalf("窗口截图区域 = %+v", fake.lastRegion)
	}
	if !strings.Contains(res.Content, "origin=(20,30)") {
		t.Fatalf("窗口截图结果缺少 origin: %s", res.Content)
	}

	fake.lastRegion = nil
	res = mustExec(t, exec, "computer_screenshot", map[string]any{"display": 0})
	if res.IsError {
		t.Fatalf("显示器截图失败: %+v", res)
	}
	if fake.lastRegion == nil || fake.lastRegion.Width != 100 || fake.lastRegion.Height != 50 {
		t.Fatalf("显示器截图区域 = %+v", fake.lastRegion)
	}

	res = mustExec(t, exec, "computer_screenshot", map[string]any{"window": "definitely-not-there"})
	if !res.IsError {
		t.Fatalf("不存在的窗口应报错: %+v", res)
	}

	res = mustExec(t, exec, "computer_focus", map[string]any{"window": "Fake"})
	if res.IsError || fake.focused != "win-1" {
		t.Fatalf("聚焦窗口失败: %+v focused=%q", res, fake.focused)
	}
}

func TestComputerToolOpsCoverRegisteredTools(t *testing.T) {
	fake := &fakeComputerBackend{scale: 1, width: 100, height: 100}
	sess := computeruse.NewWithBackend(t.TempDir(), fake)
	tools := newComputerTools(sess, nil)
	if len(tools) != len(computerToolOps) {
		t.Fatalf("工具数量 %d 与授权标签数量 %d 不一致", len(tools), len(computerToolOps))
	}
	for _, tool := range tools {
		if computerToolOps[tool.Name()] == "" {
			t.Fatalf("工具 %s 缺少授权提示标签", tool.Name())
		}
	}
}

func TestComputerToolsPlanModeGate(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: home, Mode: config.ModePlan})
	fake := &fakeComputerBackend{scale: 1, width: 100, height: 100}
	guard := &Guard{
		Cfg:      &cfg,
		Policy:   security.NewPolicy(cfg.Approval),
		Computer: computeruse.NewWithBackend(home, fake),
		Confirm:  func(ApprovalPrompt) ApprovalChoice { return ChoiceYes },
	}
	reg, err := RegisterAll(&cfg, guard, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	exec := synth.NewToolExecutor(reg)
	res := mustExec(t, exec, "computer_click", map[string]any{"x": 1, "y": 1})
	if !res.IsError || !strings.Contains(res.Content, "Plan") {
		t.Fatalf("Plan 模式应拦截点击: %+v", res)
	}
	if fake.clicks != 0 {
		t.Fatal("Plan 模式不应执行点击")
	}
}
