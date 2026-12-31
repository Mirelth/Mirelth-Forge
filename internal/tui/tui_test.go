package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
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
	ed.MoveLineHome()
	ed.InsertString("say ")
	if ed.Text() != "say hello" || ed.Cursor() != 4 {
		t.Fatalf("unexpected text/cursor: %q %d", ed.Text(), ed.Cursor())
	}
	ed.MoveLineEnd()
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

	var hasColony, hasSwarm bool
	for _, item := range SlashCatalog {
		if item.Insert == "/colony" {
			hasColony = true
		}
		if item.Insert == "/swarm" {
			hasSwarm = true
		}
	}
	if !hasColony || hasSwarm {
		t.Fatalf("SlashCatalog must advertise /colony and omit /swarm: hasColony=%v hasSwarm=%v", hasColony, hasSwarm)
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
	if !strings.Contains(plain, "思考过程（2 行，点击或按 Ctrl+T 展开）") {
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
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	animFrame, _, _ := Render(m, meta)
	if !strings.Contains(animFrame, "\x1b[38;2;") || !strings.ContainsAny(StripANSI(animFrame), "▀▄█") {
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

func TestHandleKeyEventInteractiveFlows(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Yes: true})
	eng, err := runtime.NewEngine(ctx, cfg, runtime.EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	m := NewModel(100, 30)
	var turnCancel context.CancelFunc
	var started []string
	startTurn := func(p string) { started = append(started, p) }
	startAsync := func(_, _ string) {}
	refreshComp := func() {
		kind, items := ComputeCompletions(eng.Cfg.Cwd, m.Input)
		m.SetCompletions(kind, items)
	}
	refreshBanner := func() {}

	// 1. Ctrl+P / Shift+Tab cycle Build -> Plan -> Ask, Ctrl+T toggles thinking, Ctrl+F toggles DeferTools
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyCtrlP}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
	if eng.Cfg.Mode != config.ModePlan {
		t.Fatalf("expected Plan mode after Ctrl+P, got %s", eng.Cfg.Mode)
	}
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyShiftTab}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
	if eng.Cfg.Mode != config.ModeAsk {
		t.Fatalf("expected Ask mode after Shift+Tab from Plan, got %s", eng.Cfg.Mode)
	}
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyCtrlT}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
	if !m.ShowThoughts {
		t.Fatal("expected ShowThoughts=true after Ctrl+T")
	}
	origDefer := eng.Cfg.DeferTools
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyCtrlF}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
	if eng.Cfg.DeferTools == origDefer {
		t.Fatal("expected Ctrl+F to toggle DeferTools")
	}
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyCtrlF}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
	if eng.Cfg.DeferTools != origDefer {
		t.Fatal("expected second Ctrl+F to restore DeferTools")
	}

	// 2. Typing slash command opens completion popup; Enter accepts completion, second Enter runs /help
	for _, r := range "/help" {
		handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyRune, Rune: r}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
	}
	if m.CompOpen {
		handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyEnter}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
	}
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyEnter}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
	if len(m.Entries) == 0 {
		t.Fatal("expected /help notice entry")
	}
	m.Input.Set("/clear")
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyEnter}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
	if len(m.Entries) != 0 {
		t.Fatalf("expected transcript cleared, got %d entries", len(m.Entries))
	}

	// 3. Mid-turn steering while streaming
	m.Streaming = true
	m.Input.Set("改用并发方案")
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyEnter}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
	steers := eng.DrainPendingSteer()
	if len(steers) != 1 || steers[0] != "改用并发方案" {
		t.Fatalf("expected queued mid-turn steer, got %#v", steers)
	}
	m.Streaming = false

	// 4. Normal prompt triggers startTurn
	m.Input.Set("解释入口")
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyEnter}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
	if len(started) != 1 || started[0] != "解释入口" {
		t.Fatalf("expected startTurn called with prompt, got %#v", started)
	}

	// 5. Approval modal: scroll + y/n/a/s/Esc
	for _, tc := range []struct {
		key  KeyEvent
		want tools.ApprovalChoice
	}{
		{KeyEvent{Kind: KeyRune, Rune: 'y'}, tools.ChoiceYes},
		{KeyEvent{Kind: KeyRune, Rune: 'n'}, tools.ChoiceNo},
		{KeyEvent{Kind: KeyRune, Rune: 'a'}, tools.ChoiceAlways},
		{KeyEvent{Kind: KeyRune, Rune: 's'}, tools.ChoicePersist},
		{KeyEvent{Kind: KeyEsc}, tools.ChoiceNo},
	} {
		reply := make(chan tools.ApprovalChoice, 1)
		m.Modal = &ApprovalState{
			Prompt: tools.ApprovalPrompt{ToolName: "write_file", Detail: "a.go", Preview: "+line", Rule: &security.ApprovalRule{Tool: "write_file", Pattern: "a.go"}},
			Reply:  reply,
		}
		handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyDown}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
		handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyUp}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
		handleKeyEvent(ctx, eng, m, tc.key, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
		if got := <-reply; got != tc.want || m.Modal != nil {
			t.Fatalf("approval key %+v: got %s modal=%v, want %s", tc.key, got, m.Modal, tc.want)
		}
	}

	// 6. Setup modal open (Ctrl+G) and cancel (Ctrl+C)
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyCtrlG}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
	if m.Setup == nil {
		t.Fatal("expected Setup modal after Ctrl+G")
	}
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyCtrlC}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
	if m.Setup != nil {
		t.Fatal("expected Setup modal closed after Ctrl+C")
	}

	// 7. Tree picker (/tree) -> fork ('f')
	eng.Tree.Append("user", "u1", "", 0)
	eng.Tree.Append("assistant", "a1", "", 0)
	m.Input.Set("/tree")
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyEnter}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
	if m.Picker == nil || m.Picker.Kind != "tree" || len(m.Picker.Items) != 2 {
		t.Fatalf("expected tree picker with 2 nodes, got %+v", m.Picker)
	}
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyRune, Rune: 'f'}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner)
	if m.Picker != nil || !strings.HasPrefix(eng.Tree.Branch(), "fork-") {
		t.Fatalf("expected forked branch after 'f', got branch=%q picker=%v", eng.Tree.Branch(), m.Picker)
	}

	// 8. Double Ctrl+C exits cleanly
	if quit := handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyCtrlC}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner); quit {
		t.Fatal("single Ctrl+C must not quit immediately")
	}
	if quit := handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyCtrlC}, &turnCancel, startTurn, startAsync, refreshComp, refreshBanner); !quit {
		t.Fatal("second Ctrl+C within 1.5s should quit")
	}
}

func TestInputEditorLineHomeEnd(t *testing.T) {
	ed := NewInputEditor()
	ed.InsertString("first line")
	ed.InsertNewline()
	ed.InsertString("second line")
	if l, c := ed.CursorLineCol(); l != 1 || c != 11 {
		t.Fatalf("expected cursor (1,11), got (%d,%d)", l, c)
	}
	if !ed.MoveLineHome() {
		t.Fatal("MoveLineHome should move within the line")
	}
	if l, c := ed.CursorLineCol(); l != 1 || c != 0 {
		t.Fatalf("expected cursor (1,0) after MoveLineHome, got (%d,%d)", l, c)
	}
	if ed.MoveLineHome() {
		t.Fatal("MoveLineHome at line start must report no movement")
	}
	if !ed.MoveLineEnd() {
		t.Fatal("MoveLineEnd should move within the line")
	}
	if l, c := ed.CursorLineCol(); l != 1 || c != 11 {
		t.Fatalf("expected cursor (1,11) after MoveLineEnd, got (%d,%d)", l, c)
	}
	if ed.MoveLineEnd() {
		t.Fatal("MoveLineEnd at line end must report no movement")
	}
	// The cursor never crosses the newline that ends the current line.
	ed.MoveLineUp()
	ed.MoveLineEnd()
	if l, c := ed.CursorLineCol(); l != 0 || c != 10 {
		t.Fatalf("expected cursor (0,10) on first line, got (%d,%d)", l, c)
	}
	if ed.Cursor() != 10 {
		t.Fatalf("MoveLineEnd must stop before the newline, cursor=%d", ed.Cursor())
	}
}

func TestStripSGRKeepsCursorCodes(t *testing.T) {
	in := "\x1b[38;2;255;0;0mred\x1b[0m \x1b[?25l\x1b[2;3H"
	got := StripSGR(in)
	if strings.Contains(got, "255;0;0") || strings.Contains(got, "[0m") {
		t.Fatalf("SGR not stripped: %q", got)
	}
	if !strings.Contains(got, "\x1b[?25l") || !strings.Contains(got, "\x1b[2;3H") {
		t.Fatalf("cursor/erase codes must survive: %q", got)
	}
	if !strings.Contains(got, "red") {
		t.Fatalf("text lost: %q", got)
	}
}

func TestCompletionPopupAcceptsOnSpace(t *testing.T) {
	m := NewModel(80, 24)
	m.Input.InsertString("/he")
	m.SetCompletions("slash", []CompletionItem{{Insert: "/help", Label: "/help"}})
	if !m.CompOpen {
		t.Fatal("expected completion popup open")
	}
	var turnCancel context.CancelFunc
	handleKeyEvent(context.Background(), nil, m, KeyEvent{Kind: KeyRune, Rune: ' '}, &turnCancel, nil, nil, nil, nil)
	if m.CompOpen {
		t.Fatal("expected Space to accept and close completion popup")
	}
	if got := m.Input.Text(); got != "/help " {
		t.Fatalf("input after Space completion = %q, want %q", got, "/help ")
	}
}

func TestEntryRenderCacheHitAndInvalidation(t *testing.T) {
	m := NewModel(80, 24)
	m.IntroActive = false
	m.AppendEntry(RoleAssistant, "", "hello **world**")
	meta := HeaderMeta{Provider: "demo", Model: "synth-demo", Cwd: t.TempDir()}

	_, _, _ = Render(m, meta)
	if len(m.Entries[0].cachedTLines) == 0 || m.Entries[0].cachedW != 78 {
		t.Fatalf("expected entry cache populated, got len=%d w=%d", len(m.Entries[0].cachedTLines), m.Entries[0].cachedW)
	}
	firstSlice := &m.Entries[0].cachedTLines[0]
	_, _, _ = Render(m, meta)
	if &m.Entries[0].cachedTLines[0] != firstSlice {
		t.Fatal("expected second Render at same width/flags to reuse cachedTLines slice")
	}

	m.Width = 100
	_, _, _ = Render(m, meta)
	if m.Entries[0].cachedW != 98 {
		t.Fatalf("expected cache width updated to 98, got %d", m.Entries[0].cachedW)
	}
}

func TestSlashCompletionSearchNavigationAndConfirm(t *testing.T) {
	ctx := context.Background()
	cwd := t.TempDir()
	cfg := config.Config{
		Provider:       "demo",
		Model:          "synth-demo",
		Cwd:            cwd,
		DataDir:        t.TempDir(),
		Mode:           config.ModeBuild,
		MaxTurns:       4,
		ContextLength:  128000,
		ThinkingEffort: config.ThinkingMedium,
	}
	eng, err := runtime.NewEngine(ctx, cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	m := NewModel(100, 30)
	var turnCancel context.CancelFunc
	refreshComp := func() {
		kind, items := ComputeCompletions(cwd, m.Input)
		m.SetCompletions(kind, items)
	}
	refreshBanner := func() {}
	sendKey := func(k KeyEvent) {
		handleKeyEvent(ctx, eng, m, k, &turnCancel, nil, nil, refreshComp, refreshBanner)
	}
	containsInsert := func(items []CompletionItem, want string) bool {
		for _, it := range items {
			if it.Insert == want {
				return true
			}
		}
		return false
	}

	// 1. Prefix filtering: /th -> /thinking and /theme (not /colony)
	m.Input.Set("/th")
	refreshComp()
	if !m.CompOpen || !containsInsert(m.CompItems, "/thinking") || !containsInsert(m.CompItems, "/theme") {
		t.Fatalf("expected /thinking and /theme for /th, got %#v", m.CompItems)
	}
	if containsInsert(m.CompItems, "/colony") {
		t.Fatalf("did not expect /colony for /th, got %#v", m.CompItems)
	}

	// 2. Substring & Chinese description search
	m.Input.Set("/ants")
	refreshComp()
	if !containsInsert(m.CompItems, "/ants") || !containsInsert(m.CompItems, "/colony") {
		t.Fatalf("expected /ants and /colony for /ants, got %#v", m.CompItems)
	}
	m.Input.Set("/trust")
	refreshComp()
	for _, want := range []string{"/mcp-trust", "/hooks-trust", "/wasm-trust"} {
		if !containsInsert(m.CompItems, want) {
			t.Fatalf("expected %s for /trust, got %#v", want, m.CompItems)
		}
	}
	m.Input.Set("/蚁群")
	refreshComp()
	if !containsInsert(m.CompItems, "/colony") {
		t.Fatalf("expected /colony for Chinese query /蚁群, got %#v", m.CompItems)
	}

	// 3. Full catalog & sliding-window navigation via Up/Down/Left/Right
	m.Input.Set("/")
	refreshComp()
	total := len(m.CompItems)
	if total <= 8 {
		t.Fatalf("expected all slash commands (>8) for '/', got %d", total)
	}
	for i := 0; i < 10; i++ {
		sendKey(KeyEvent{Kind: KeyDown})
	}
	if m.CompIdx != 10 {
		t.Fatalf("expected CompIdx=10 after 10 KeyDown, got %d", m.CompIdx)
	}
	sendKey(KeyEvent{Kind: KeyRight})
	if m.CompIdx != 11 {
		t.Fatalf("expected CompIdx=11 after KeyRight, got %d", m.CompIdx)
	}
	scrolled := strings.Join(renderCompletionPopup(m, 100), "\n")
	if !strings.Contains(StripANSI(scrolled), fmt.Sprintf("12/%d", total)) {
		t.Fatalf("expected header position 12/%d, got:\n%s", total, StripANSI(scrolled))
	}
	if !strings.Contains(StripANSI(scrolled), m.CompItems[11].Insert) {
		t.Fatalf("expected scrolled window to include selected item %s, got:\n%s", m.CompItems[11].Insert, StripANSI(scrolled))
	}
	sendKey(KeyEvent{Kind: KeyUp})
	sendKey(KeyEvent{Kind: KeyLeft})
	if m.CompIdx != 9 {
		t.Fatalf("expected CompIdx=9 after KeyUp+KeyLeft, got %d", m.CompIdx)
	}

	// 4. Single Enter executes zero-arg /help immediately; arg-taking /thinking fills without executing
	m.Entries = nil
	m.Input.Set("/hel")
	refreshComp()
	sendKey(KeyEvent{Kind: KeyEnter})
	if len(m.Entries) == 0 {
		t.Fatal("expected single Enter on zero-arg /help completion to execute immediately")
	}
	if m.Input.Text() != "" {
		t.Fatalf("expected input cleared after /help execution, got %q", m.Input.Text())
	}

	// /thinking opens picker immediately on single Enter; arg-taking /debate fills without executing
	m.Input.Set("/thinkin")
	refreshComp()
	sendKey(KeyEvent{Kind: KeyEnter})
	if m.Picker == nil || m.Picker.Kind != "thinking" {
		t.Fatalf("expected /thinking completion Enter to open thinking picker, got %+v", m.Picker)
	}
	sendKey(KeyEvent{Kind: KeyEsc})

	entriesBefore := len(m.Entries)
	m.Input.Set("/debat")
	refreshComp()
	sendKey(KeyEvent{Kind: KeyEnter})
	if m.Input.Text() != "/debate " {
		t.Fatalf("expected arg-taking /debate completion to fill input, got %q", m.Input.Text())
	}
	if len(m.Entries) != entriesBefore {
		t.Fatal("expected arg-taking /debate completion not to execute on first Enter")
	}

	// 5. CJK/ASCII column alignment in rendered popup
	m.SetCompletions("slash", []CompletionItem{
		{Insert: "/help", Label: "/help", Detail: "帮助信息"},
		{Insert: "/thinking", Label: "/thinking <级别>", Detail: "切换思考强度"},
	})
	rows := renderCompletionPopup(m, 90)
	if len(rows) != 3 {
		t.Fatalf("expected header + 2 rows, got %d", len(rows))
	}
	plain1 := StripANSI(rows[1])
	plain2 := StripANSI(rows[2])
	col1 := DisplayWidth(plain1[:strings.Index(plain1, "帮助信息")])
	col2 := DisplayWidth(plain2[:strings.Index(plain2, "切换思考强度")])
	if col1 != col2 {
		t.Fatalf("expected aligned detail column, got col1=%d (%q) col2=%d (%q)", col1, plain1, col2, plain2)
	}
}

func TestAllKeybindingsParseAndDispatch(t *testing.T) {
	ctx := context.Background()
	cwd := t.TempDir()
	cfg := config.Config{
		Provider:       "demo",
		Model:          "synth-demo",
		Cwd:            cwd,
		DataDir:        t.TempDir(),
		Mode:           config.ModeBuild,
		MaxTurns:       4,
		ContextLength:  128000,
		ThinkingEffort: config.ThinkingMedium,
	}
	eng, err := runtime.NewEngine(ctx, cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	m := NewModel(100, 30)
	var turnCancel context.CancelFunc
	refreshComp := func() {
		kind, items := ComputeCompletions(cwd, m.Input)
		m.SetCompletions(kind, items)
	}
	refreshBanner := func() {}
	sendRaw := func(raw string) bool {
		evs, rem := ParseKeys([]byte(raw))
		if len(rem) != 0 || len(evs) == 0 {
			t.Fatalf("ParseKeys(%q) got evs=%+v rem=%q", raw, evs, rem)
		}
		quit := false
		for _, k := range evs {
			if handleKeyEvent(ctx, eng, m, k, &turnCancel, nil, nil, refreshComp, refreshBanner) {
				quit = true
			}
		}
		return quit
	}

	// ? opens shortcut cheat-sheet when input is empty
	sendRaw("?")
	if len(m.Entries) == 0 || !strings.Contains(m.Entries[len(m.Entries)-1].Body, "Ctrl+F") {
		t.Fatalf("expected '?' to append shortcut cheat-sheet, got %+v", m.Entries)
	}

	// Ctrl+G opens setup wizard, Esc closes it
	sendRaw("\x07")
	if m.Setup == nil {
		t.Fatal("expected Ctrl+G to open setup wizard")
	}
	sendRaw("\x1b")
	if m.Setup != nil {
		t.Fatal("expected Esc to close setup wizard")
	}

	// Ctrl+F toggles DeferTools
	origDefer := eng.Cfg.DeferTools
	sendRaw("\x06")
	if eng.Cfg.DeferTools == origDefer {
		t.Fatal("expected Ctrl+F to toggle DeferTools")
	}
	sendRaw("\x06")
	if eng.Cfg.DeferTools != origDefer {
		t.Fatal("expected second Ctrl+F to restore DeferTools")
	}

	// Ctrl+P and Shift+Tab cycle Build -> Plan -> Ask
	sendRaw("\x10")
	if m.Mode != config.ModePlan {
		t.Fatalf("expected Ctrl+P to enter Plan mode, got %s", m.Mode)
	}
	sendRaw("\x1b[Z")
	if m.Mode != config.ModeAsk {
		t.Fatalf("expected Shift+Tab from Plan to enter Ask mode, got %s", m.Mode)
	}

	// Ctrl+T toggles thoughts; Ctrl+O toggles tool outputs
	sendRaw("\x14")
	if !m.ShowThoughts {
		t.Fatal("expected Ctrl+T to enable ShowThoughts")
	}
	sendRaw("\x0f")
	if !m.ShowToolOutput {
		t.Fatal("expected Ctrl+O to enable ShowToolOutput")
	}

	// Ctrl+L clears transcript
	sendRaw("\x0c")
	if len(m.Entries) != 0 {
		t.Fatalf("expected Ctrl+L to clear transcript, got %d entries", len(m.Entries))
	}

	// Alt+M toggles mouse capture
	origMouse := m.MouseCapture
	sendRaw("\x1bm")
	if m.MouseCapture == origMouse {
		t.Fatal("expected Alt+M to toggle MouseCapture")
	}

	// PgUp / PgDn scroll transcript offset
	sendRaw("\x1b[5~")
	if m.ScrollOffset != 5 {
		t.Fatalf("expected PgUp ScrollOffset=5, got %d", m.ScrollOffset)
	}
	sendRaw("\x1b[6~")
	if m.ScrollOffset != 0 {
		t.Fatalf("expected PgDn ScrollOffset=0, got %d", m.ScrollOffset)
	}

	// Shift+Enter (CSI u) and Alt+Enter insert newlines
	sendRaw("a")
	sendRaw("\x1b[13;2u")
	sendRaw("b")
	sendRaw("\x1b\r")
	sendRaw("c")
	if got := m.Input.Text(); got != "a\nb\nc" {
		t.Fatalf("expected multiline input 'a\\nb\\nc', got %q", got)
	}

	// Line editing: Ctrl+A, Ctrl+K, Ctrl+E, Ctrl+W, Ctrl+U
	m.Input.Set("one two three")
	sendRaw("\x01") // Ctrl+A -> start
	if m.Input.Cursor() != 0 {
		t.Fatalf("expected Ctrl+A cursor=0, got %d", m.Input.Cursor())
	}
	sendRaw("\x05") // Ctrl+E -> end
	if m.Input.Cursor() != m.Input.Len() {
		t.Fatalf("expected Ctrl+E cursor at end, got %d", m.Input.Cursor())
	}
	sendRaw("\x17") // Ctrl+W -> delete "three"
	if got := m.Input.Text(); got != "one two " {
		t.Fatalf("expected Ctrl+W -> 'one two ', got %q", got)
	}
	sendRaw("\x01") // start
	sendRaw("\x0b") // Ctrl+K -> kill to end
	if got := m.Input.Text(); got != "" {
		t.Fatalf("expected Ctrl+K -> empty, got %q", got)
	}
	m.Input.Set("hello world")
	sendRaw("\x15") // Ctrl+U -> kill to start
	if got := m.Input.Text(); got != "" {
		t.Fatalf("expected Ctrl+U -> empty, got %q", got)
	}

	// Ctrl+C clears non-empty input, then requires double press on empty input to quit
	m.Input.Set("draft")
	if sendRaw("\x03") {
		t.Fatal("Ctrl+C on non-empty input must not quit")
	}
	if m.Input.Text() != "" {
		t.Fatalf("expected Ctrl+C to clear draft, got %q", m.Input.Text())
	}
	m.LastCtrlC = m.LastCtrlC.Add(-2_000_000_000)
	if sendRaw("\x03") {
		t.Fatal("first Ctrl+C on empty input must not quit")
	}
	if !sendRaw("\x03") {
		t.Fatal("second Ctrl+C on empty input must quit")
	}

	// Ctrl+D quits on empty input
	if !sendRaw("\x04") {
		t.Fatal("Ctrl+D on empty input must quit")
	}
}

func TestFourModeCycleAndFirstTimeAutoConfirm(t *testing.T) {
	ctx := context.Background()
	cwd := t.TempDir()
	cfg := config.Config{
		Provider:       "demo",
		Model:          "synth-demo",
		Cwd:            cwd,
		DataDir:        t.TempDir(),
		Mode:           config.ModeBuild,
		Approval:       config.ApprovalWrites,
		MaxTurns:       4,
		ContextLength:  128000,
		ThinkingEffort: config.ThinkingMedium,
	}
	eng, err := runtime.NewEngine(ctx, cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	m := NewModel(100, 30)
	m.Mode = eng.Cfg.Mode
	m.BaseApproval = eng.Cfg.Approval
	var turnCancel context.CancelFunc
	refreshComp := func() {}
	refreshBanner := func() {}
	sendKey := func(k KeyEvent) {
		handleKeyEvent(ctx, eng, m, k, &turnCancel, nil, nil, refreshComp, refreshBanner)
	}

	// Build -> Plan -> Ask -> Auto (first-time confirmation modal)
	sendKey(KeyEvent{Kind: KeyShiftTab})
	if m.Mode != config.ModePlan {
		t.Fatalf("expected Plan, got %s", m.Mode)
	}
	sendKey(KeyEvent{Kind: KeyShiftTab})
	if m.Mode != config.ModeAsk {
		t.Fatalf("expected Ask, got %s", m.Mode)
	}
	sendKey(KeyEvent{Kind: KeyShiftTab})
	if m.Picker == nil || m.Picker.Kind != "auto_confirm" {
		t.Fatalf("expected auto_confirm picker, got %+v", m.Picker)
	}
	if m.Mode != config.ModeAsk || m.AutoConfirmed {
		t.Fatalf("must stay in Ask before confirmation, mode=%s confirmed=%v", m.Mode, m.AutoConfirmed)
	}

	// Cancel with Esc -> stays Ask, still unconfirmed
	sendKey(KeyEvent{Kind: KeyEsc})
	if m.Picker != nil || m.Mode != config.ModeAsk || m.AutoConfirmed {
		t.Fatalf("Esc cancel failed: picker=%+v mode=%s confirmed=%v", m.Picker, m.Mode, m.AutoConfirmed)
	}

	// Trigger again via /auto and choose Cancel option -> stays Ask, still unconfirmed
	m.Input.Set("/auto")
	sendKey(KeyEvent{Kind: KeyEnter})
	if m.Picker == nil || m.Picker.Kind != "auto_confirm" {
		t.Fatalf("expected /auto to open auto_confirm picker, got %+v", m.Picker)
	}
	sendKey(KeyEvent{Kind: KeyDown})
	sendKey(KeyEvent{Kind: KeyEnter})
	if m.Picker != nil || m.Mode != config.ModeAsk || m.AutoConfirmed {
		t.Fatalf("Cancel option failed: picker=%+v mode=%s confirmed=%v", m.Picker, m.Mode, m.AutoConfirmed)
	}

	// Trigger via Shift+Tab and confirm -> Auto + ApprovalNever + AutoConfirmed
	sendKey(KeyEvent{Kind: KeyShiftTab})
	if m.Picker == nil || m.Picker.Kind != "auto_confirm" {
		t.Fatal("expected auto_confirm picker before confirm")
	}
	sendKey(KeyEvent{Kind: KeyEnter})
	if m.Mode != config.ModeAuto || !m.AutoConfirmed {
		t.Fatalf("expected ModeAuto + AutoConfirmed, got mode=%s confirmed=%v", m.Mode, m.AutoConfirmed)
	}
	if eng.Guard.Policy.Mode() != config.ApprovalNever {
		t.Fatalf("expected ApprovalNever in Auto mode, got %s", eng.Guard.Policy.Mode())
	}

	// Auto -> Build restores ApprovalWrites
	sendKey(KeyEvent{Kind: KeyShiftTab})
	if m.Mode != config.ModeBuild || eng.Guard.Policy.Mode() != config.ApprovalWrites {
		t.Fatalf("expected Build + ApprovalWrites, got mode=%s approval=%s", m.Mode, eng.Guard.Policy.Mode())
	}

	// Second time entering Auto skips confirmation modal
	sendKey(KeyEvent{Kind: KeyShiftTab}) // Plan
	sendKey(KeyEvent{Kind: KeyShiftTab}) // Ask
	sendKey(KeyEvent{Kind: KeyShiftTab}) // Auto directly
	if m.Picker != nil || m.Mode != config.ModeAuto || eng.Guard.Policy.Mode() != config.ApprovalNever {
		t.Fatalf("second entry into Auto should skip modal, picker=%+v mode=%s approval=%s", m.Picker, m.Mode, eng.Guard.Policy.Mode())
	}
}

func TestThinkingAndSkillsPickers(t *testing.T) {
	ctx := context.Background()
	cwd := t.TempDir()
	skillDir := filepath.Join(cwd, ".forge", "skills", "demo-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatalf("mkdir skill: %v", err)
	}
	skillContent := "---\nname: demo-skill\ndescription: Custom alpha workflow for testing\n---\nFollow demo steps.\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillContent), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}

	cfg := config.Config{
		Provider:       "demo",
		Model:          "synth-demo",
		Cwd:            cwd,
		DataDir:        t.TempDir(),
		Mode:           config.ModeBuild,
		Approval:       config.ApprovalWrites,
		MaxTurns:       4,
		ContextLength:  128000,
		ThinkingEffort: config.ThinkingMedium,
	}
	if !security.TrustProjectInstructions(cfg) {
		t.Fatal("failed to trust project instructions")
	}
	eng, err := runtime.NewEngine(ctx, cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	m := NewModel(100, 30)
	var turnCancel context.CancelFunc
	refreshComp := func() {
		kind, items := ComputeCompletions(cwd, m.Input)
		m.SetCompletions(kind, items)
	}
	refreshBanner := func() {}
	sendKey := func(k KeyEvent) {
		handleKeyEvent(ctx, eng, m, k, &turnCancel, nil, nil, refreshComp, refreshBanner)
	}

	// /thinking opens picker pre-selected on medium; Down + Enter applies high
	m.Input.Set("/thinkin")
	refreshComp()
	sendKey(KeyEvent{Kind: KeyEnter})
	if m.Picker == nil || m.Picker.Kind != "thinking" {
		t.Fatalf("expected thinking picker, got %+v", m.Picker)
	}
	if got := m.Picker.Items[m.Picker.Idx].ID; got != string(config.ThinkingMedium) {
		t.Fatalf("expected medium pre-selected, got %q", got)
	}
	sendKey(KeyEvent{Kind: KeyDown})
	sendKey(KeyEvent{Kind: KeyEnter})
	if eng.Cfg.ThinkingEffort != config.ThinkingHigh {
		t.Fatalf("expected ThinkingHigh after Down+Enter, got %s", eng.Cfg.ThinkingEffort)
	}
	if !strings.Contains(m.StatusNote, "high") {
		t.Fatalf("expected status note to mention high, got %q", m.StatusNote)
	}

	// /skills opens picker, filters by typing, Enter pre-fills prompt
	m.Input.Set("/skills")
	sendKey(KeyEvent{Kind: KeyEnter})
	if m.Picker == nil || m.Picker.Kind != "skills" {
		t.Fatalf("expected skills picker, got %+v", m.Picker)
	}
	for _, r := range "alpha" {
		sendKey(KeyEvent{Kind: KeyRune, Rune: r})
	}
	if len(m.Picker.Items) != 1 || m.Picker.Items[0].ID != "demo-skill" {
		t.Fatalf("expected demo-skill after filtering 'alpha', got %+v", m.Picker.Items)
	}
	sendKey(KeyEvent{Kind: KeyEnter})
	if m.Picker != nil {
		t.Fatal("expected skills picker closed after Enter")
	}
	if m.Input.Text() != "请使用 demo-skill 技能：" {
		t.Fatalf("expected prefilled skill prompt, got %q", m.Input.Text())
	}
	if !strings.Contains(m.StatusNote, "demo-skill") {
		t.Fatalf("expected status note mentioning demo-skill, got %q", m.StatusNote)
	}
}

func TestAllInteractiveSlashPickers(t *testing.T) {
	ctx := context.Background()
	cwd := t.TempDir()
	cfg := config.Config{
		Provider:       "demo",
		Model:          "synth-demo",
		Cwd:            cwd,
		DataDir:        t.TempDir(),
		Mode:           config.ModeBuild,
		Approval:       config.ApprovalWrites,
		PromptAgent:    config.AgentDefault,
		MaxTurns:       4,
		ContextLength:  128000,
		ThinkingEffort: config.ThinkingMedium,
		DeferTools:     true,
	}
	eng, err := runtime.NewEngine(ctx, cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	m := NewModel(100, 30)
	m.Mode = eng.Cfg.Mode
	m.BaseApproval = eng.Cfg.Approval
	var turnCancel context.CancelFunc
	refreshComp := func() {
		kind, items := ComputeCompletions(cwd, m.Input)
		m.SetCompletions(kind, items)
	}
	refreshBanner := func() {}
	sendKey := func(k KeyEvent) {
		handleKeyEvent(ctx, eng, m, k, &turnCancel, nil, nil, refreshComp, refreshBanner)
	}
	openCmd := func(cmd, wantKind string) {
		m.Input.Set(cmd)
		sendKey(KeyEvent{Kind: KeyEnter})
		if m.Picker == nil || m.Picker.Kind != wantKind {
			t.Fatalf("%s expected picker %q, got %+v", cmd, wantKind, m.Picker)
		}
	}

	// /provider opens filterable picker and switches provider on Enter
	openCmd("/provider", "provider")
	for _, r := range "openai" {
		sendKey(KeyEvent{Kind: KeyRune, Rune: r})
	}
	if len(m.Picker.Items) == 0 || m.Picker.Items[0].ID != "openai" {
		t.Fatalf("expected openai filtered in provider picker, got %+v", m.Picker.Items)
	}
	sendKey(KeyEvent{Kind: KeyEnter})
	if m.Picker != nil {
		t.Fatal("expected provider picker closed")
	}

	// /tools opens picker and switches defer -> full
	openCmd("/tools", "tools")
	sendKey(KeyEvent{Kind: KeyDown})
	sendKey(KeyEvent{Kind: KeyEnter})
	if eng.Cfg.DeferTools {
		t.Fatal("expected DeferTools=false after picking full")
	}

	// /language opens picker (pre-selected on current)
	openCmd("/language", "language")
	sendKey(KeyEvent{Kind: KeyEsc})

	// /theme switches color -> mono
	openCmd("/theme", "theme")
	sendKey(KeyEvent{Kind: KeyDown})
	sendKey(KeyEvent{Kind: KeyEnter})
	if !m.Mono {
		t.Fatal("expected Mono=true after selecting mono theme")
	}

	// /statusline switches full -> compact
	openCmd("/statusline", "statusline")
	sendKey(KeyEvent{Kind: KeyDown})
	sendKey(KeyEvent{Kind: KeyEnter})
	if !m.CompactStatus {
		t.Fatal("expected CompactStatus=true after selecting compact")
	}

	// /agents: switch preset (explore -> Plan mode) and select subagent role (pre-fill prompt)
	openCmd("/agents", "agents")
	for _, r := range "explore" {
		sendKey(KeyEvent{Kind: KeyRune, Rune: r})
	}
	if len(m.Picker.Items) == 0 || !strings.HasPrefix(m.Picker.Items[0].ID, "preset:explore") {
		t.Fatalf("expected preset:explore in agents picker, got %+v", m.Picker.Items)
	}
	sendKey(KeyEvent{Kind: KeyEnter})
	if eng.Cfg.PromptAgent != config.AgentExplore || m.Mode != config.ModePlan {
		t.Fatalf("expected explore preset + Plan mode, got agent=%s mode=%s", eng.Cfg.PromptAgent, m.Mode)
	}

	openCmd("/agent", "agents")
	for _, r := range "reviewer" {
		sendKey(KeyEvent{Kind: KeyRune, Rune: r})
	}
	if len(m.Picker.Items) == 0 || !strings.HasPrefix(m.Picker.Items[0].ID, "role:reviewer") {
		t.Fatalf("expected role:reviewer in agents picker, got %+v", m.Picker.Items)
	}
	sendKey(KeyEvent{Kind: KeyEnter})
	if !strings.Contains(m.Input.Text(), "reviewer") {
		t.Fatalf("expected reviewer pre-filled in input, got %q", m.Input.Text())
	}

	// /models opens model picker; /context opens context picker and applies 64k
	m.Input.Set("")
	openCmd("/models", "model")
	sendKey(KeyEvent{Kind: KeyEsc})

	openCmd("/context", "context")
	m.Picker.Idx = 1 // 64k
	sendKey(KeyEvent{Kind: KeyEnter})
	if eng.Cfg.ContextLength != 64000 {
		t.Fatalf("expected ContextLength=64000, got %d", eng.Cfg.ContextLength)
	}

	// /checkout opens tree picker when session has nodes
	eng.Tree.Append("user", "hello", "", 0)
	openCmd("/checkout", "tree")
	sendKey(KeyEvent{Kind: KeyEsc})

	// Mouse wheel scrolls transcript and picker
	sendKey(KeyEvent{Kind: KeyMouseWheelUp})
	if m.ScrollOffset != 5 {
		t.Fatalf("expected wheel up ScrollOffset=5, got %d", m.ScrollOffset)
	}
	sendKey(KeyEvent{Kind: KeyMouseWheelDown})
	if m.ScrollOffset != 0 {
		t.Fatalf("expected wheel down ScrollOffset=0, got %d", m.ScrollOffset)
	}
	openCmd("/thinking", "thinking")
	startIdx := m.Picker.Idx
	sendKey(KeyEvent{Kind: KeyMouseWheelDown})
	if m.Picker.Idx == startIdx {
		t.Fatalf("expected wheel down to move picker selection from %d", startIdx)
	}
	sendKey(KeyEvent{Kind: KeyMouseWheelUp})
	if m.Picker.Idx != startIdx {
		t.Fatalf("expected wheel up to restore picker selection to %d, got %d", startIdx, m.Picker.Idx)
	}
}

func TestPickerErgonomicsAndCompletionWheel(t *testing.T) {
	ctx := context.Background()
	cwd := t.TempDir()
	cfg := config.Config{
		Provider:       "demo",
		Model:          "synth-demo",
		Cwd:            cwd,
		DataDir:        t.TempDir(),
		Mode:           config.ModeBuild,
		Approval:       config.ApprovalWrites,
		PromptAgent:    config.AgentDefault,
		MaxTurns:       4,
		ContextLength:  128000,
		ThinkingEffort: config.ThinkingMedium,
	}
	eng, err := runtime.NewEngine(ctx, cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	m := NewModel(100, 30)
	var turnCancel context.CancelFunc
	refreshComp := func() {
		kind, items := ComputeCompletions(cwd, m.Input)
		m.SetCompletions(kind, items)
	}
	refreshBanner := func() {}
	sendKey := func(k KeyEvent) {
		handleKeyEvent(ctx, eng, m, k, &turnCancel, nil, nil, refreshComp, refreshBanner)
	}

	// 1. Mouse wheel cycles completion popup when open, scrolls transcript when closed
	m.Input.Set("/")
	refreshComp()
	if !m.CompOpen || m.CompIdx != 0 {
		t.Fatalf("expected completion open at 0, open=%v idx=%d", m.CompOpen, m.CompIdx)
	}
	sendKey(KeyEvent{Kind: KeyMouseWheelDown})
	if m.CompIdx != 1 || m.ScrollOffset != 0 {
		t.Fatalf("wheel down in completion should advance CompIdx without scrolling transcript: idx=%d scroll=%d", m.CompIdx, m.ScrollOffset)
	}
	sendKey(KeyEvent{Kind: KeyMouseWheelUp})
	if m.CompIdx != 0 {
		t.Fatalf("wheel up in completion should move CompIdx back to 0, got %d", m.CompIdx)
	}
	sendKey(KeyEvent{Kind: KeyEsc})
	sendKey(KeyEvent{Kind: KeyMouseWheelUp})
	if m.ScrollOffset != 5 {
		t.Fatalf("wheel up with completion closed should scroll transcript to 5, got %d", m.ScrollOffset)
	}

	// 2. Picker Tab/Shift+Tab/PgUp/PgDn/Left/Right/Paste/Ctrl+U and >10 item footer counter
	var items []PickerItem
	for i := 0; i < 15; i++ {
		items = append(items, PickerItem{
			ID:     fmt.Sprintf("item-%02d", i),
			Label:  fmt.Sprintf("item-%02d", i),
			Detail: "desc",
		})
	}
	m.Picker = &PickerState{
		Kind:  "skills",
		Title: "Skills",
		Hint:  "hint",
		Items: append([]PickerItem(nil), items...),
		All:   append([]PickerItem(nil), items...),
	}
	sendKey(KeyEvent{Kind: KeyTab})
	if m.Picker.Idx != 1 {
		t.Fatalf("Tab expected idx=1, got %d", m.Picker.Idx)
	}
	sendKey(KeyEvent{Kind: KeyShiftTab})
	if m.Picker.Idx != 0 {
		t.Fatalf("Shift+Tab expected idx=0, got %d", m.Picker.Idx)
	}
	sendKey(KeyEvent{Kind: KeyRight})
	if m.Picker.Idx != 1 {
		t.Fatalf("Right expected idx=1, got %d", m.Picker.Idx)
	}
	sendKey(KeyEvent{Kind: KeyLeft})
	if m.Picker.Idx != 0 {
		t.Fatalf("Left expected idx=0, got %d", m.Picker.Idx)
	}
	sendKey(KeyEvent{Kind: KeyPgDn})
	if m.Picker.Idx != 5 {
		t.Fatalf("PgDn expected idx=5, got %d", m.Picker.Idx)
	}
	footer := StripANSI(strings.Join(renderPickerModal(m.Picker, 100), "\n"))
	if !strings.Contains(footer, "6/15") {
		t.Fatalf("expected picker footer counter 6/15, got:\n%s", footer)
	}
	sendKey(KeyEvent{Kind: KeyPgUp})
	if m.Picker.Idx != 0 {
		t.Fatalf("PgUp expected idx=0, got %d", m.Picker.Idx)
	}
	sendKey(KeyEvent{Kind: KeyPaste, Text: "item-12\n"})
	if len(m.Picker.Items) != 1 || m.Picker.Items[0].ID != "item-12" {
		t.Fatalf("Paste filter expected [item-12], got %+v", m.Picker.Items)
	}
	sendKey(KeyEvent{Kind: KeyCtrlU})
	if m.Picker.Filter != "" || len(m.Picker.Items) != 15 {
		t.Fatalf("Ctrl+U expected cleared filter and 15 items, filter=%q len=%d", m.Picker.Filter, len(m.Picker.Items))
	}
}

func TestColonyHubQuickModelCycleAndReload(t *testing.T) {
	ctx := context.Background()
	cwd := t.TempDir()
	dataDir := t.TempDir()
	cfg := config.Config{
		Provider:       "openai",
		APIKey:         "sk-test",
		Model:          "gpt-4o",
		Cwd:            cwd,
		DataDir:        dataDir,
		Mode:           config.ModeBuild,
		Approval:       config.ApprovalWrites,
		PromptAgent:    config.AgentDefault,
		MaxTurns:       4,
		ContextLength:  128000,
		ThinkingEffort: config.ThinkingMedium,
	}
	eng, err := runtime.NewEngine(ctx, cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	m := NewModel(100, 30)
	var turnCancel context.CancelFunc
	refreshComp := func() {}
	refreshBanner := func() {}
	sendRaw := func(raw string) {
		evs, _ := ParseKeys([]byte(raw))
		for _, k := range evs {
			handleKeyEvent(ctx, eng, m, k, &turnCancel, nil, nil, refreshComp, refreshBanner)
		}
	}

	// 1. Alt+A when no Colony exists sets status note gracefully
	sendRaw("\x1ba")
	if m.Picker != nil || !strings.Contains(m.StatusNote, "Colony") {
		t.Fatalf("expected status note when no Colony exists, picker=%+v note=%q", m.Picker, m.StatusNote)
	}

	// Populate two Colony workers on the board
	eng.TeamBoard.StartRun("team-1", "team", "重构模块")
	eng.TeamBoard.AddWorker(team.WorkerState{
		ID:           "w1",
		Name:         "explorer-1",
		Role:         "explorer",
		Model:        "gpt-4o-mini",
		ReadOnly:     true,
		Task:         "scan architecture",
		Status:       team.StatusCompleted,
		Summary:      "found 3 packages",
		FullOutput:   "detailed explorer output",
		ChangedFiles: nil,
	})
	eng.TeamBoard.AddWorker(team.WorkerState{
		ID:           "w2",
		Name:         "coder-1",
		Role:         "coder",
		Model:        "gpt-4o",
		Branch:       "colony/coder-1",
		Task:         "patch handler",
		Status:       team.StatusCompleted,
		Summary:      "patched foo.go",
		FullOutput:   "detailed coder output",
		ChangedFiles: []string{"foo.go"},
		PatchText:    "--- a/foo.go\n+++ b/foo.go\n@@ -1 +1 @@\n-old\n+new\n",
	})

	// Alt+A opens Colony Hub with explorer-1 preview body; Down updates preview to coder-1
	sendRaw("\x1ba")
	if m.Picker == nil || m.Picker.Kind != "colony_hub" || len(m.Picker.Items) != 2 {
		t.Fatalf("expected colony_hub picker with 2 workers, got %+v", m.Picker)
	}
	if !strings.Contains(strings.Join(m.Picker.Body, "\n"), "scan architecture") {
		t.Fatalf("expected explorer-1 body preview, got %+v", m.Picker.Body)
	}
	sendRaw("\x1b[B")
	if !strings.Contains(strings.Join(m.Picker.Body, "\n"), "patch handler") {
		t.Fatalf("expected coder-1 body preview after Down, got %+v", m.Picker.Body)
	}

	// 's' closes Hub and pre-fills /colony steer coder-1
	sendRaw("s")
	if m.Picker != nil || m.Input.Text() != "/colony steer coder-1 " {
		t.Fatalf("expected steer prefill, picker=%+v input=%q", m.Picker, m.Input.Text())
	}

	// Enter inside Hub dumps full output and unified diff
	m.Input.Clear()
	sendRaw("\x1ba")
	sendRaw("\x1b[B")
	sendRaw("\r")
	if m.Picker != nil {
		t.Fatal("expected Hub closed on Enter")
	}
	last := m.Entries[len(m.Entries)-1].Body
	if !strings.Contains(last, "detailed coder output") || !strings.Contains(last, "+new") {
		t.Fatalf("expected full output and diff in transcript, got:\n%s", last)
	}

	// 2. Alt+P cycles models within provider catalog
	origModel := eng.Cfg.Model
	sendRaw("\x1bp")
	if eng.Cfg.Model == origModel {
		t.Fatalf("expected Alt+P to cycle away from %q (note=%q last=%q)", origModel, m.StatusNote, m.Entries[len(m.Entries)-1].Body)
	}

	// 3. /keybindings init + override + /reload hot-reloads binding
	m.Input.Set("/keybindings init")
	sendRaw("\r")
	kbPath := filepath.Join(dataDir, "keybindings.json")
	if err := os.WriteFile(kbPath, []byte(`{"colony.hub": "ctrl+o"}`), 0o600); err != nil {
		t.Fatalf("write override keybindings: %v", err)
	}
	m.Input.Set("/reload")
	sendRaw("\r")
	if m.Bindings.ActionFor(KeyCtrlO) != "colony.hub" {
		t.Fatalf("expected /reload to bind ctrl+o -> colony.hub, got %q", m.Bindings.ActionFor(KeyCtrlO))
	}
	sendRaw("\x0f") // Ctrl+O should now open Colony Hub
	if m.Picker == nil || m.Picker.Kind != "colony_hub" {
		t.Fatalf("expected rebound Ctrl+O to open colony_hub, got %+v", m.Picker)
	}
}

func TestTodoPanelTraceToggleAndCopyReplyShortcuts(t *testing.T) {
	ctx := context.Background()
	cwd := t.TempDir()
	dataDir := t.TempDir()
	cfg := config.Config{
		Provider:       "openai",
		APIKey:         "sk-test",
		Model:          "gpt-4o",
		Cwd:            cwd,
		DataDir:        dataDir,
		Mode:           config.ModeBuild,
		Approval:       config.ApprovalWrites,
		PromptAgent:    config.AgentDefault,
		MaxTurns:       4,
		ContextLength:  128000,
		ThinkingEffort: config.ThinkingMedium,
	}
	eng, err := runtime.NewEngine(ctx, cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	m := NewModel(100, 30)
	var turnCancel context.CancelFunc
	sendRaw := func(raw string) {
		evs, _ := ParseKeys([]byte(raw))
		for _, k := range evs {
			handleKeyEvent(ctx, eng, m, k, &turnCancel, nil, nil, func() {}, func() {})
		}
	}

	// Verify ParseKeys decodes Ctrl+Y, Alt+E, Alt+T
	if evs, _ := ParseKeys([]byte("\x19\x1be\x1bt")); len(evs) != 3 || evs[0].Kind != KeyCtrlY || evs[1].Kind != KeyAltE || evs[2].Kind != KeyAltT {
		t.Fatalf("ParseKeys failed for Ctrl+Y/Alt+E/Alt+T: %+v", evs)
	}

	// Populate grouped todos and exercise Alt+T open -> Enter cycle status -> Alt+T close
	m.Todos = []tools.TodoItem{
		{Group: "I. Setup", Content: "init repo", Status: "pending"},
		{Group: "II. Core", Content: "write diff", Status: "done"},
	}
	eng.Todos.Set(m.Todos)
	sendRaw("\x1bt")
	if m.Picker == nil || m.Picker.Kind != "todo" || len(m.Picker.Items) != 2 {
		t.Fatalf("expected todo picker with 2 items, got %+v", m.Picker)
	}
	if !strings.Contains(StripANSI(strings.Join(m.Picker.Body, "\n")), "I. Setup") {
		t.Fatalf("expected grouped breakdown in todo picker body: %+v", m.Picker.Body)
	}
	sendRaw("\r")
	if m.Todos[0].Status != "in_progress" {
		t.Fatalf("expected Enter to cycle pending -> in_progress, got %q", m.Todos[0].Status)
	}
	sendRaw("\r")
	if m.Todos[0].Status != "done" {
		t.Fatalf("expected Enter to cycle in_progress -> done, got %q", m.Todos[0].Status)
	}
	sendRaw("\x1bt")
	if m.Picker != nil {
		t.Fatalf("expected second Alt+T to close todo picker, got %+v", m.Picker)
	}

	// Exercise Alt+E trace toggle
	sendRaw("\x1be")
	if !m.CollapseTraces {
		t.Fatal("expected Alt+E to enable CollapseTraces")
	}
	sendRaw("\x1be")
	if m.CollapseTraces {
		t.Fatal("expected second Alt+E to disable CollapseTraces")
	}

	// Exercise Ctrl+Y clipboard copy seam
	prevWrite := writeClipboardText
	defer func() { writeClipboardText = prevWrite }()
	var copied string
	writeClipboardText = func(s string) error {
		copied = s
		return nil
	}
	m.AppendEntry(RoleAssistant, "", "first reply")
	m.AppendEntry(RoleAssistant, "", "latest reply\nline 2")
	sendRaw("\x19")
	if copied != "latest reply\nline 2" {
		t.Fatalf("expected Ctrl+Y to copy latest reply, got %q", copied)
	}
	if !strings.Contains(m.StatusNote, "2 行") {
		t.Fatalf("expected status note to mention copied line count, got %q", m.StatusNote)
	}
}

func TestHitMapClicksCopyPerTurnFoldAndTodoPanel(t *testing.T) {
	// 1. SGR left-click decoding (press emits click; release ignored)
	if evs, _ := ParseKeys([]byte("\x1b[<0;12;5M\x1b[<0;12;5m")); len(evs) != 1 || evs[0].Kind != KeyMouseLeftClick || evs[0].MouseX != 12 || evs[0].MouseY != 5 {
		t.Fatalf("SGR left-click decode unexpected: %+v", evs)
	}

	ctx := context.Background()
	cwd := t.TempDir()
	dataDir := t.TempDir()
	cfg := config.Config{
		Provider:       "openai",
		APIKey:         "sk-test",
		Model:          "gpt-4o",
		Cwd:            cwd,
		DataDir:        dataDir,
		Mode:           config.ModeBuild,
		Approval:       config.ApprovalWrites,
		PromptAgent:    config.AgentDefault,
		MaxTurns:       4,
		ContextLength:  128000,
		ThinkingEffort: config.ThinkingMedium,
	}
	eng, err := runtime.NewEngine(ctx, cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	prevWrite := writeClipboardText
	defer func() { writeClipboardText = prevWrite }()
	var copied string
	writeClipboardText = func(s string) error {
		copied = s
		return nil
	}

	m := NewModel(100, 60)
	var turnCancel context.CancelFunc
	clickAt := func(col, row int) {
		handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyMouseLeftClick, MouseX: col, MouseY: row}, &turnCancel, nil, nil, func() {}, func() {})
	}
	findHit := func(pred func(HitRegion) bool) (HitRegion, bool) {
		for _, r := range m.HitRegions {
			if pred(r) {
				return r, true
			}
		}
		return HitRegion{}, false
	}

	// Turn 1: foldable tool + thought + assistant reply with fenced code block
	m.BeginTurn(0, 0, 0)
	m.AppendToolCall("read_file")
	m.AppendToolResult(strings.Repeat("line\n", 15))
	m.AppendEntry(RoleThought, "", "thought alpha\nthought beta")
	m.Entries[len(m.Entries)-1].TurnID = 1
	m.FinishTurnTrace(1, &TurnStats{Duration: 2 * time.Second, ToolCalls: 1, ReadTools: 1, ThoughtLines: 2})
	reply1 := "Here is code:\n```go\nfmt.Println(\"hi\")\n```"
	m.AppendEntry(RoleAssistant, "", reply1)
	m.Entries[len(m.Entries)-1].TurnID = 1
	m.Entries[len(m.Entries)-1].Stats = &TurnStats{Duration: 2 * time.Second, InputTokens: 500}

	// Turn 2: separate completed turn
	m.BeginTurn(500, 0, 0)
	m.AppendToolCall("edit_file")
	m.AppendToolResult("--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-x\n+y\n")
	m.FinishTurnTrace(2, &TurnStats{Duration: 3 * time.Second, ToolCalls: 1, EditTools: 1, LinesAdded: 1, LinesRemoved: 1})
	m.AppendEntry(RoleAssistant, "", "Turn 2 done.")

	m.Todos = []tools.TodoItem{
		{Group: "I. Setup", Content: "check hitmap", Status: "pending"},
	}
	eng.Todos.Set(m.Todos)

	Render(m, statusTestMeta())

	// Click [复制] on code block
	codeHit, ok := findHit(func(r HitRegion) bool { return r.Kind == HitCopyText && r.Label == "go" })
	if !ok {
		t.Fatalf("expected code block [复制] hotspot, regions=%+v", m.HitRegions)
	}
	clickAt(codeHit.ColStart, codeHit.Row)
	if copied != `fmt.Println("hi")` {
		t.Fatalf("expected code block copied, got %q", copied)
	}

	// Click [复制] on Turn 1 reply footer
	copied = ""
	replyHit, ok := findHit(func(r HitRegion) bool { return r.Kind == HitCopyText && r.Text == reply1 })
	if !ok {
		t.Fatalf("expected reply footer [复制] hotspot, regions=%+v", m.HitRegions)
	}
	clickAt(replyHit.ColStart, replyHit.Row)
	if copied != reply1 {
		t.Fatalf("expected reply copied, got %q", copied)
	}

	// Click thought row -> expands only that thought entry
	thHit, ok := findHit(func(r HitRegion) bool { return r.Kind == HitToggleThought })
	if !ok {
		t.Fatal("expected thought toggle hotspot")
	}
	clickAt(5, thHit.Row)
	if !m.IsThoughtExpanded(&m.Entries[thHit.EntryIdx]) || m.ShowThoughts {
		t.Fatal("expected only clicked thought entry expanded")
	}

	// Click foldable tool row -> expands only that tool entry
	toolHit, ok := findHit(func(r HitRegion) bool { return r.Kind == HitToggleTool })
	if !ok {
		t.Fatal("expected tool toggle hotspot")
	}
	clickAt(5, toolHit.Row)
	if !m.IsToolExpanded(&m.Entries[toolHit.EntryIdx]) || m.ShowToolOutput {
		t.Fatal("expected only clicked tool entry expanded")
	}

	// Click Turn 1 summary -> collapses ONLY Turn 1 while Turn 2 stays expanded
	t1Hit, ok := findHit(func(r HitRegion) bool { return r.Kind == HitToggleTurnTrace && r.TurnID == 1 })
	if !ok {
		t.Fatal("expected Turn 1 summary hotspot")
	}
	clickAt(5, t1Hit.Row)
	if !m.IsTurnTraceCollapsed(1) || m.IsTurnTraceCollapsed(2) {
		t.Fatalf("expected only Turn 1 collapsed, t1=%v t2=%v", m.IsTurnTraceCollapsed(1), m.IsTurnTraceCollapsed(2))
	}

	// Click bottom Todo bar -> opens Todo picker; re-render and click item 0 -> cycles status
	Render(m, statusTestMeta())
	todoHit, ok := findHit(func(r HitRegion) bool { return r.Kind == HitToggleTodoPanel })
	if !ok {
		t.Fatal("expected Todo bar hotspot")
	}
	clickAt(5, todoHit.Row)
	if m.Picker == nil || m.Picker.Kind != "todo" {
		t.Fatalf("expected clicking Todo bar to open todo picker, got %+v", m.Picker)
	}
	Render(m, statusTestMeta())
	itemHit, ok := findHit(func(r HitRegion) bool { return r.Kind == HitPickerItem && r.ItemIdx == 0 })
	if !ok {
		t.Fatalf("expected Todo picker item 0 hotspot, regions=%+v", m.HitRegions)
	}
	clickAt(5, itemHit.Row)
	if m.Todos[0].Status != "in_progress" {
		t.Fatalf("expected clicking Todo item 0 to cycle pending -> in_progress, got %q", m.Todos[0].Status)
	}
}
