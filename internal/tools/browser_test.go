package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/browser"
	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/ptc"
)

type fakeBrowserDriver struct {
	observe       []browser.Element
	observeErr    error
	clickTarget   browser.Target
	clickErr      error
	fillTarget    browser.Target
	fillText      string
	fillSensitive bool
	fillErr       error
	extractTarget browser.Target
	extractValue  string
	extractErr    error
	programCode   string
	programOpts   browser.ProgramOptions
	programRes    *ptc.Result
	programErr    error
	openText      string
	openErr       error
	shot          []byte
	shotErr       error
	extractAll    string
	extractAllN   bool
}

func (f *fakeBrowserDriver) Open(ctx context.Context, rawURL string, maxChars int) (string, error) {
	return f.openText, f.openErr
}

func (f *fakeBrowserDriver) ExtractText(ctx context.Context, selector string, all bool) (string, error) {
	f.extractAllN = all
	return f.extractAll, nil
}

func (f *fakeBrowserDriver) ExtractTarget(ctx context.Context, t browser.Target) (string, error) {
	f.extractTarget = t
	return f.extractValue, f.extractErr
}

func (f *fakeBrowserDriver) ClickTarget(ctx context.Context, t browser.Target) error {
	f.clickTarget = t
	return f.clickErr
}

func (f *fakeBrowserDriver) FillTarget(ctx context.Context, t browser.Target, text string, submit bool) (bool, error) {
	f.fillTarget = t
	f.fillText = text
	return f.fillSensitive, f.fillErr
}

func (f *fakeBrowserDriver) Observe(ctx context.Context) ([]browser.Element, error) {
	return f.observe, f.observeErr
}

func (f *fakeBrowserDriver) RunProgram(ctx context.Context, source string, opts browser.ProgramOptions) (*ptc.Result, error) {
	f.programCode = source
	f.programOpts = opts
	return f.programRes, f.programErr
}

func (f *fakeBrowserDriver) Screenshot(ctx context.Context) ([]byte, error) {
	return f.shot, f.shotErr
}

func browserToolSet(t *testing.T, f *fakeBrowserDriver) map[string]*simpleTool {
	t.Helper()
	cfg := &config.Config{DataDir: t.TempDir()}
	tools := newBrowserToolsWithDriver(cfg, f)
	if len(tools) == 0 {
		t.Fatal("no browser tools built")
	}
	out := map[string]*simpleTool{}
	for _, tool := range tools {
		out[tool.name] = tool
	}
	return out
}

func executeTool(t *testing.T, tool *simpleTool, args string) (string, bool) {
	t.Helper()
	res, err := tool.Execute(context.Background(), json.RawMessage(args))
	if err != nil {
		t.Fatalf("%s Execute: %v", tool.name, err)
	}
	if res == nil {
		t.Fatalf("%s returned no result", tool.name)
	}
	return res.Content, res.IsError
}

func TestNewBrowserToolsIsGatedOnSession(t *testing.T) {
	if got := newBrowserTools(&config.Config{}, &Guard{}); got != nil {
		t.Fatalf("newBrowserTools without a session returned %d tools", len(got))
	}
}

func TestBrowserToolSetShape(t *testing.T) {
	tools := browserToolSet(t, &fakeBrowserDriver{})
	want := []string{"browser_open", "browser_observe", "browser_extract", "browser_click", "browser_type", "browser_screenshot", "browser_program"}
	for _, name := range want {
		tool, ok := tools[name]
		if !ok {
			t.Fatalf("missing tool %s (have %v)", name, tools)
		}
		var params map[string]any
		if err := json.Unmarshal(tool.Parameters(), &params); err != nil {
			t.Fatalf("%s parameters are not JSON: %v", name, err)
		}
		if tool.Description() == "" {
			t.Fatalf("%s has no description", name)
		}
	}
	if !tools["browser_observe"].readOnly || !tools["browser_extract"].readOnly {
		t.Fatal("observe/extract should be read-only")
	}
	if tools["browser_click"].readOnly || tools["browser_type"].readOnly || tools["browser_program"].readOnly {
		t.Fatal("click/type/program must not be read-only")
	}
}

func TestBrowserObserveFormatsRefsAndRedactsPassword(t *testing.T) {
	checked := true
	f := &fakeBrowserDriver{observe: []browser.Element{
		{Ref: "@e1", Role: "button", Name: "Submit", Tag: "button"},
		{Ref: "@e2", Role: "textbox", Name: "Password", Tag: "input", Type: "password", Value: browser.Redacted, Sensitive: true},
		{Ref: "@e3", Role: "checkbox", Name: "Remember", Tag: "input", Type: "checkbox", Checked: &checked},
	}}
	tools := browserToolSet(t, f)
	out, isErr := executeTool(t, tools["browser_observe"], `{}`)
	if isErr {
		t.Fatalf("observe failed: %s", out)
	}
	for _, want := range []string{"@e1 [button]", `name="Submit"`, "@e2 [textbox]", "type=password", "value=[REDACTED]", "checked"} {
		if !strings.Contains(out, want) {
			t.Fatalf("observe output %q missing %q", out, want)
		}
	}
	if !strings.Contains(out, "<untrusted-data") {
		t.Fatal("observe output should be framed as untrusted data")
	}
}

func TestBrowserClickAcceptsRefAndRoleName(t *testing.T) {
	f := &fakeBrowserDriver{}
	tools := browserToolSet(t, f)
	out, isErr := executeTool(t, tools["browser_click"], `{"ref":"@e2"}`)
	if isErr || !strings.Contains(out, "@e2") {
		t.Fatalf("click by ref: %q isErr=%v", out, isErr)
	}
	if f.clickTarget.Ref != "@e2" {
		t.Fatalf("driver got target %+v", f.clickTarget)
	}
	if _, isErr := executeTool(t, tools["browser_click"], `{"role":"button","name":"Go"}`); isErr {
		t.Fatal("click by role+name failed")
	}
	if f.clickTarget.Role != "button" || f.clickTarget.Name != "Go" {
		t.Fatalf("driver got target %+v", f.clickTarget)
	}
	if out, isErr := executeTool(t, tools["browser_click"], `{}`); !isErr || !strings.Contains(out, "缺少定位参数") {
		t.Fatalf("empty target = %q isErr=%v", out, isErr)
	}
}

func TestBrowserTypeRedactsPasswordOutput(t *testing.T) {
	f := &fakeBrowserDriver{fillSensitive: true}
	tools := browserToolSet(t, f)
	out, isErr := executeTool(t, tools["browser_type"], `{"ref":"@e1","text":"hunter2"}`)
	if isErr {
		t.Fatalf("type failed: %s", out)
	}
	if strings.Contains(out, "hunter2") {
		t.Fatalf("password echoed in tool output: %q", out)
	}
	if !strings.Contains(out, "脱敏") {
		t.Fatalf("output %q should mention redaction", out)
	}
	if f.fillText != "hunter2" || f.fillTarget.Ref != "@e1" {
		t.Fatalf("driver got text=%q target=%+v", f.fillText, f.fillTarget)
	}

	f.fillSensitive = false
	out, isErr = executeTool(t, tools["browser_type"], `{"selector":"#email","text":"a@b.c"}`)
	if isErr || !strings.Contains(out, "5 个字符") {
		t.Fatalf("type email = %q isErr=%v", out, isErr)
	}
	if f.fillTarget.Selector != "#email" {
		t.Fatalf("driver target = %+v", f.fillTarget)
	}
}

func TestBrowserExtractPassesTargetAndRedaction(t *testing.T) {
	f := &fakeBrowserDriver{extractValue: browser.Redacted}
	tools := browserToolSet(t, f)
	out, isErr := executeTool(t, tools["browser_extract"], `{"ref":"@e9"}`)
	if isErr || !strings.Contains(out, browser.Redacted) {
		t.Fatalf("extract = %q isErr=%v", out, isErr)
	}
	if f.extractTarget.Ref != "@e9" {
		t.Fatalf("driver target = %+v", f.extractTarget)
	}
	f.extractAll = `["a","b"]`
	out, isErr = executeTool(t, tools["browser_extract"], `{"selector":".item","all":true}`)
	if isErr || !strings.Contains(out, `["a","b"]`) || !f.extractAllN {
		t.Fatalf("extract all = %q isErr=%v", out, isErr)
	}
	if out, isErr := executeTool(t, tools["browser_extract"], `{"all":true}`); !isErr || !strings.Contains(out, "需要 selector") {
		t.Fatalf("extract all without selector = %q isErr=%v", out, isErr)
	}
}

func TestBrowserProgramDefaultsAndOutput(t *testing.T) {
	f := &fakeBrowserDriver{programRes: &ptc.Result{Output: `{"ok":true}`, Operations: 4, Duration: 5 * time.Millisecond}}
	tools := browserToolSet(t, f)
	out, isErr := executeTool(t, tools["browser_program"], `{"code":"page.observe();"}`)
	if isErr {
		t.Fatalf("program failed: %s", out)
	}
	if f.programCode != "page.observe();" {
		t.Fatalf("driver code = %q", f.programCode)
	}
	if f.programOpts.MaxOps != browser.DefaultProgramOps || f.programOpts.Timeout != 120*time.Second {
		t.Fatalf("options = %+v, want defaults", f.programOpts)
	}
	for _, want := range []string{"[browser_program]", "操作 4 次", `{"ok":true}`, "<untrusted-data"} {
		if !strings.Contains(out, want) {
			t.Fatalf("program output %q missing %q", out, want)
		}
	}
}

func TestBrowserProgramOperationLimitError(t *testing.T) {
	f := &fakeBrowserDriver{programErr: &ptc.LimitError{
		Kind:   ptc.LimitOperations,
		Detail: "浏览器操作超过配额 200 次，已终止程序",
	}}
	tools := browserToolSet(t, f)
	out, isErr := executeTool(t, tools["browser_program"], `{"code":"page.observe();"}`)
	if !isErr {
		t.Fatalf("limit should be an error result, got %q", out)
	}
	if !strings.Contains(out, "已终止") || !strings.Contains(out, "200") || !strings.Contains(out, "请勿假定") {
		t.Fatalf("limit output = %q", out)
	}
}

func TestBrowserProgramRejectsEmptyCode(t *testing.T) {
	tools := browserToolSet(t, &fakeBrowserDriver{})
	out, isErr := executeTool(t, tools["browser_program"], `{"code":"  "}`)
	if !isErr || !strings.Contains(out, "缺少 code") {
		t.Fatalf("empty code = %q isErr=%v", out, isErr)
	}
}

func TestBrowserProgramSaverWiring(t *testing.T) {
	f := &fakeBrowserDriver{programRes: &ptc.Result{Output: "ok", Operations: 1}}
	tools := browserToolSet(t, f)
	if _, isErr := executeTool(t, tools["browser_program"], `{"code":"page.screenshot();","max_ops":5,"timeout":5}`); isErr {
		t.Fatal("program with screenshot hint failed")
	}
	if f.programOpts.SaveScreenshot == nil {
		t.Fatal("SaveScreenshot hook not wired")
	}
	if f.programOpts.MaxOps != 5 || f.programOpts.Timeout != 5*time.Second {
		t.Fatalf("options = %+v", f.programOpts)
	}
	path, _, err := f.programOpts.SaveScreenshot([]byte("\x89PNG\r\n\x1a\n"))
	if err != nil || path == "" {
		t.Fatalf("SaveScreenshot: path=%q err=%v", path, err)
	}
}
