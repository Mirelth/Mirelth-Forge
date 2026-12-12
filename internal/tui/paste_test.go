package tui

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
)

func TestNormalizePasteTextCrossPlatform(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"windows crlf", "a\r\nb\rc", "a\nb\nc"},
		{"bracketed markers", "\x1b[200~x\ny\x1b[201~", "x\ny"},
		{"nul and del", "a\x00b\x7fc", "abc"},
		{"trailing newlines", "line\n\n", "line"},
		{"cjk crlf", "中文\r\n第二行", "中文\n第二行"},
		{"tabs kept", "a\tb", "a\tb"},
		{"empty", "", ""},
	}
	for _, tc := range cases {
		if got := NormalizePasteText(tc.in); got != tc.want {
			t.Errorf("%s: NormalizePasteText(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestPasteLineCount(t *testing.T) {
	if got := PasteLineCount(""); got != 0 {
		t.Fatalf("empty paste must have 0 lines, got %d", got)
	}
	if got := PasteLineCount("a\nb\nc"); got != 3 {
		t.Fatalf("expected 3 lines, got %d", got)
	}
}

func TestLooksLikePasteBurst(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"multi-line paste", "line one\rline two\r\nline three", true},
		{"trailing newline paste", "hello world\n", true},
		{"too short", "hi\n", false},
		{"no newline", "hello world", false},
		{"held enter repeat", "\r\r\r\r\r\r\r\r\r\r\r\r", false},
		{"escape sequence", "\x1b[200~pasted\ncontent\x1b[201~", false},
	}
	for _, tc := range cases {
		if got := LooksLikePasteBurst([]byte(tc.in)); got != tc.want {
			t.Errorf("%s: LooksLikePasteBurst(%q) = %v, want %v", tc.name, tc.in, got, tc.want)
		}
	}
}

func newPasteTestEngine(t *testing.T) (*runtime.Engine, context.Context) {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Yes: true})
	eng, err := runtime.NewEngine(ctx, cfg, runtime.EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	return eng, ctx
}

func pressTUIKey(t *testing.T, ctx context.Context, eng *runtime.Engine, m *Model, k KeyEvent) bool {
	t.Helper()
	var turnCancel context.CancelFunc
	return handleKeyEvent(ctx, eng, m, k, &turnCancel,
		func(string) {}, func(string, string) {},
		func() {}, func() {})
}

func TestBracketedPasteIsInsertedVerbatim(t *testing.T) {
	eng, ctx := newPasteTestEngine(t)
	m := NewModel(100, 30)

	pressTUIKey(t, ctx, eng, m, KeyEvent{Kind: KeyPaste, Text: "/clear\nsecond line\n"})
	if got, want := m.Input.Text(), "/clear\nsecond line"; got != want {
		t.Fatalf("pasted text not inserted verbatim: got %q want %q", got, want)
	}
	if len(m.Entries) != 0 {
		t.Fatalf("pasted text must not execute commands, got %d entries", len(m.Entries))
	}
}

func TestCtrlVPastesClipboardTextWithoutShortcuts(t *testing.T) {
	oldText, oldImage := readClipboardText, readClipboardImage
	t.Cleanup(func() { readClipboardText, readClipboardImage = oldText, oldImage })
	readClipboardText = func() (string, error) { return "/clear\r\nsecond line\r\n", nil }
	readClipboardImage = func(string) (string, error) {
		t.Fatal("image paste must not run when clipboard text exists")
		return "", nil
	}

	eng, ctx := newPasteTestEngine(t)
	m := NewModel(100, 30)
	pressTUIKey(t, ctx, eng, m, KeyEvent{Kind: KeyCtrlV})

	if got, want := m.Input.Text(), "/clear\nsecond line"; got != want {
		t.Fatalf("Ctrl+V text got %q want %q", got, want)
	}
	if len(m.Entries) != 0 {
		t.Fatalf("Ctrl+V text must not execute commands, got %d entries", len(m.Entries))
	}
	if !strings.Contains(m.StatusNote, "2 行") {
		t.Fatalf("paste status note must report line count, got %q", m.StatusNote)
	}
}

func TestCtrlVFallsBackToImagePaste(t *testing.T) {
	oldText, oldImage := readClipboardText, readClipboardImage
	t.Cleanup(func() { readClipboardText, readClipboardImage = oldText, oldImage })
	readClipboardText = func() (string, error) { return "", errors.New("no text") }
	readClipboardImage = func(string) (string, error) { return "/tmp/forge-paste.png", nil }

	eng, ctx := newPasteTestEngine(t)
	m := NewModel(100, 30)
	pressTUIKey(t, ctx, eng, m, KeyEvent{Kind: KeyCtrlV})

	if len(m.PendingImages) != 1 || m.PendingImages[0] != "/tmp/forge-paste.png" {
		t.Fatalf("expected image paste fallback, got %#v", m.PendingImages)
	}
}

func TestCtrlOTogglesToolOutput(t *testing.T) {
	eng, ctx := newPasteTestEngine(t)
	m := NewModel(100, 30)
	m.AppendToolCall("bash")
	m.AppendToolResult(strings.Repeat("output\n", 20))

	pressTUIKey(t, ctx, eng, m, KeyEvent{Kind: KeyCtrlO})
	if !m.ShowToolOutput {
		t.Fatal("Ctrl+O must expand tool output")
	}
	pressTUIKey(t, ctx, eng, m, KeyEvent{Kind: KeyCtrlO})
	if m.ShowToolOutput {
		t.Fatal("second Ctrl+O must fold tool output")
	}
}
