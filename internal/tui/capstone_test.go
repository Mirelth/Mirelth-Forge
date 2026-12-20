package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

func TestOSCTitleProgressHyperlinkAndWidthSafety(t *testing.T) {
	if got := FormatOSC0Title("Forge\x07\nbad"); got != "\x1b]0;Forge  bad\x07" {
		t.Fatalf("FormatOSC0Title sanitized unexpected: %q", got)
	}
	if got := FormatOSC94Progress(1, 142); got != "\x1b]9;4;1;100\x07" {
		t.Fatalf("FormatOSC94Progress clamp unexpected: %q", got)
	}

	m := NewModel(100, 30)
	meta := statusTestMeta()
	meta.Cwd = "/tmp/myproj"
	if title, st, pct := BuildTerminalTitleAndProgress(m, meta); !strings.Contains(title, "myproj") || st != 0 || pct != 0 {
		t.Fatalf("idle title/progress unexpected: %q %d %d", title, st, pct)
	}
	m.Streaming = true
	m.ActiveToolName = "bash"
	m.Todos = []tools.TodoItem{{Status: "done"}, {Status: "pending"}}
	if title, st, pct := BuildTerminalTitleAndProgress(m, meta); !strings.Contains(title, "bash") || st != 1 || pct != 50 {
		t.Fatalf("streaming todo title/progress unexpected: %q %d %d", title, st, pct)
	}
	m.Modal = &ApprovalState{Prompt: tools.ApprovalPrompt{ToolName: "bash"}}
	if _, st, _ := BuildTerminalTitleAndProgress(m, meta); st != 4 {
		t.Fatalf("modal progress state = %d, want 4", st)
	}

	// OSC 8 hyperlink with real temp file + width/truncation safety
	tmp := t.TempDir()
	f := filepath.Join(tmp, "hello world.go")
	if err := os.WriteFile(f, []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linked := WrapFileHyperlink("hello world.go", tmp, "hello world.go")
	if !strings.Contains(linked, "\x1b]8;;file://") || !strings.Contains(linked, "hello%20world.go") {
		t.Fatalf("expected OSC 8 file URI, got %q", linked)
	}
	if got := DisplayWidth(linked); got != len("hello world.go") {
		t.Fatalf("DisplayWidth must ignore OSC 8 sequences, got %d", got)
	}
	trunc := TruncateVisual(linked, 5)
	if !strings.HasSuffix(trunc, "\x1b]8;;\x1b\\") || StripANSI(trunc) != "hello" {
		t.Fatalf("TruncateVisual must close OSC 8 cleanly, got %q", trunc)
	}
	if plain := WrapFileHyperlink("missing.go", tmp, "missing.go"); plain != "missing.go" {
		t.Fatalf("missing file must not be hyperlinked: %q", plain)
	}
}

func TestInputEditorWordMoveUndoHistoryAndLargePaste(t *testing.T) {
	ed := NewInputEditor()
	ed.Set("hello world_two three")
	if !ed.MoveWordLeft() || ed.Cursor() != len([]rune("hello world_two ")) {
		t.Fatalf("MoveWordLeft #1 cursor=%d", ed.Cursor())
	}
	if !ed.MoveWordLeft() || ed.Cursor() != len([]rune("hello ")) {
		t.Fatalf("MoveWordLeft #2 cursor=%d", ed.Cursor())
	}
	if !ed.MoveWordRight() || ed.Cursor() != len([]rune("hello world_two")) {
		t.Fatalf("MoveWordRight cursor=%d", ed.Cursor())
	}

	// Undo restores text after KillToStart
	ed.KillToStart()
	if ed.Text() != " three" {
		t.Fatalf("after KillToStart got %q", ed.Text())
	}
	if !ed.Undo() || ed.Text() != "hello world_two three" {
		t.Fatalf("Undo did not restore text, got %q", ed.Text())
	}

	// Large paste folds into chip token and ResolveText expands it back
	ed.Clear()
	big := strings.Repeat("log line\n", 9) + "last line"
	folded, lines := ed.InsertLargePaste(big)
	if !folded || lines != 10 {
		t.Fatalf("expected folded 10-line paste, folded=%v lines=%d", folded, lines)
	}
	if strings.Contains(ed.Text(), "log line") {
		t.Fatalf("folded chip must hide raw lines, got %q", ed.Text())
	}
	if got := ed.ResolveText(); got != big {
		t.Fatalf("ResolveText mismatch: got len=%d want len=%d", len(got), len(big))
	}

	// Persistent history save/load + dedupe
	dir := t.TempDir()
	SavePromptHistory(dir, []string{"first", "first", "second", " "})
	loaded := LoadPromptHistory(dir)
	if len(loaded) != 2 || loaded[0] != "first" || loaded[1] != "second" {
		t.Fatalf("LoadPromptHistory got %#v", loaded)
	}

	// ParseKeys decodes Ctrl+Left, Ctrl+Right, Ctrl+R, Ctrl+S, Ctrl+Z
	seq := "\x1b[1;5D\x1b[1;5C\x12\x13\x1a\x1bb\x1bf"
	evs, _ := ParseKeys([]byte(seq))
	want := []KeyKind{KeyCtrlLeft, KeyCtrlRight, KeyCtrlR, KeyCtrlS, KeyCtrlZ, KeyCtrlLeft, KeyCtrlRight}
	if len(evs) != len(want) {
		t.Fatalf("ParseKeys len=%d want %d: %+v", len(evs), len(want), evs)
	}
	for i := range want {
		if evs[i].Kind != want[i] {
			t.Fatalf("evs[%d]=%v want %v", i, evs[i].Kind, want[i])
		}
	}
}

func TestExtractDroppedImagePaths(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "shot 1.png")
	if err := os.WriteFile(img, []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths, ok := ExtractDroppedImagePaths(`"` + img + `"`)
	if !ok || len(paths) != 1 || paths[0] != img {
		t.Fatalf("expected quoted image path extracted, ok=%v paths=%#v", ok, paths)
	}
	if _, ok := ExtractDroppedImagePaths("ordinary text"); ok {
		t.Fatal("ordinary text must not be treated as image path")
	}
	if _, ok := ExtractDroppedImagePaths(filepath.Join(dir, "missing.png")); ok {
		t.Fatal("missing image path must not be accepted")
	}
}

func TestSetupInlineCursorAndConnectionProbe(t *testing.T) {
	cfg := config.Config{Provider: "openai", BaseURL: "https://api.example.com", Model: "gpt-4", ContextLength: 128000}
	s := NewSetupState(cfg, false)
	// Move to BaseURL
	s.HandleKey(KeyEvent{Kind: KeyDown}, "")
	if s.Focus != setupFieldBaseURL {
		t.Fatalf("focus=%d want %d", s.Focus, setupFieldBaseURL)
	}
	s.HandleKey(KeyEvent{Kind: KeyHome}, "")
	s.HandleKey(KeyEvent{Kind: KeyRune, Rune: 'X'}, "")
	if s.BaseURL != "Xhttps://api.example.com" {
		t.Fatalf("inline insert at Home failed: %q", s.BaseURL)
	}
	s.HandleKey(KeyEvent{Kind: KeyLeft}, "")
	s.HandleKey(KeyEvent{Kind: KeyDelete}, "")
	if s.BaseURL != "https://api.example.com" {
		t.Fatalf("inline Delete failed: %q", s.BaseURL)
	}

	// Probe seam on setupFieldTest
	prev := testSetupConnection
	defer func() { testSetupConnection = prev }()
	testSetupConnection = func(c config.Config) (string, error) {
		return "连接成功 (HTTP 200)", nil
	}
	s.Focus = setupFieldTest
	s.HandleKey(KeyEvent{Kind: KeyEnter}, "")
	if !s.TestOK || !strings.Contains(s.TestMsg, "200") {
		t.Fatalf("setup probe failed: ok=%v msg=%q", s.TestOK, s.TestMsg)
	}
	rendered := StripANSI(strings.Join(renderSetupModal(s, 90), "\n"))
	if !strings.Contains(rendered, "200") {
		t.Fatalf("rendered setup modal missing probe result:\n%s", rendered)
	}
}

func TestCapstoneViewportAntiDriftScrollbarCacheAndWorkflows(t *testing.T) {
	ctx := context.Background()
	cwd := t.TempDir()
	dataDir := t.TempDir()
	cfg := config.Config{
		Provider: "openai", APIKey: "sk-test", Model: "gpt-4o",
		Cwd: cwd, DataDir: dataDir, Mode: config.ModeBuild,
		Approval: config.ApprovalWrites, PromptAgent: config.AgentDefault,
		MaxTurns: 4, ContextLength: 128000, ThinkingEffort: config.ThinkingMedium,
	}
	eng, err := runtime.NewEngine(ctx, cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	m := NewModel(100, 24)
	meta := statusTestMeta()
	meta.Model = "gpt-4o"
	meta.ContextPct = 80
	meta.Cwd = cwd

	// 1. Empty-state starter prompts click to fill input
	Render(m, meta)
	findHit := func(pred func(HitRegion) bool) (HitRegion, bool) {
		for _, r := range m.HitRegions {
			if pred(r) {
				return r, true
			}
		}
		return HitRegion{}, false
	}
	var turnCancel context.CancelFunc
	var retriedPrompt string
	var retriedImgs []string
	startTurn := func(p string) {
		retriedPrompt = p
		retriedImgs = append([]string(nil), m.PendingImages...)
	}
	click := func(col, row int) {
		handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyMouseLeftClick, MouseX: col, MouseY: row}, &turnCancel, startTurn, nil, func() {}, func() {})
	}
	if st, ok := findHit(func(r HitRegion) bool { return r.Kind == HitStarterPrompt }); ok {
		click(5, st.Row)
		if m.Input.Text() == "" {
			t.Fatal("clicking starter prompt must populate input")
		}
		m.Input.Clear()
	} else {
		t.Fatal("expected empty-state starter prompt hotspots")
	}

	// 2. Cache hit % in stats footer + viewport anti-drift + right-edge scrollbar
	for i := 0; i < 30; i++ {
		m.AppendEntry(RoleUser, "", "line "+string(rune('A'+(i%26))))
	}
	m.AppendEntry(RoleAssistant, "", "Final reply with NeedleToken")
	m.Entries[len(m.Entries)-1].Stats = &TurnStats{Duration: time.Second, InputTokens: 1000, OutputTokens: 100, CacheReadTokens: 820}
	frame1, _, _ := Render(m, meta)
	plain1 := StripANSI(frame1)
	if !strings.Contains(plain1, "cache 82%") {
		t.Fatalf("expected cache 82%% in footer:\n%s", plain1)
	}
	if !strings.Contains(plain1, "┃") {
		t.Fatal("expected right-edge scrollbar thumb on overflowing transcript")
	}

	m.ScrollBy(10)
	Render(m, meta)
	prevOff := m.ScrollOffset
	// Append new lines while scrolled up -> ScrollOffset must grow by delta (anti-drift)
	m.AppendEntry(RoleNotice, "", "new line 1\nnew line 2\nnew line 3")
	Render(m, meta)
	if m.ScrollOffset <= prevOff {
		t.Fatalf("expected viewport anti-drift to increase ScrollOffset from %d, got %d", prevOff, m.ScrollOffset)
	}
	// Click jump-to-bottom indicator
	if jh, ok := findHit(func(r HitRegion) bool { return r.Kind == HitScrollToBottom }); ok {
		click(5, jh.Row)
		if m.ScrollOffset != 0 {
			t.Fatalf("expected ScrollOffset=0 after clicking bottom indicator, got %d", m.ScrollOffset)
		}
	} else {
		t.Fatal("expected HitScrollToBottom region")
	}

	// 3. Error retry button restores saved images
	imgFile := filepath.Join(cwd, "err.png")
	_ = os.WriteFile(imgFile, []byte("png"), 0o600)
	m.LastFailedPrompt = "fix screenshot"
	m.LastFailedImages = []string{imgFile}
	m.AppendEntry(RoleError, "", "429 rate limit")
	m.Entries[len(m.Entries)-1].Retryable = true
	Render(m, meta)
	if rh, ok := findHit(func(r HitRegion) bool { return r.Kind == HitRetryTurn }); ok {
		click(rh.ColStart, rh.Row)
		if retriedPrompt != "fix screenshot" || len(retriedImgs) != 1 || retriedImgs[0] != imgFile {
			t.Fatalf("retry did not restore prompt/images: prompt=%q imgs=%v", retriedPrompt, retriedImgs)
		}
	} else {
		t.Fatal("expected [重试] hotspot on retryable error")
	}

	// 4. Queue [编辑] and [清空] buttons + pending image [×] click
	m.QueuedPrompts = []string{"queued-1", "queued-2"}
	m.PendingImages = []string{imgFile}
	Render(m, meta)
	if qe, ok := findHit(func(r HitRegion) bool { return r.Kind == HitQueueEdit }); ok {
		click(qe.ColStart, qe.Row)
		if m.Input.Text() != "queued-1" || len(m.QueuedPrompts) != 1 {
			t.Fatalf("queue edit failed: input=%q rem=%v", m.Input.Text(), m.QueuedPrompts)
		}
	} else {
		t.Fatal("expected [编辑] queue hotspot")
	}
	Render(m, meta)
	if qc, ok := findHit(func(r HitRegion) bool { return r.Kind == HitQueueClear }); ok {
		click(qc.ColStart, qc.Row)
		if len(m.QueuedPrompts) != 0 {
			t.Fatalf("queue clear failed: %v", m.QueuedPrompts)
		}
	} else {
		t.Fatal("expected [清空] queue hotspot")
	}
	if rm, ok := findHit(func(r HitRegion) bool { return r.Kind == HitRemovePendingImage }); ok {
		click(rm.ColStart, rm.Row)
		if len(m.PendingImages) != 0 {
			t.Fatalf("remove image failed: %v", m.PendingImages)
		}
	} else {
		t.Fatal("expected [×] image remove hotspot")
	}

	// 5. Status bar clicks: mode / model / thinking
	if mh, ok := findHit(func(r HitRegion) bool { return r.Kind == HitStatusMode }); ok {
		click(mh.ColStart, mh.Row)
		if m.Mode == config.ModeBuild {
			t.Fatal("clicking mode badge should cycle mode")
		}
	} else {
		t.Fatal("expected status mode hotspot")
	}
	if mdh, ok := findHit(func(r HitRegion) bool { return r.Kind == HitStatusModel }); ok {
		click(mdh.ColStart, mdh.Row)
		if m.Picker == nil || m.Picker.Kind != "model" {
			t.Fatalf("clicking model badge should open model picker, got %+v", m.Picker)
		}
		m.Picker = nil
	} else {
		t.Fatal("expected status model hotspot")
	}

	// 6. Ctrl+R history picker, Ctrl+S find picker + search highlight, Esc×2 rewind picker
	m.Input.PushHistory("alpha history command")
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyCtrlR}, &turnCancel, startTurn, nil, func() {}, func() {})
	if m.Picker == nil || m.Picker.Kind != "history" {
		t.Fatalf("Ctrl+R should open history picker, got %+v", m.Picker)
	}
	m.Picker = nil

	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyCtrlS}, &turnCancel, startTurn, nil, func() {}, func() {})
	if m.Picker == nil || m.Picker.Kind != "find" {
		t.Fatalf("Ctrl+S should open find picker, got %+v", m.Picker)
	}
	m.Picker.Filter = "NeedleToken"
	filterModelPicker(m.Picker)
	if len(m.Picker.Items) != 1 {
		t.Fatalf("find filter expected 1 match, got %d", len(m.Picker.Items))
	}
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyEnter}, &turnCancel, startTurn, nil, func() {}, func() {})
	if m.SearchQuery != "NeedleToken" {
		t.Fatalf("expected SearchQuery set, got %q", m.SearchQuery)
	}
	hl := HighlightSearchTerm("found needletoken here", "NeedleToken")
	if !strings.Contains(hl, "\x1b[43;30;1mneedletoken\x1b[0m") {
		t.Fatalf("HighlightSearchTerm unexpected: %q", hl)
	}

	// First Esc clears SearchQuery, next two open Rewind picker
	m.Input.Clear()
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyEsc}, &turnCancel, startTurn, nil, func() {}, func() {})
	if m.SearchQuery != "" {
		t.Fatal("Esc should clear SearchQuery first")
	}
	m.LastPrompt = "prev prompt"
	_ = eng.Tree.Append("user", "prev prompt", "", 0)
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyEsc}, &turnCancel, startTurn, nil, func() {}, func() {})
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyEsc}, &turnCancel, startTurn, nil, func() {}, func() {})
	if m.Picker == nil || m.Picker.Kind != "rewind" {
		t.Fatalf("double Esc should open rewind picker, got %+v", m.Picker)
	}
	m.Picker = nil

	// 7. Approval modal click button
	replyCh := make(chan tools.ApprovalChoice, 1)
	m.Modal = &ApprovalState{Prompt: tools.ApprovalPrompt{ToolName: "bash", Detail: "ls"}, Reply: replyCh}
	Render(m, meta)
	if ah, ok := findHit(func(r HitRegion) bool { return r.Kind == HitApprovalChoice && r.Text == "y" }); ok {
		click(ah.ColStart, ah.Row)
		if ch := <-replyCh; ch != tools.ChoiceYes {
			t.Fatalf("clicking [y] sent %v, want ChoiceYes", ch)
		}
	} else {
		t.Fatal("expected [y] approval hotspot")
	}

	// 8. High-context [一键压缩 /compact] hotspot present
	Render(m, meta)
	if _, ok := findHit(func(r HitRegion) bool { return r.Kind == HitQuickCompact }); !ok {
		t.Fatal("expected HitQuickCompact hotspot at 80% context")
	}

	// 9. Completion popup click item
	m.Input.Set("/he")
	m.SetCompletions("slash", []CompletionItem{{Insert: "/help", Label: "/help", Detail: "help"}})
	Render(m, meta)
	if ch, ok := findHit(func(r HitRegion) bool { return r.Kind == HitCompletionItem && r.ItemIdx == 0 }); ok {
		click(5, ch.Row)
		if m.CompOpen {
			t.Fatal("clicking completion item should accept and close popup")
		}
	} else {
		t.Fatal("expected HitCompletionItem hotspot")
	}
}
