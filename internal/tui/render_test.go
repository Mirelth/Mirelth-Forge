package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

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
	if !strings.Contains(wide, "48;2;22;46;28m") || !strings.Contains(wide, "48;2;52;24;26m") {
		t.Fatalf("wide diff view must tint added/removed lines:\n%q", wide)
	}
	if !strings.Contains(wide, "48;2;38;105;52mnew") || !strings.Contains(wide, "48;2;125;38;42mold") {
		t.Fatalf("wide diff view must highlight inline changed spans:\n%q", wide)
	}
	if plain := StripANSI(wide); !strings.Contains(plain, "  1 ") || !strings.Contains(plain, "+1") || !strings.Contains(plain, "−1") {
		t.Fatalf("diff view must show line numbers and +/- stats:\n%s", plain)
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

func TestRenderLiveStatusTimerPhaseAndTodos(t *testing.T) {
	m := NewModel(120, 24)
	m.Streaming = true
	m.BeginTurn(100, 20, 0.01)
	m.TurnStartedAt = m.TurnStartedAt.Add(-65 * time.Second)
	m.AppendToolCall("bash")
	m.ActiveToolStartedAt = m.ActiveToolStartedAt.Add(-2 * time.Second)
	m.Todos = []tools.TodoItem{
		{Content: "step 1", Status: "done"},
		{Content: "step 2", Status: "in_progress"},
	}

	frame, _, _ := Render(m, statusTestMeta())
	plain := StripANSI(frame)
	if !strings.Contains(plain, "1分 05秒") || !strings.Contains(plain, "执行 bash") || !strings.Contains(plain, "1/2 任务") {
		t.Fatalf("expected live timer, active tool, and todo count in status bar:\n%s", plain)
	}

	// Narrow width still keeps every line within bounds.
	m.Width = 36
	narrowFrame, _, _ := Render(m, statusTestMeta())
	for i, line := range strings.Split(narrowFrame, "\r\n") {
		if w := DisplayWidth(StripANSI(line)); w > 36 {
			t.Fatalf("narrow live frame line %d exceeds width 36 (w=%d): %q", i, w, StripANSI(line))
		}
	}
}

func TestRenderTurnStatsFooterToolDurationAndTraceCollapse(t *testing.T) {
	m := NewModel(110, 40)
	m.BeginTurn(0, 0, 0)
	m.AppendToolCall("edit_file")
	m.Entries[len(m.Entries)-1].StartedAt = time.Now().Add(-1500 * time.Millisecond)
	m.AppendToolResult("--- a/x.go\n+++ b/x.go\n@@ -1,2 +1,2 @@\n-old\n+new\n")
	m.AppendEntry(RoleThought, "", "line one\nline two")
	m.Entries[len(m.Entries)-1].TurnID = m.CurrentTurnID
	stats := &TurnStats{
		Duration:     25 * time.Second,
		InputTokens:  8000,
		OutputTokens: 1300,
		CostUSD:      0.005,
		ToolCalls:    1,
		LinesAdded:   1,
		LinesRemoved: 1,
		ThoughtLines: 2,
	}
	m.FinishTurnTrace(m.CurrentTurnID, stats)
	m.AppendEntry(RoleAssistant, "", "Done updating x.go.")
	m.Entries[len(m.Entries)-1].TurnID = m.CurrentTurnID
	m.Entries[len(m.Entries)-1].Stats = stats

	expanded := StripANSI(func() string { f, _, _ := Render(m, statusTestMeta()); return f }())
	if !strings.Contains(expanded, "25.0s") || !strings.Contains(expanded, "9.3K tok") || !strings.Contains(expanded, "<$0.01") {
		t.Fatalf("assistant stats footer missing expected metrics:\n%s", expanded)
	}
	if !strings.Contains(expanded, "⚙ edit_file · 1.5s") {
		t.Fatalf("tool header missing duration:\n%s", expanded)
	}
	if !strings.Contains(expanded, "▾ 处理用时 25.0s") || !strings.Contains(expanded, "Alt+E 收起轨迹") {
		t.Fatalf("expanded turn summary header missing:\n%s", expanded)
	}

	// Start a second active turn to ensure collapsing hides only completed turns.
	m.Streaming = true
	m.BeginTurn(8000, 1300, 0.005)
	m.AppendToolCall("read_file")
	m.AppendToolLine("active line")

	m.ToggleTraces()
	collapsed := StripANSI(func() string { f, _, _ := Render(m, statusTestMeta()); return f }())
	if !strings.Contains(collapsed, "▸ 处理用时 25.0s") || !strings.Contains(collapsed, "Alt+E 展开轨迹") {
		t.Fatalf("collapsed turn summary header missing:\n%s", collapsed)
	}
	if strings.Contains(collapsed, "⚙ edit_file") || strings.Contains(collapsed, "思考过程") {
		t.Fatalf("completed turn traces must be hidden when collapsed:\n%s", collapsed)
	}
	if !strings.Contains(collapsed, "⚙ read_file") || !strings.Contains(collapsed, "Done updating x.go.") {
		t.Fatalf("active turn tool and completed assistant reply must remain visible:\n%s", collapsed)
	}
}

func TestRenderLiveSummaryNestedSubtaskAndBashCard(t *testing.T) {
	m := NewModel(100, 36)
	m.Streaming = true
	m.BeginTurn(0, 0, 0)
	m.TurnStartedAt = time.Now().Add(-15 * time.Second)
	m.AppendToolCall("read_file")
	m.SetActiveToolDetail("read_file", "internal/tui/render.go")
	m.AppendToolResult("package tui\n")
	m.AppendToolCall("edit_file")
	m.SetActiveToolDetail("edit_file", "internal/tui/render.go")
	m.AppendToolResult("--- a/render.go\n+++ b/render.go\n@@ -1,2 +1,2 @@\n-old\n+new\n")
	m.AppendToolCall("bash")
	m.SetActiveToolDetail("bash", "go test ./internal/tui")
	m.AppendToolLine("ok github.com/Mirelth/Mirelth-Forge/internal/tui")

	frame := StripANSI(func() string { f, _, _ := Render(m, statusTestMeta()); return f }())
	if !strings.Contains(frame, "处理中 ") || !strings.Contains(frame, "读 1") || !strings.Contains(frame, "改 1") || !strings.Contains(frame, "命令 1") {
		t.Fatalf("live running summary header missing expected category counts:\n%s", frame)
	}
	if !strings.Contains(frame, "╭─ ⚙ bash") || !strings.Contains(frame, "$ go test ./internal/tui") || !strings.Contains(frame, "[复制]") {
		t.Fatalf("bash card missing rounded frame, highlighted command, or copy button:\n%s", frame)
	}
	if !strings.Contains(frame, "└ ● bash: go test ./internal/tui") {
		t.Fatalf("nested active tool subtask bar missing:\n%s", frame)
	}
}

func TestTwoTierStatusBarNoCrowdingAt80And110Cols(t *testing.T) {
	meta := statusTestMeta()
	meta.Model = "deepseek-v4.1-flash-1017"
	meta.ContextLength = 1000000
	meta.ContextTokens = 820000
	meta.ContextPct = 82
	meta.ThinkingEffort = config.ThinkingMedium
	meta.CostUSD = 0.0123
	sbLabel := "sb:" + security.SandboxStatusLabel()

	for _, w := range []int{110, 80} {
		m := NewModel(w, 24)
		m.AppendEntry(RoleUser, "", "hi")
		frame, _, _ := Render(m, meta)
		lines := strings.Split(StripANSI(frame), "\r\n")
		for i, l := range lines {
			if dw := DisplayWidth(l); dw > w {
				t.Fatalf("w=%d line %d overflow (%d>%d): %q", w, i+1, dw, w, l)
			}
		}
		// Top divider is 4th line from bottom (topRule, input, bottomRule, footer).
		topRule := lines[len(lines)-4]
		footer := lines[len(lines)-1]
		if !strings.Contains(topRule, "▸▸ build") || !strings.Contains(topRule, "medium") || !strings.Contains(topRule, "820k/1M (82%)") {
			t.Fatalf("w=%d top rule missing metadata badges: %q", w, topRule)
		}
		if w == 110 && !strings.Contains(topRule, "deepseek-v4.1-flash-1017") {
			t.Fatalf("w=%d top rule should show full model name: %q", w, topRule)
		}
		if !strings.Contains(footer, "? 快捷键") || !strings.Contains(footer, sbLabel) {
			t.Fatalf("w=%d footer must keep left hint and sandbox badge unchopped: %q", w, footer)
		}
		// Verify clickable HitRegions sit on the top rule row.
		topRuleRow := len(lines) - 3
		hasMode, hasModel, hasThink := false, false, false
		for _, r := range m.HitRegions {
			if r.Row != topRuleRow {
				continue
			}
			switch r.Kind {
			case HitStatusMode:
				hasMode = true
			case HitStatusModel:
				hasModel = true
			case HitStatusThinking:
				hasThink = true
			}
		}
		if !hasMode || !hasModel || !hasThink {
			t.Fatalf("w=%d missing clickable top-rule badge HitRegions: mode=%v model=%v think=%v", w, hasMode, hasModel, hasThink)
		}
	}
}
