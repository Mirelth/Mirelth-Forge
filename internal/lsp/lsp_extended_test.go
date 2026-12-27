package lsp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApplyWorkspaceEditMultiFileAndReverseOrderAndCRLF(t *testing.T) {
	cwd := t.TempDir()
	aPath := filepath.Join(cwd, "a.go")
	bPath := filepath.Join(cwd, "b.go")
	if err := os.WriteFile(aPath, []byte("foo bar\r\nfoo baz\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bPath, []byte("call(foo)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	edit := lspWorkspaceEdit{
		Changes: map[string][]lspTextEdit{
			fileURI(aPath): {
				{Range: lspRange{Start: lspPosition{Line: 0, Character: 0}, End: lspPosition{Line: 0, Character: 3}}, NewText: "quux"},
				{Range: lspRange{Start: lspPosition{Line: 1, Character: 0}, End: lspPosition{Line: 1, Character: 3}}, NewText: "quux"},
			},
			fileURI(bPath): {
				{Range: lspRange{Start: lspPosition{Line: 0, Character: 5}, End: lspPosition{Line: 0, Character: 8}}, NewText: "quux"},
			},
		},
	}
	changed, total, err := ApplyWorkspaceEdit(cwd, edit)
	if err != nil {
		t.Fatalf("ApplyWorkspaceEdit: %v", err)
	}
	if len(changed) != 2 || total != 3 {
		t.Fatalf("changed=%v total=%d, want 2 files / 3 edits", changed, total)
	}
	gotA, _ := os.ReadFile(aPath)
	if string(gotA) != "quux bar\r\nquux baz\r\n" {
		t.Fatalf("a.go = %q, want CRLF preserved", string(gotA))
	}
	gotB, _ := os.ReadFile(bPath)
	if string(gotB) != "call(quux)\n" {
		t.Fatalf("b.go = %q", string(gotB))
	}
}

func TestApplyWorkspaceEditRejectsOutOfWorkspacePath(t *testing.T) {
	cwd := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.go")
	_ = os.WriteFile(outside, []byte("old\n"), 0o644)
	edit := lspWorkspaceEdit{
		Changes: map[string][]lspTextEdit{
			fileURI(outside): {
				{Range: lspRange{Start: lspPosition{Line: 0, Character: 0}, End: lspPosition{Line: 0, Character: 3}}, NewText: "new"},
			},
		},
	}
	if _, _, err := ApplyWorkspaceEdit(cwd, edit); err == nil {
		t.Fatal("expected out-of-workspace edit to be rejected")
	}
	raw, _ := os.ReadFile(outside)
	if string(raw) != "old\n" {
		t.Fatalf("outside file mutated: %q", string(raw))
	}
}

func TestFormatWorkspaceSymbols(t *testing.T) {
	cwd := t.TempDir()
	p := filepath.Join(cwd, "pkg", "svc.go")
	syms := []lspSymbolInfo{{
		Name: "Handle",
		Kind: 12,
		Location: lspLocation{
			URI:   fileURI(p),
			Range: lspRange{Start: lspPosition{Line: 9, Character: 5}},
		},
	}}
	out := formatWorkspaceSymbols(cwd, syms, "Handle", 10)
	if !strings.Contains(out, "Handle (Function)") || !strings.Contains(out, "pkg/svc.go:10:6") {
		t.Fatalf("unexpected format: %s", out)
	}
}
