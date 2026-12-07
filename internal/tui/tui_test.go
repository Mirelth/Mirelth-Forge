package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

func TestWidthAndWrappingCJK(t *testing.T) {
	if got := DisplayWidth("\x1b[36m中文a\x1b[0m"); got != 5 {
		t.Fatalf("expected width 5 for 中文a, got %d", got)
	}
	wrapped := WrapText("\x1b[32m你好世界abc\x1b[0m", 6)
	if len(wrapped) < 2 {
		t.Fatalf("expected multi-line wrap for CJK, got %#v", wrapped)
	}
	for _, l := range wrapped {
		if DisplayWidth(l) > 6 {
			t.Fatalf("wrapped line exceeded max width 6: %q (w=%d)", l, DisplayWidth(l))
		}
	}
}

func TestInputEditorOperationsAndHistory(t *testing.T) {
	ed := NewInputEditor()
	ed.InsertString("hello")
	ed.MoveHome()
	ed.InsertString("say ")
	if ed.Text() != "say hello" || ed.Cursor() != 4 {
		t.Fatalf("unexpected text/cursor: %q %d", ed.Text(), ed.Cursor())
	}
	ed.MoveEnd()
	ed.MoveLeft()
	ed.KillToEnd()
	if ed.Text() != "say hell" {
		t.Fatalf("KillToEnd got %q", ed.Text())
	}
	ed.KillWordBack()
	if ed.Text() != "say " {
		t.Fatalf("KillWordBack got %q", ed.Text())
	}

	ed.PushHistory("/plan")
	ed.PushHistory("/build")
	ed.Clear()
	ed.InsertString("draft")
	if !ed.HistoryPrev() || ed.Text() != "/build" {
		t.Fatalf("HistoryPrev 1 got %q", ed.Text())
	}
	if !ed.HistoryPrev() || ed.Text() != "/plan" {
		t.Fatalf("HistoryPrev 2 got %q", ed.Text())
	}
	ed.HistoryNext()
	ed.HistoryNext()
	if ed.Text() != "draft" {
		t.Fatalf("HistoryNext back to draft got %q", ed.Text())
	}
}

func TestComputeCompletionsSlashAndAt(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "cmd"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "cmd", "main.go"), []byte("package main"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "shot.png"), []byte("png"), 0o644)

	ed := NewInputEditor()
	ed.Set("/tr")
	kind, items := ComputeCompletions(dir, ed)
	if kind != "slash" || len(items) == 0 || items[0].Insert != "/tree" {
		t.Fatalf("expected /tree completion, got kind=%s items=%+v", kind, items)
	}
	if !ed.ApplyCompletion(kind, items[0].Insert) || ed.Text() != "/tree " {
		t.Fatalf("ApplyCompletion slash got %q", ed.Text())
	}

	ed.Set("查看 @mai")
	kind, items = ComputeCompletions(dir, ed)
	if kind != "at" || len(items) == 0 || !strings.Contains(items[0].Insert, "main.go") {
		t.Fatalf("expected main.go completion, got kind=%s items=%+v", kind, items)
	}
	if !ed.ApplyCompletion(kind, items[0].Insert) || !strings.Contains(ed.Text(), "@cmd/main.go ") {
		t.Fatalf("ApplyCompletion @ got %q", ed.Text())
	}
}

func TestParseKeysUTF8ShiftTabPasteAndWheel(t *testing.T) {
	raw := []byte("\x1b[Z\x1b[200~hello\nworld\x1b[201~\x1b[<64;10;5M\x1b[<65;10;5M你")
	evs, rem := ParseKeys(raw)
	if len(rem) != 0 {
		t.Fatalf("unexpected leftover bytes: %v", rem)
	}
	if len(evs) != 5 {
		t.Fatalf("expected 5 key events, got %d (%+v)", len(evs), evs)
	}
	if evs[0].Kind != KeyShiftTab {
		t.Fatalf("expected ShiftTab, got %+v", evs[0])
	}
	if evs[1].Kind != KeyPaste || evs[1].Text != "hello\nworld" {
		t.Fatalf("expected paste, got %+v", evs[1])
	}
	if evs[2].Kind != KeyMouseWheelUp || evs[3].Kind != KeyMouseWheelDown {
		t.Fatalf("expected mouse wheel up/down, got %+v %+v", evs[2], evs[3])
	}
	if evs[4].Kind != KeyRune || evs[4].Rune != '你' {
		t.Fatalf("expected CJK rune 你, got %+v", evs[4])
	}
}

func TestRenderMarkdownAndFullScreenFrame(t *testing.T) {
	md := "# 标题\n- 条目 `code` **bold**\n```diff\n+added\n-removed\n```"
	lines := RenderMarkdown(md, 60)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "\x1b[32m+added") || !strings.Contains(joined, "\x1b[31m-removed") {
		t.Fatalf("diff code block coloring missing:\n%s", joined)
	}

	m := NewModel(90, 24)
	m.AppendEntry(RoleUser, "", "请重构引擎")
	m.AppendEntry(RoleThought, "", "line1\nline2")
	m.AppendEntry(RoleAssistant, "", "已完成 `engine.go` 修改。")
	m.Modal = &ApprovalState{
		Prompt: tools.ApprovalPrompt{
			ToolName: "edit_file",
			Detail:   "engine.go",
			Preview:  "+new line\n-old line",
		},
	}

	meta := HeaderMeta{
		Version:        "0.3.0",
		Provider:       "openai",
		BaseURL:        "https://api.openai.com/v1",
		HasAPIKey:      true,
		Model:          "gpt-4o",
		ContextLength:  128000,
		ThinkingEffort: config.ThinkingHigh,
		Mode:           config.ModeBuild,
		Branch:         "main",
		Snapshots:      2,
		Cwd:            "/repo",
	}
	frame, row, col := Render(m, meta)
	plain := StripANSI(frame)
	if !strings.Contains(plain, "Mirelth-Synth v8.0") {
		t.Fatalf("missing Synth attribution in header: %s", plain)
	}
	if !strings.Contains(plain, "high · 128k") {
		t.Fatalf("missing thinking/context badge in footer: %s", plain)
	}
	if !strings.Contains(plain, "思考过程（2 行，按 Ctrl+T 展开）") {
		t.Fatalf("thought folding indicator missing when ShowThoughts=false: %s", plain)
	}
	if !strings.Contains(plain, "需要授权：edit_file engine.go") {
		t.Fatalf("approval modal missing: %s", plain)
	}
	if row < 1 || row > 24 || col < 1 || col > 90 {
		t.Fatalf("cursor out of bounds: row=%d col=%d", row, col)
	}

	m.ToggleThoughts()
	frame2, _, _ := Render(m, meta)
	if !strings.Contains(StripANSI(frame2), "line2") {
		t.Fatalf("thought body missing after ToggleThoughts")
	}
}

func TestStartupAnimationAndSetupWizard(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "openai", DataDir: dir, Cwd: dir})
	m := NewModel(100, 32)
	m.IntroActive = true
	m.IntroFrame = 3
	meta := HeaderMeta{
		Version:        "0.3.0",
		Provider:       cfg.Provider,
		BaseURL:        cfg.BaseURL,
		Model:          cfg.Model,
		ContextLength:  cfg.ContextLength,
		ThinkingEffort: cfg.ThinkingEffort,
		Mode:           cfg.Mode,
		Branch:         "main",
		Cwd:            dir,
	}

	// Startup animation frame renders TrueColor blocks and init spinner
	animFrame, _, _ := Render(m, meta)
	if !strings.Contains(animFrame, "\x1b[38;2;") || !strings.Contains(StripANSI(animFrame), "██") {
		t.Fatalf("expected TrueColor pixel logo in splash frame")
	}

	// Setup wizard modal interaction: switch provider -> enter API key -> context -> thinking -> save
	m.IntroActive = false
	m.Setup = NewSetupState(cfg, true)
	m.Setup.HandleKey(KeyEvent{Kind: KeyRight}, dir) // openai -> anthropic
	if m.Setup.ProviderName() != "anthropic" || !strings.Contains(m.Setup.BaseURL, "anthropic") {
		t.Fatalf("provider switch failed: %s %s", m.Setup.ProviderName(), m.Setup.BaseURL)
	}
	m.Setup.Focus = setupFieldAPIKey
	m.Setup.HandleKey(KeyEvent{Kind: KeyPaste, Text: "sk-ant-test-9876"}, dir)
	m.Setup.Focus = setupFieldContext
	m.Setup.HandleKey(KeyEvent{Kind: KeyRight}, dir) // 128k -> 200k
	m.Setup.Focus = setupFieldThinking
	m.Setup.HandleKey(KeyEvent{Kind: KeyRight}, dir) // medium -> high

	setupFrame, _, _ := Render(m, meta)
	plainSetup := StripANSI(setupFrame)
	if !strings.Contains(plainSetup, "首次环境配置引导") || !strings.Contains(plainSetup, "sk-••••••••9876") || !strings.Contains(plainSetup, "200k") {
		t.Fatalf("setup modal rendering missing expected fields:\n%s", plainSetup)
	}

	m.Setup.Focus = setupFieldConfirm
	saved, closed := m.Setup.HandleKey(KeyEvent{Kind: KeyEnter}, dir)
	if !saved || !closed {
		t.Fatalf("expected setup wizard confirm to save & close, got saved=%v closed=%v err=%s", saved, closed, m.Setup.ErrMsg)
	}
	next := m.Setup.BuildConfig(cfg)
	if next.Provider != "anthropic" || next.APIKey != "sk-ant-test-9876" || next.ContextLength != 200000 || next.ThinkingEffort != config.ThinkingHigh {
		t.Fatalf("unexpected built config: %+v", next)
	}

	// Live team panel renders worker statuses and worktree tags
	m.Setup = nil
	m.ShowTeamPanel = true
	m.Team = &team.BoardSnapshot{
		TeamID: "team-1",
		Kind:   "team",
		Goal:   "实现缓存层",
		Status: team.StatusRunning,
		Workers: []team.WorkerState{
			{Name: "explorer-1", Role: "explorer", Model: "gpt-4o", ReadOnly: true, Status: team.StatusCompleted, Summary: "定位存储入口"},
			{Name: "coder-1", Role: "coder", Model: "gpt-4o", ReadOnly: false, WorktreePath: "/tmp/wt", Status: team.StatusRunning, Task: "编写缓存"},
		},
	}
	teamFrame, _, _ := Render(m, meta)
	plainTeam := StripANSI(teamFrame)
	if !strings.Contains(plainTeam, "1/2 完成") || !strings.Contains(plainTeam, "coder·wt") || !strings.Contains(plainTeam, "explorer-1") {
		t.Fatalf("team panel missing expected info:\n%s", plainTeam)
	}
}

func TestMultilineInputHighlightTableAndNewKeys(t *testing.T) {
	// 1. Multiline editor line/column movement
	ed := NewInputEditor()
	ed.InsertString("line1")
	ed.InsertNewline()
	ed.InsertString("line22")
	if ed.LineCount() != 2 {
		t.Fatalf("expected 2 lines, got %d", ed.LineCount())
	}
	if l, c := ed.CursorLineCol(); l != 1 || c != 6 {
		t.Fatalf("expected cursor (1,6), got (%d,%d)", l, c)
	}
	if !ed.MoveLineUp() {
		t.Fatal("MoveLineUp should succeed")
	}
	if l, c := ed.CursorLineCol(); l != 0 || c != 5 {
		t.Fatalf("expected clamped cursor (0,5) on line1, got (%d,%d)", l, c)
	}
	if !ed.MoveLineDown() {
		t.Fatal("MoveLineDown should succeed")
	}

	// 2. New keys: Shift+Enter (CSI u), Alt+Enter, Ctrl+V, Ctrl+X, Alt+M
	evs, rem := ParseKeys([]byte("\x1b[13;2u\x1b\n\x16\x18\x1bm"))
	if len(rem) != 0 || len(evs) != 5 {
		t.Fatalf("expected 5 new key events, got len=%d rem=%v evs=%+v", len(evs), rem, evs)
	}
	if evs[0].Kind != KeyNewline || evs[1].Kind != KeyNewline || evs[2].Kind != KeyCtrlV || evs[3].Kind != KeyCtrlX || evs[4].Kind != KeyAltM {
		t.Fatalf("unexpected parsed key kinds: %+v", evs)
	}

	// 3. Multi-language syntax highlight + Markdown table rendering
	md := "```go\nfunc main() {\n\treturn \"ok\" // comment\n}\n```\n\n| 模块 | 状态 |\n| --- | --- |\n| LSP | 就绪 |\n"
	lines := RenderMarkdown(md, 70)
	joined := strings.Join(lines, "\n")
	plain := StripANSI(joined)
	if !strings.Contains(joined, "\x1b[38;2;198;120;221mfunc") || !strings.Contains(joined, "\x1b[38;2;152;195;121m\"ok\"") {
		t.Fatalf("expected Go syntax highlighting ANSI codes, got:\n%s", joined)
	}
	if !strings.Contains(plain, "┌") || !strings.Contains(plain, "│ LSP") || !strings.Contains(plain, "就绪") {
		t.Fatalf("expected Unicode bordered Markdown table, got:\n%s", plain)
	}
}
