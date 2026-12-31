//go:build !windows

package lsp

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestH011ApplyWorkspaceEditRollsBackOnWriteFailure(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires non-root unix directory permissions")
	}
	cwd := t.TempDir()
	aPath := filepath.Join(cwd, "a.go")
	roDir := filepath.Join(cwd, "ro")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bPath := filepath.Join(roDir, "b.go")
	if err := os.WriteFile(aPath, []byte("oldA\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bPath, []byte("oldB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	edit := lspWorkspaceEdit{
		Changes: map[string][]lspTextEdit{
			fileURI(aPath): {{Range: lspRange{Start: lspPosition{Line: 0, Character: 0}, End: lspPosition{Line: 0, Character: 4}}, NewText: "newA"}},
			fileURI(bPath): {{Range: lspRange{Start: lspPosition{Line: 0, Character: 0}, End: lspPosition{Line: 0, Character: 4}}, NewText: "newB"}},
		},
	}
	// Make the second file read-only so writing it fails after a.go was written.
	if err := os.Chmod(bPath, 0o444); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(bPath, 0o644)
	_, _, err := ApplyWorkspaceEdit(cwd, edit)
	if err == nil {
		t.Fatal("expected write failure in read-only directory")
	}
	rawA, _ := os.ReadFile(aPath)
	if strings.TrimSpace(string(rawA)) != "oldA" {
		t.Fatalf("a.go was not rolled back after partial failure: %q", rawA)
	}
	rawB, _ := os.ReadFile(bPath)
	if strings.TrimSpace(string(rawB)) != "oldB" {
		t.Fatalf("b.go should remain unchanged: %q", rawB)
	}
}
