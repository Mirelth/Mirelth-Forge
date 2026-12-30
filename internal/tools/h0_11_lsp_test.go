package tools

import (
	"os"
	"path/filepath"
	"testing"
)

func TestH011LSPCodeActionListModeReadOnly(t *testing.T) {
	dir := t.TempDir()
	gt := &guardedTool{inner: newLSPCodeActionTool(dir), readOnly: false}
	if !gt.isEffectiveReadOnly(map[string]any{"path": "a.go", "line": 1, "character": 1}) {
		t.Fatal("lsp_code_action list mode should be read-only")
	}
	if gt.isEffectiveReadOnly(map[string]any{"path": "a.go", "line": 1, "character": 1, "apply_index": 1}) {
		t.Fatal("lsp_code_action apply mode must remain a write")
	}
}

func TestH011RecordLSPChangedFilesUpdatesTracker(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.go")
	b := filepath.Join(dir, "b.go")
	if err := os.WriteFile(a, []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte("package b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	guard := &Guard{Files: NewFileReadTracker()}
	recordLSPChangedFiles(guard, dir, "✓ 已重命名为 \"X\"（2 个文件，3 处修改）：a.go, b.go")
	for _, p := range []string{a, b} {
		if !guard.Files.Known(p) {
			t.Fatalf("%s should be recorded after LSP write", p)
		}
		if err := guard.Files.CheckNotStale(p); err != nil {
			t.Fatalf("%s stale after LSP write: %v", p, err)
		}
	}
	// A subsequent edit_file on the LSP-touched file must pass the read-before-write guard.
	edit := newEditFileTool(dir, guard)
	res, err := edit.fn(nil, map[string]any{"path": "a.go", "old_str": "package a", "new_str": "package aa"})
	if err != nil || res.IsError {
		t.Fatalf("edit after LSP write rejected: %v %+v", err, res)
	}
}
