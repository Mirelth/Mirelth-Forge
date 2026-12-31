package tui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

func TestUXPolishApprovalSafetyAndDebounce(t *testing.T) {
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: t.TempDir(), DataDir: t.TempDir()})
	eng, err := runtime.NewEngine(t.Context(), cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	m := NewModel(60, 20)
	reply := make(chan tools.ApprovalChoice, 1)
	m.Modal = &ApprovalState{
		Prompt: tools.ApprovalPrompt{
			ToolName:         "bash",
			Detail:           "rm -rf /tmp/something --very-long-dangerous-flag-that-must-wrap-cleanly",
			Preview:          "rm -rf /tmp/something --very-long-dangerous-flag-that-must-wrap-cleanly-end",
			Rule:             &security.ApprovalRule{Tool: "bash", Pattern: "rm *"},
			RiskLevel:        "irreversible",
			SuppressRemember: true,
		},
		Reply:    reply,
		OpenedAt: time.Now(),
	}
	var tc context.CancelFunc
	// Debounce blocks accidental y immediately after modal opens.
	handleKeyEvent(t.Context(), eng, m, KeyEvent{Kind: KeyRune, Rune: 'y'}, &tc, func(string) {}, func(string, string) {}, func() {}, func() {})
	if m.Modal == nil {
		t.Fatal("expected debounce to ignore immediate y key")
	}
	// Backdate OpenedAt past debounce: Enter must still NOT approve irreversible action.
	m.Modal.OpenedAt = time.Now().Add(-time.Second)
	handleKeyEvent(t.Context(), eng, m, KeyEvent{Kind: KeyEnter}, &tc, func(string) {}, func(string, string) {}, func() {}, func() {})
	if m.Modal == nil {
		t.Fatal("expected Enter not to approve irreversible action")
	}
	// Rendered approval box must wrap long command tail and hide [a]/[s].
	box := StripANSI(strings.Join(renderApprovalBox(m, 50, 12), "\n"))
	if !strings.Contains(box, "end") {
		t.Fatalf("expected wrapped command tail in approval box: %q", box)
	}
	if strings.Contains(box, "[s]") || strings.Contains(box, "本会话允许") {
		t.Fatalf("expected remember/persist hidden for irreversible prompt: %q", box)
	}
	// Explicit y approves.
	handleKeyEvent(t.Context(), eng, m, KeyEvent{Kind: KeyRune, Rune: 'y'}, &tc, func(string) {}, func(string, string) {}, func() {}, func() {})
	if m.Modal != nil {
		t.Fatal("expected explicit y to resolve modal")
	}
}

func TestUXPolishCJKWordJumpAtomicPasteAndShortTerminal(t *testing.T) {
	ed := NewInputEditor()
	ed.Set("你好世界，测试一下")
	ed.MoveWordLeft()
	if ed.Cursor() == 0 {
		t.Fatalf("expected CJK MoveWordLeft to stop at punctuation, got 0")
	}
	ed.Clear()
	folded, _ := ed.InsertLargePaste(strings.Repeat("line\n", 10))
	if !folded {
		t.Fatal("expected large paste to fold")
	}
	ed.Backspace()
	if ed.Len() != 0 {
		t.Fatalf("expected atomic Backspace to delete entire paste chip, left %q", ed.Text())
	}
	// Undo restores both chip and expansion map.
	if !ed.Undo() {
		t.Fatal("expected undo to succeed")
	}
	if !strings.Contains(ed.ResolveText(), "line\n") {
		t.Fatalf("expected undo to restore expandable paste chip, got %q", ed.ResolveText())
	}

	// Short terminal (18 rows) must keep prompt footer visible without slicing past h.
	m := NewModel(60, 18)
	m.Picker = &PickerState{
		Kind:       "ask_user",
		PlanReview: true,
		Title:      "Plan Review",
		Body:       strings.Split(strings.Repeat("step line\n", 30), "\n"),
		Items:      []PickerItem{{ID: "0", Label: "Approve"}, {ID: "1", Label: "Revise"}},
	}
	frame, _, _ := Render(m, HeaderMeta{Mode: config.ModePlan, Model: "claude-sonnet", ContextLength: 200000, SensitiveRoute: "ZDR", Tainted: true})
	plain := StripANSI(frame)
	if !strings.Contains(plain, "sb:") {
		t.Fatalf("expected status footer preserved on short terminal")
	}
	if !strings.Contains(plain, "[ZDR]") || !strings.Contains(plain, "[TAINTED]") {
		t.Fatalf("expected safety badges on status rule")
	}
}

func TestUXPolishMarkdownTableBoldAlignmentAndSetupValidate(t *testing.T) {
	lines := RenderMarkdown("| Name | Val |\n| --- | --- |\n| **bold** | ok |", 40)
	var borderWidths []int
	for _, l := range lines {
		p := StripANSI(l)
		if strings.Contains(p, "│") || strings.Contains(p, "┌") || strings.Contains(p, "└") {
			borderWidths = append(borderWidths, DisplayWidth(p))
		}
	}
	for i := 1; i < len(borderWidths); i++ {
		if borderWidths[i] != borderWidths[0] {
			t.Fatalf("table row width mismatch: %v\n%s", borderWidths, StripANSI(strings.Join(lines, "\n")))
		}
	}

	s := NewSetupState(config.Config{Provider: "openai", BaseURL: "https://api.openai.com/v1", Model: "gpt-4o", ContextLength: 128000}, true)
	if msg := s.Validate(); msg == "" {
		t.Fatal("expected remote provider without API key to fail validation")
	}
	s.APIKey = "sk-test"
	if msg := s.Validate(); msg != "" {
		t.Fatalf("expected valid setup with key, got %q", msg)
	}
}
