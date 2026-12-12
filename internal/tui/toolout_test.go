package tui

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFoldToolOutputKeepsHeadAndTail(t *testing.T) {
	lines := make([]string, 20)
	for i := range lines {
		lines[i] = fmt.Sprintf("line%02d", i)
	}
	folded := FoldToolOutput(lines, 4, 4)
	if folded.Omitted != 12 {
		t.Fatalf("expected 12 omitted lines, got %d", folded.Omitted)
	}
	if len(folded.Head) != 4 || folded.Head[0] != "line00" || folded.Head[3] != "line03" {
		t.Fatalf("unexpected head: %#v", folded.Head)
	}
	if len(folded.Tail) != 4 || folded.Tail[0] != "line16" || folded.Tail[3] != "line19" {
		t.Fatalf("unexpected tail: %#v", folded.Tail)
	}

	short := FoldToolOutput(lines[:8], 4, 4)
	if short.Omitted != 0 || len(short.Head) != 8 || len(short.Tail) != 0 {
		t.Fatalf("short body must be returned unchanged: %#v", short)
	}
}

func TestFoldStyledLinesFoldsThenCaps(t *testing.T) {
	lines := make([]string, 30)
	for i := range lines {
		lines[i] = fmt.Sprintf("entry-%02d", i)
	}
	folded := StripANSI(strings.Join(foldStyledLines(lines, 60, false), "\n"))
	if !strings.Contains(folded, "已折叠 22 行") {
		t.Fatalf("expected folded marker with omitted count:\n%s", folded)
	}
	if !strings.Contains(folded, "entry-00") || !strings.Contains(folded, "entry-29") {
		t.Fatalf("folded output must keep head and tail:\n%s", folded)
	}
	if strings.Contains(folded, "entry-15") {
		t.Fatalf("folded output must hide the middle:\n%s", folded)
	}

	many := make([]string, toolExpandedMaxLines+5)
	for i := range many {
		many[i] = fmt.Sprintf("row-%03d", i)
	}
	expanded := StripANSI(strings.Join(foldStyledLines(many, 60, true), "\n"))
	if !strings.Contains(expanded, "其余 5 行未显示") {
		t.Fatalf("expanded output must report the cap:\n%s", expanded)
	}
	if strings.Contains(expanded, fmt.Sprintf("row-%03d", toolExpandedMaxLines)) {
		t.Fatal("expanded output exceeded the line cap")
	}
}

func TestToolOutputSummaryCountsLinesAndDiffStats(t *testing.T) {
	body := "--- a/x.go\n+++ b/x.go\n@@ -1,2 +1,3 @@\n-old\n+new\n+extra\n ctx\n"
	summary := StripANSI(ToolOutputSummary(body))
	if !strings.Contains(summary, "7 行") {
		t.Fatalf("summary must include the line count: %q", summary)
	}
	if !strings.Contains(summary, "+2") || !strings.Contains(summary, "−1") {
		t.Fatalf("diff summary must include +/- stats: %q", summary)
	}
	if summary := ToolOutputSummary(""); summary != "" {
		t.Fatalf("empty body must have no summary, got %q", summary)
	}
}

func TestClampToolBodyPreservesHeadTailAndUTF8(t *testing.T) {
	body := strings.Repeat("a", 200) + strings.Repeat("中", 30000)
	clamped := ClampToolBody(body)
	if !utf8.ValidString(clamped) {
		t.Fatal("clamped body must remain valid UTF-8")
	}
	if len(clamped) > toolBodyMaxBytes+128 {
		t.Fatalf("clamped body too large: %d bytes", len(clamped))
	}
	if !strings.HasPrefix(clamped, "aaaa") || !strings.HasSuffix(clamped, "中") {
		t.Fatal("clamped body must keep its head and tail")
	}
	if !strings.Contains(clamped, "中间内容已省略") {
		t.Fatal("clamped body must explain the elision")
	}
	if small := ClampToolBody("tiny"); small != "tiny" {
		t.Fatalf("small body must be untouched, got %q", small)
	}
}

func TestFinalizeLiveToolsMarksIncomplete(t *testing.T) {
	m := NewModel(100, 30)
	m.AppendToolCall("bash")
	m.AppendToolLine("partial output")

	m.FinalizeLiveTools()
	e := m.Entries[0]
	if e.Live {
		t.Fatal("finalize must clear the live flag")
	}
	if !e.Incomplete {
		t.Fatal("a turn that ends without a result must mark the entry incomplete")
	}
	if e.Body != "partial output" {
		t.Fatalf("finalize must keep the streamed preview, got %q", e.Body)
	}

	m.FinalizeLiveTools()
	if !m.Entries[0].Incomplete {
		t.Fatal("finalizing twice must be idempotent")
	}
}

func TestAppendToolCallFinalizesPreviousLiveEntry(t *testing.T) {
	m := NewModel(100, 30)
	m.AppendToolCall("bash")
	m.AppendToolLine("first tool preview")
	m.AppendToolCall("grep")

	if len(m.Entries) != 2 {
		t.Fatalf("expected two tool entries, got %d", len(m.Entries))
	}
	if m.Entries[0].Live || !m.Entries[0].Incomplete {
		t.Fatalf("previous live entry must be closed as incomplete: %+v", m.Entries[0])
	}
	if !m.Entries[1].Live {
		t.Fatal("the new tool entry must be live")
	}
}

func TestAppendToolResultEmptyKeepsPreview(t *testing.T) {
	m := NewModel(100, 30)
	m.AppendToolCall("bash")
	m.AppendToolLine("streamed preview")
	m.AppendToolResult("")

	e := m.Entries[0]
	if e.Body != "streamed preview" {
		t.Fatalf("empty result must not erase the live preview, got %q", e.Body)
	}
	if e.Live || e.Incomplete {
		t.Fatalf("empty result still completes the entry: %+v", e)
	}
}

func TestAppendToolResultEmptyWithoutEntryIsNoop(t *testing.T) {
	m := NewModel(100, 30)
	m.AppendToolResult("")
	m.AppendToolResult("\n\n")
	if len(m.Entries) != 0 {
		t.Fatalf("empty result without a tool entry must not add an entry, got %+v", m.Entries)
	}
}

func TestModelToolEntryLifecycle(t *testing.T) {
	m := NewModel(100, 30)
	m.AppendToolCall("bash")
	m.AppendToolLine("first")
	m.AppendToolLine("second")
	if len(m.Entries) != 1 || !m.Entries[0].Live || m.Entries[0].Body != "first\nsecond" {
		t.Fatalf("live tool entry not built correctly: %+v", m.Entries)
	}
	m.AppendToolResult("final result")
	if m.Entries[0].Live || m.Entries[0].Body != "final result" {
		t.Fatalf("result must replace the live preview: %+v", m.Entries[0])
	}

	long := strings.Repeat("x\n", 30)
	m.AppendToolCall("grep")
	m.AppendToolResult(long)
	if got := m.FoldableToolOutputs(); got != 1 {
		t.Fatalf("expected one foldable tool output, got %d", got)
	}
	m.ToggleToolOutput()
	if !m.ShowToolOutput {
		t.Fatal("Ctrl+O toggle must expand tool output")
	}
	if !strings.Contains(m.StatusNote, "展开") {
		t.Fatalf("toggle must set a clear status note: %q", m.StatusNote)
	}
	m.ToggleToolOutput()
	if m.ShowToolOutput {
		t.Fatal("second toggle must fold tool output again")
	}
}
