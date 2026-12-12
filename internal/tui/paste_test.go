package tui

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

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
		{"invalid utf8", "a\xffb\xe4\xb8", "ab"},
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

func TestUTF8PartialPrefix(t *testing.T) {
	zh := []byte("你")
	if len(zh) != 3 {
		t.Fatalf("unexpected UTF-8 length for 你: %d", len(zh))
	}
	if !utf8PartialPrefix(zh[:1]) || !utf8PartialPrefix(zh[:2]) {
		t.Fatal("incomplete multi-byte prefixes must be recognized")
	}
	if utf8PartialPrefix(zh) {
		t.Fatal("a complete rune is not a partial prefix")
	}
	for _, bad := range [][]byte{nil, {0x1b}, {0xff}, {0xe4, 0x41}} {
		if utf8PartialPrefix(bad) {
			t.Fatalf("invalid prefix %q must be rejected", bad)
		}
	}
}

func TestSplitTrailingPartial(t *testing.T) {
	paste := []byte("line\n你")
	cut := len(paste) - 1
	complete, partial := splitTrailingPartial(paste[:cut])
	if string(complete) != "line\n" {
		t.Fatalf("complete prefix = %q, want %q", complete, "line\n")
	}
	if !bytes.Equal(partial, []byte{0xe4, 0xbd}) {
		t.Fatalf("partial tail = % x, want e4 bd", partial)
	}

	if c, p := splitTrailingPartial([]byte("完全有效")); string(c) != "完全有效" || p != nil {
		t.Fatalf("valid text must not be split: %q / %q", c, p)
	}
	if c, p := splitTrailingPartial([]byte{0xff, 'A'}); c == nil || p != nil {
		t.Fatal("invalid bytes outside the tail must leave the chunk unsplit")
	}
}

func TestDetectPasteBurstAcrossUTF8Boundary(t *testing.T) {
	paste := []byte("第一行\n第二行内容你接着粘贴\nthird line")
	idx := bytes.Index(paste, []byte("你"))
	if idx < 0 {
		t.Fatal("test fixture lost its CJK character")
	}
	cut := idx + 2 // split inside 你
	text1, partial, ok := detectPasteBurst(paste[:cut], nil)
	if !ok {
		t.Fatal("multi-line chunk must be detected as a paste")
	}
	if !bytes.Equal(partial, paste[idx:idx+2]) {
		t.Fatalf("partial tail = % x, want the first two bytes of 你", partial)
	}
	if strings.ContainsRune(text1, utf8.RuneError) {
		t.Fatalf("split rune must not become U+FFFD: %q", text1)
	}
	if !strings.HasSuffix(text1, "第二行内容") {
		t.Fatalf("first paste chunk = %q", text1)
	}

	combined := append(append([]byte{}, partial...), paste[cut:]...)
	text2, rest, ok := detectPasteBurst(combined, partial)
	if !ok {
		t.Fatal("the continuation chunk must stay in paste mode")
	}
	if len(rest) != 0 {
		t.Fatalf("continuation left unexpected partial bytes: % x", rest)
	}
	if got, want := text1+text2, NormalizePasteText(string(paste)); got != want {
		t.Fatalf("reassembled paste = %q, want %q", got, want)
	}
}

func TestDetectPasteBurstKeepsNewlineAtChunkBoundary(t *testing.T) {
	paste := []byte("第一行内容\n你继续粘贴abc\n")
	idx := bytes.Index(paste, []byte("你"))
	if idx < 0 {
		t.Fatal("test fixture lost its CJK character")
	}
	text1, partial, ok := detectPasteBurst(paste[:idx+1], nil)
	if !ok {
		t.Fatal("chunk before the split rune must be detected as a paste")
	}
	if text1 != "第一行内容\n" {
		t.Fatalf("chunk newline must survive the read boundary, got %q", text1)
	}

	combined := append(append([]byte{}, partial...), paste[idx+1:]...)
	text2, rest, ok := detectPasteBurst(combined, partial)
	if !ok || len(rest) != 0 {
		t.Fatalf("continuation chunk not handled as paste: ok=%v rest=% x", ok, rest)
	}
	if got := text1 + text2; got != string(paste) {
		t.Fatalf("reassembled paste = %q, want %q", got, paste)
	}
}

func TestDetectPasteBurstRejectsEscapeLeftover(t *testing.T) {
	chunk := []byte("hello world\nsecond line")
	if _, _, ok := detectPasteBurst(chunk, []byte{0x1b, '['}); ok {
		t.Fatal("an escape sequence leftover must disable burst detection")
	}
}

func TestShortPasteStaysOnKeyPath(t *testing.T) {
	// Documented limitation: unbracketed short pastes (and pastes containing
	// ESC) cannot be told apart from typing, so terminals should support
	// bracketed paste for full shortcut immunity.
	if _, _, ok := detectPasteBurst([]byte("hi\n"), nil); ok {
		t.Fatal("short paste must not be treated as a burst")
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
