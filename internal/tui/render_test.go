package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

func statusTestMeta() HeaderMeta {
	return HeaderMeta{
		Version:        "0.7.0",
		Provider:       "openai",
		BaseURL:        "https://api.openai.com/v1",
		HasAPIKey:      true,
		Model:          "gpt-4o",
		ContextLength:  128000,
		ThinkingEffort: config.ThinkingHigh,
		Mode:           config.ModeBuild,
		Branch:         "main",
		Snapshots:      1,
		Cwd:            "/repo",
	}
}

func TestStatusBarShowsEffectiveSandboxLevel(t *testing.T) {
	m := NewModel(200, 40)
	m.AppendEntry(RoleUser, "", "hello")
	meta := statusTestMeta()

	frame, _, _ := Render(m, meta)
	plain := StripANSI(frame)
	label := "sb:" + security.SandboxStatusLabel()
	if !strings.Contains(plain, label) {
		t.Fatalf("status bar must show the effective sandbox level %q:\n%s", label, plain)
	}
	if security.DetectSandbox() == security.SandboxJobObject {
		if strings.Contains(plain, "sb:seatbelt") || strings.Contains(plain, "sb:bwrap") {
			t.Fatalf("degraded host must not be presented as sandboxed:\n%s", plain)
		}
	}

	m.CompactStatus = true
	compactFrame, _, _ := Render(m, meta)
	if !strings.Contains(StripANSI(compactFrame), label) {
		t.Fatalf("compact status bar must keep the sandbox level %q", label)
	}
}

func TestStatusBarKeepsSandboxBadgeWhenNarrow(t *testing.T) {
	m := NewModel(80, 24)
	meta := statusTestMeta()
	plain := StripANSI(func() string { f, _, _ := Render(m, meta); return f }())
	label := "sb:" + security.SandboxStatusLabel()
	if !strings.Contains(plain, label) {
		t.Fatalf("narrow status bar must keep the sandbox badge %q:\n%s", label, plain)
	}
}

func TestRenderToolOutputFoldsAndExpands(t *testing.T) {
	m := NewModel(90, 60)
	var body strings.Builder
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&body, "out-%02d\n", i)
	}
	m.AppendToolCall("bash")
	m.AppendToolResult(body.String())

	plain := StripANSI(func() string { f, _, _ := Render(m, statusTestMeta()); return f }())
	if !strings.Contains(plain, "⚙ bash") {
		t.Fatalf("tool header missing:\n%s", plain)
	}
	if !strings.Contains(plain, "30 行") {
		t.Fatalf("tool header must summarize the line count:\n%s", plain)
	}
	if !strings.Contains(plain, "已折叠") || !strings.Contains(plain, "Ctrl+O 展开") {
		t.Fatalf("folded tool output must explain its state:\n%s", plain)
	}
	if !strings.Contains(plain, "out-00") || !strings.Contains(plain, "out-29") {
		t.Fatalf("folded tool output must keep head and tail lines:\n%s", plain)
	}
	if strings.Contains(plain, "out-15") {
		t.Fatalf("folded tool output must hide middle lines:\n%s", plain)
	}

	m.ToggleToolOutput()
	expanded := StripANSI(func() string { f, _, _ := Render(m, statusTestMeta()); return f }())
	if !strings.Contains(expanded, "out-15") {
		t.Fatalf("expanded tool output must show middle lines:\n%s", expanded)
	}
	if !strings.Contains(expanded, "已展开") || !strings.Contains(expanded, "Ctrl+O 收起") {
		t.Fatalf("expanded tool output must explain its state:\n%s", expanded)
	}
}

func TestRenderToolDiffReviewView(t *testing.T) {
	body := "--- a/x.go\n+++ b/x.go\n@@ -1,3 +1,3 @@\n-old line\n+new line\n context\n"
	m := NewModel(90, 40)
	m.AppendToolCall("edit_file")
	m.AppendToolResult(body)

	wide, _, _ := Render(m, statusTestMeta())
	if !strings.Contains(wide, "48;2;22;46;28m+new line") {
		t.Fatalf("wide diff view must tint added lines:\n%q", wide)
	}
	if !strings.Contains(wide, "48;2;52;24;26m-old line") {
		t.Fatalf("wide diff view must tint removed lines:\n%q", wide)
	}
	if plain := StripANSI(wide); !strings.Contains(plain, "+1") || !strings.Contains(plain, "−1") {
		t.Fatalf("diff header must summarize +/- stats:\n%s", plain)
	}

	m.Width = 48
	narrow, _, _ := Render(m, statusTestMeta())
	if strings.Contains(narrow, "48;2;22;46;28") || strings.Contains(narrow, "48;2;52;24;26") {
		t.Fatalf("narrow diff view must drop background tint:\n%q", narrow)
	}
	if !strings.Contains(narrow, "\x1b[32m+new line") || !strings.Contains(narrow, "\x1b[31m-old line") {
		t.Fatalf("narrow diff view must keep +/- colors:\n%q", narrow)
	}
}

func TestRenderApprovalPreviewColorizesDiff(t *testing.T) {
	m := NewModel(90, 24)
	m.Modal = &ApprovalState{
		Prompt: tools.ApprovalPrompt{
			ToolName: "edit_file",
			Detail:   "x.go",
			Preview:  "+new line\n-old line",
		},
	}
	frame, _, _ := Render(m, statusTestMeta())
	if !strings.Contains(frame, "48;2;22;46;28m+new line") || !strings.Contains(frame, "48;2;52;24;26m-old line") {
		t.Fatalf("approval preview must use the colored diff view:\n%q", frame)
	}
}

func TestRenderIncompleteToolEntryStopsAdvertisingLiveOutput(t *testing.T) {
	m := NewModel(90, 40)
	m.AppendToolCall("bash")
	m.AppendToolLine("partial output")

	live := StripANSI(func() string { f, _, _ := Render(m, statusTestMeta()); return f }())
	if !strings.Contains(live, "实时输出") {
		t.Fatalf("live tool entry must advertise streaming:\n%s", live)
	}

	m.FinalizeLiveTools()
	done := StripANSI(func() string { f, _, _ := Render(m, statusTestMeta()); return f }())
	if strings.Contains(done, "实时输出") {
		t.Fatalf("aborted tool entry must stop advertising live output:\n%s", done)
	}
	if !strings.Contains(done, "无结果（已中止）") {
		t.Fatalf("aborted tool entry must explain the missing result:\n%s", done)
	}
	if !strings.Contains(done, "partial output") {
		t.Fatalf("aborted tool entry must keep its streamed preview:\n%s", done)
	}
}

func TestRenderNarrowTerminalStaysWithinWidth(t *testing.T) {
	m := NewModel(30, 24)
	m.AppendEntry(RoleUser, "", "请把很长的工具输出折叠起来")
	m.AppendEntry(RoleThought, "", "思考第一行\n思考第二行")
	m.AppendToolCall("bash")
	m.AppendToolResult(strings.Repeat("col-"+strings.Repeat("x", 40)+"\n", 20))
	m.Todos = []tools.TodoItem{{Content: "实现折叠交互与窄终端降级", Status: "in_progress"}}

	frame, row, col := Render(m, statusTestMeta())
	for i, line := range strings.Split(frame, "\r\n") {
		if w := DisplayWidth(StripANSI(line)); w > 30 {
			t.Fatalf("line %d exceeds narrow width 30 (w=%d): %q", i, w, StripANSI(line))
		}
	}
	if row < 1 || row > 24 || col < 1 || col > 30 {
		t.Fatalf("cursor out of bounds on narrow terminal: row=%d col=%d", row, col)
	}
}

func TestStatusBarDropsHintSegmentsCleanly(t *testing.T) {
	m := NewModel(100, 24)
	meta := statusTestMeta()
	meta.Model = "deepseek-v4.1-flash-1017"
	meta.ContextLength = 1000000
	meta.ContextTokens = 1000

	frame, _, _ := Render(m, meta)
	lines := strings.Split(frame, "\r\n")
	footer := StripANSI(lines[len(lines)-1])
	label := "sb:" + security.SandboxStatusLabel()
	if !strings.Contains(footer, label) {
		t.Fatalf("footer must keep sandbox badge %q:\n%q", label, footer)
	}
	if strings.Contains(footer, "/setup 配") || strings.Contains(footer, "Tab 补\x1b") {
		t.Fatalf("footer must not chop hint text mid-phrase:\n%q", footer)
	}
	// Segment-based drop directly tested at tight widths where full hint overflows.
	left := " \x1b[38;2;120;128;145m? 快捷键 · /setup · Tab 补全\x1b[0m"
	right := "sb:appcontainer (shell: jobobject-only) · build · deepseek-v4.1-flash-1017 · medium · 1k/1M (0%) "
	tightW := DisplayWidth(right) + 20 // availLeft = 19: fits "? 快捷键 · /setup" (18), not full (28)
	got := StripANSI(joinLeftRight(left, right, tightW))
	if !strings.HasPrefix(got, " ? 快捷键 · /setup  ") {
		t.Fatalf("expected clean drop to '? 快捷键 · /setup', got %q", got)
	}
	if !strings.Contains(got, right) {
		t.Fatalf("expected right badge preserved, got %q", got)
	}
	// Single-segment long status note truncates with clean ellipsis.
	note := " \x1b[38;2;92;156;255m已切换到 Plan（只读规划）模式非常长的提示信息\x1b[0m"
	gotNote := StripANSI(joinLeftRight(note, right, tightW))
	if !strings.Contains(gotNote, "…") {
		t.Fatalf("expected ellipsis on overflowing single-segment note, got %q", gotNote)
	}
}
