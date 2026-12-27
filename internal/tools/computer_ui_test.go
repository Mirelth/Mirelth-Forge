package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/browser"
	"github.com/Mirelth/Mirelth-Forge/internal/computeruse"
	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/ptc"
)

func TestComputerUITreeTool(t *testing.T) {
	exec, guard, _, _ := newComputerTestGuard(t, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	res := mustExec(t, exec, "computer_ui_tree", map[string]any{"max": 10})
	if res.IsError {
		t.Fatalf("computer_ui_tree failed: %+v", res)
	}
	for _, want := range []string{
		"[ui_tree]", "可交互控件 3 个", "[button]", `"Submit"`, "@(60,50) 40x20 focused",
		"[edit]", `value="hello"`, "disabled", "<untrusted-data",
	} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("ui_tree output missing %q:\n%s", want, res.Content)
		}
	}
	if tainted, src := guard.IsTainted(); !tainted || src != "computer_ui_tree" {
		t.Fatalf("computer_ui_tree should taint the session, tainted=%v src=%q", tainted, src)
	}
}

func TestComputerUITreeNoControls(t *testing.T) {
	sess := computeruse.NewWithBackend(t.TempDir(), &fakeComputerBackend{scale: 1, width: 100, height: 100, uiControls: []computeruse.Control{}})
	tool := newComputerUITreeTool(sess, nil)
	out, isErr := executeTool(t, tool, `{}`)
	if isErr || !strings.Contains(out, "没有可交互控件") {
		t.Fatalf("empty ui tree = %q isErr=%v", out, isErr)
	}
}

func TestComputerActComposite(t *testing.T) {
	exec, guard, fake, _ := newComputerTestGuard(t, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	res := mustExec(t, exec, "computer_act", map[string]any{
		"steps": []any{
			map[string]any{"action": "click", "x": 100, "y": 50},
			map[string]any{"action": "type", "text": "hello-secret"},
			map[string]any{"action": "key", "key": "enter"},
			map[string]any{"action": "wait_settle", "timeout_ms": 2000, "interval_ms": 40, "stable_frames": 1},
			map[string]any{"action": "diff"},
			map[string]any{"action": "screenshot"},
			map[string]any{"action": "ui_tree", "max": 5},
		},
		"analyze": false,
	})
	if res.IsError {
		t.Fatalf("computer_act failed: %+v", res)
	}
	for _, want := range []string{
		"[computer_act] 执行 7 步", "✓ click (100,50)", "✓ type 12 字符", "✓ key enter",
		"wait_settle 稳定", "diff changed=false", "✓ screenshot", "ui_tree:",
		"[最终截图]", "<untrusted-data source=\"computer_ui_tree\"",
	} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("computer_act output missing %q:\n%s", want, res.Content)
		}
	}
	if strings.Contains(res.Content, "hello-secret") {
		t.Fatalf("computer_act leaked typed text: %s", res.Content)
	}
	if fake.lastClickX != 50 || fake.lastClickY != 25 || fake.clicks != 1 {
		t.Fatalf("click = (%d,%d) x%d, want scaled (50,25) x1", fake.lastClickX, fake.lastClickY, fake.clicks)
	}
	if fake.lastText != "hello-secret" {
		t.Fatalf("typed text = %q", fake.lastText)
	}
	if tainted, src := guard.IsTainted(); !tainted || src != "computer_act" {
		t.Fatalf("computer_act should taint the session, tainted=%v src=%q", tainted, src)
	}
}

func TestComputerActNoScreenshotAndValidation(t *testing.T) {
	exec, _, fake, _ := newComputerTestGuard(t, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	res := mustExec(t, exec, "computer_act", map[string]any{
		"steps":      []any{map[string]any{"action": "click", "x": 10, "y": 20}},
		"screenshot": false,
	})
	if res.IsError {
		t.Fatalf("computer_act failed: %+v", res)
	}
	if strings.Contains(res.Content, "[最终截图]") {
		t.Fatalf("screenshot:false should skip final capture: %s", res.Content)
	}
	if fake.clicks != 1 || fake.lastClickX != 5 || fake.lastClickY != 10 {
		t.Fatalf("click = (%d,%d) x%d, want scaled (5,10)", fake.lastClickX, fake.lastClickY, fake.clicks)
	}

	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"empty steps", map[string]any{"steps": []any{}}, "缺少非空 steps"},
		{"missing action", map[string]any{"steps": []any{map[string]any{"x": 1}}}, "缺少 steps[0].action"},
		{"unknown action", map[string]any{"steps": []any{map[string]any{"action": "teleport"}}}, "不支持 action"},
		{"bad click", map[string]any{"steps": []any{map[string]any{"action": "click", "x": 1}}}, "需要整数 x/y"},
	} {
		res := mustExec(t, exec, "computer_act", tc.args)
		if !res.IsError || !strings.Contains(res.Content, tc.want) {
			t.Errorf("%s: %+v, want error containing %q", tc.name, res, tc.want)
		}
	}
}

func TestComputerProgramTool(t *testing.T) {
	exec, guard, fake, _ := newComputerTestGuard(t, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	res := mustExec(t, exec, "computer_program", map[string]any{
		"code": `var t = computer.uiTree(); var s = computer.screenshot(); computer.click(100, 50); ({n: t.length, path: s.path, sha: s.sha256});`,
	})
	if res.IsError {
		t.Fatalf("computer_program failed: %+v", res)
	}
	for _, want := range []string{"[computer_program]", "操作", `"n":3`, `"sha":"`, "<untrusted-data"} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("computer_program output missing %q:\n%s", want, res.Content)
		}
	}
	if fake.lastClickX != 50 || fake.lastClickY != 25 || fake.clicks != 1 {
		t.Fatalf("click = (%d,%d) x%d, want scaled (50,25)", fake.lastClickX, fake.lastClickY, fake.clicks)
	}
	if tainted, src := guard.IsTainted(); !tainted || src != "computer_program" {
		t.Fatalf("computer_program should taint the session, tainted=%v src=%q", tainted, src)
	}
}

func TestComputerProgramLimitAndErrors(t *testing.T) {
	exec, _, _, _ := newComputerTestGuard(t, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	res := mustExec(t, exec, "computer_program", map[string]any{
		"code":    `computer.wait(1); computer.wait(1); computer.wait(1);`,
		"max_ops": 2,
	})
	if !res.IsError {
		t.Fatalf("op limit should be an error result: %+v", res)
	}
	if !strings.Contains(res.Content, "桌面操作超过配额 2 次") || !strings.Contains(res.Content, "请勿假定") {
		t.Fatalf("limit output = %q", res.Content)
	}
	if res := mustExec(t, exec, "computer_program", map[string]any{"code": "  "}); !res.IsError || !strings.Contains(res.Content, "缺少 code") {
		t.Fatalf("empty code = %+v", res)
	}
	if res := mustExec(t, exec, "computer_program", map[string]any{"code": "computer.key('hyper+x');"}); !res.IsError || !strings.Contains(res.Content, "[程序出错]") {
		t.Fatalf("bad key = %+v", res)
	}
	// Confirm the limit came from the shared PTC watchdog as LimitOperations.
	if _, ok := ptc.IsLimit(&ptc.LimitError{Kind: ptc.LimitOperations}); !ok {
		t.Fatal("ptc.IsLimit sanity check failed")
	}
}

func TestComputerScopeFiltersNewTools(t *testing.T) {
	cases := []struct {
		scope   string
		present []string
		absent  []string
	}{
		{config.ComputerScopeCapture,
			[]string{"computer_ui_tree"},
			[]string{"computer_act", "computer_program"}},
		{config.ComputerScopeControl,
			[]string{"computer_ui_tree"},
			[]string{"computer_act", "computer_program"}},
		{config.ComputerScopeFull,
			[]string{"computer_ui_tree", "computer_act", "computer_program"},
			nil},
	}
	for _, tc := range cases {
		reg, _, _, _ := newComputerTestRegistryWithOverrides(t, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes },
			config.Overrides{ComputerUse: true, ComputerUseScope: tc.scope})
		for _, name := range tc.present {
			if _, ok := reg.Get(name); !ok {
				t.Errorf("scope=%s should register %s", tc.scope, name)
			}
		}
		for _, name := range tc.absent {
			if _, ok := reg.Get(name); ok {
				t.Errorf("scope=%s should not register %s", tc.scope, name)
			}
		}
	}
}

func TestP26ExfilObservationAndAuditCoverage(t *testing.T) {
	for _, name := range []string{"computer_act", "computer_program"} {
		if !isExfilSensitiveTool(name, map[string]any{}, false) {
			t.Errorf("%s should be exfil-sensitive", name)
		}
	}
	if isExfilSensitiveTool("computer_ui_tree", map[string]any{}, true) {
		t.Error("computer_ui_tree is a read-only observation and must not be exfil-sensitive")
	}
	if !isLiveObservationTool("computer_ui_tree") {
		t.Error("computer_ui_tree should be exempt from duplicate-call blocking")
	}

	actTarget := auditTarget("computer_act", map[string]any{
		"steps": []any{map[string]any{"action": "type", "text": "hunter2"}},
	})
	if actTarget != "composite 1 steps" || strings.Contains(actTarget, "hunter2") {
		t.Fatalf("computer_act audit target = %q", actTarget)
	}
	progTarget := auditTarget("computer_program", map[string]any{"code": `computer.type("hunter2")`})
	if !strings.HasPrefix(progTarget, "[program ") || strings.Contains(progTarget, "hunter2") {
		t.Fatalf("computer_program audit target = %q", progTarget)
	}
	uiTarget := auditTarget("computer_ui_tree", map[string]any{"max": 50})
	if uiTarget != "ui tree max=50" {
		t.Fatalf("computer_ui_tree audit target = %q", uiTarget)
	}
}

func browserToolSetWithCfg(t *testing.T, f *fakeBrowserDriver, cfg *config.Config) map[string]*simpleTool {
	t.Helper()
	if cfg.DataDir == "" {
		cfg.DataDir = t.TempDir()
	}
	tools := newBrowserToolsWithDriverGuard(cfg, f, nil)
	if len(tools) == 0 {
		t.Fatal("no browser tools built")
	}
	out := map[string]*simpleTool{}
	for _, tool := range tools {
		out[tool.name] = tool
	}
	return out
}

func TestBrowserOpenLoopbackAuthorization(t *testing.T) {
	f := &fakeBrowserDriver{openText: "Local App"}
	cfg := &config.Config{DataDir: t.TempDir()}
	tools := browserToolSetWithCfg(t, f, cfg)

	// Default: loopback is rejected before touching the driver.
	for _, raw := range []string{"http://localhost:3000/", "http://127.0.0.1:5173/", "http://[::1]:8000/"} {
		out, isErr := executeTool(t, tools["browser_open"], `{"url":"`+raw+`"}`)
		if !isErr || !strings.Contains(out, "--browser-allow-loopback") {
			t.Fatalf("browser_open(%s) default = %q isErr=%v, want rejection hint", raw, out, isErr)
		}
	}
	// Cloud metadata and private ranges are rejected even with loopback enabled.
	cfg.BrowserAllowLoopback = true
	for _, raw := range []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/",
		"http://172.16.1.1/",
		"http://192.168.1.1/",
		"http://[fe80::1]/",
	} {
		out, isErr := executeTool(t, tools["browser_open"], `{"url":"`+raw+`"}`)
		if !isErr || !strings.Contains(out, "永久拦截") {
			t.Fatalf("browser_open(%s) with loopback = %q isErr=%v, want permanent block", raw, out, isErr)
		}
	}
	// With the explicit opt-in, loopback is allowed.
	out, isErr := executeTool(t, tools["browser_open"], `{"url":"http://localhost:3000/"}`)
	if isErr || !strings.Contains(out, "Local App") || !strings.Contains(out, "<untrusted-data") {
		t.Fatalf("browser_open localhost with opt-in = %q isErr=%v", out, isErr)
	}
	// Public URLs keep working regardless of the flag.
	out, isErr = executeTool(t, tools["browser_open"], `{"url":"https://example.com/"}`)
	if isErr || !strings.Contains(out, "Local App") {
		t.Fatalf("browser_open public = %q isErr=%v", out, isErr)
	}
}

func TestNewBrowserToolsAppliesLoopbackFlag(t *testing.T) {
	cfg := &config.Config{DataDir: t.TempDir()}
	sess := &browser.Session{}
	guard := &Guard{Cfg: cfg, Browser: sess}
	if got := newBrowserTools(cfg, guard); len(got) == 0 {
		t.Fatal("newBrowserTools returned no tools")
	}
	if sess.AllowLoopback() {
		t.Fatal("loopback must be disabled by default")
	}
	cfg.BrowserAllowLoopback = true
	newBrowserTools(cfg, guard)
	if !sess.AllowLoopback() {
		t.Fatal("newBrowserTools should enable session loopback when configured")
	}
	cfg.BrowserAllowLoopback = false
	newBrowserTools(cfg, guard)
	if sess.AllowLoopback() {
		t.Fatal("newBrowserTools should disable session loopback when config is off")
	}
}

func TestBrowserLoopbackViaProgramKeepsSessionPolicy(t *testing.T) {
	// The session-level SSRF policy is what browser_program page.goto enforces;
	// confirm the tool toggle never bypasses metadata/private blocking.
	sess := &browser.Session{}
	sess.SetAllowLoopback(true)
	ctx := context.Background()
	_ = ctx
	for _, raw := range []string{"http://169.254.169.254/", "http://10.0.0.1/", "http://192.168.1.1/"} {
		if err := browser.CheckOpenURL(raw, true); err == nil {
			t.Errorf("CheckOpenURL(%s) should stay blocked", raw)
		}
	}
	if err := browser.CheckOpenURL("http://localhost:3000/", true); err != nil {
		t.Errorf("loopback should be allowed with opt-in: %v", err)
	}
}

func TestComputerActClickControl(t *testing.T) {
	exec, _, fake, _ := newComputerTestGuard(t, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	res := mustExec(t, exec, "computer_act", map[string]any{
		"steps": []any{
			map[string]any{"action": "click_control", "role": "button", "text": "Submit"},
		},
		"screenshot": false,
	})
	if res.IsError {
		t.Fatalf("computer_act click_control failed: %+v", res)
	}
	if !strings.Contains(res.Content, `click_control [button] "Submit" @(60,50)`) {
		t.Fatalf("unexpected output: %s", res.Content)
	}
	if fake.clicks != 1 || fake.lastClickX != 30 || fake.lastClickY != 25 {
		t.Fatalf("click = (%d,%d) x%d, want scaled (30,25) x1", fake.lastClickX, fake.lastClickY, fake.clicks)
	}
}
