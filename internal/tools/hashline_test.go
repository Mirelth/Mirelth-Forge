package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHashlineReadAndAnchoredEditAndMultiEdit(t *testing.T) {
	dir := t.TempDir()
	orig := "alpha\nbeta\ngamma\ndelta\nepsilon\n"
	path := filepath.Join(dir, "sample.txt")
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}

	// read_file(hashlines=true) emits 1-based line#xxx anchors.
	readTool := newReadFileTool(dir, nil)
	res := runSimpleTool(t, readTool, map[string]any{"path": "sample.txt", "hashlines": true})
	if res.IsError {
		t.Fatalf("read_file hashlines failed: %s", res.Content)
	}
	hBeta := lineHash("beta")
	hDelta := lineHash("delta")
	hEps := lineHash("epsilon")
	if !strings.Contains(res.Content, "2#"+hBeta+" | beta") {
		t.Fatalf("missing expected hash anchor in read_file output:\n%s", res.Content)
	}

	// Hash mismatch fails closed without modifying the file.
	editTool := newEditFileTool(dir, nil)
	badRes := runSimpleTool(t, editTool, map[string]any{
		"path":         "sample.txt",
		"start_anchor": "2#000",
		"new_str":      "BETA",
	})
	if !badRes.IsError || !strings.Contains(badRes.Content, "#"+hBeta) {
		t.Fatalf("expected hash mismatch diagnostic mentioning #%s, got %+v", hBeta, badRes)
	}
	mustUnchanged(t, path, orig)

	// Single-line anchor replacement succeeds.
	okSingle := runSimpleTool(t, editTool, map[string]any{
		"path":         "sample.txt",
		"start_anchor": "2#" + hBeta,
		"new_str":      "BETA",
	})
	if okSingle.IsError {
		t.Fatalf("single anchor edit failed: %+v", okSingle)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "alpha\nBETA\ngamma\ndelta\nepsilon\n" {
		t.Fatalf("after single anchor edit = %q", string(got))
	}

	// Reset and test range anchor replacement.
	_ = os.WriteFile(path, []byte(orig), 0o644)
	okRange := runSimpleTool(t, editTool, map[string]any{
		"path":         "sample.txt",
		"start_anchor": "2#" + hBeta,
		"end_anchor":   "4#" + hDelta,
		"new_str":      "MIDDLE",
	})
	if okRange.IsError {
		t.Fatalf("range anchor edit failed: %+v", okRange)
	}
	got, _ = os.ReadFile(path)
	if string(got) != "alpha\nMIDDLE\nepsilon\n" {
		t.Fatalf("after range anchor edit = %q", string(got))
	}

	// Reset and test multi_edit with original-line anchors where hunk 1 expands lines.
	_ = os.WriteFile(path, []byte(orig), 0o644)
	multiTool := newMultiEditTool(dir, nil)
	okMulti := runSimpleTool(t, multiTool, map[string]any{
		"path": "sample.txt",
		"edits": []any{
			map[string]any{"start_anchor": "2#" + hBeta, "new_str": "BETA-1\nBETA-2\nBETA-3"},
			map[string]any{"start_anchor": "5#" + hEps, "new_str": "EPSILON"},
		},
	})
	if okMulti.IsError {
		t.Fatalf("multi_edit anchor failed: %+v", okMulti)
	}
	got, _ = os.ReadFile(path)
	want := "alpha\nBETA-1\nBETA-2\nBETA-3\ngamma\ndelta\nEPSILON\n"
	if string(got) != want {
		t.Fatalf("after multi anchor edit = %q, want %q", string(got), want)
	}
}

func TestHashlineMultiEditRejectsOverlapAndMismatchAtomically(t *testing.T) {
	dir := t.TempDir()
	orig := "l1\nl2\nl3\nl4\n"
	path := filepath.Join(dir, "o.txt")
	_ = os.WriteFile(path, []byte(orig), 0o644)
	multiTool := newMultiEditTool(dir, nil)

	overlap := runSimpleTool(t, multiTool, map[string]any{
		"path": "o.txt",
		"edits": []any{
			map[string]any{"start_anchor": "1#" + lineHash("l1"), "end_anchor": "3#" + lineHash("l3"), "new_str": "x"},
			map[string]any{"start_anchor": "2#" + lineHash("l2"), "end_anchor": "4#" + lineHash("l4"), "new_str": "y"},
		},
	})
	if !overlap.IsError || !strings.Contains(overlap.Content, "重叠") {
		t.Fatalf("expected overlap error, got %+v", overlap)
	}
	mustUnchanged(t, path, orig)
}

func TestH12BareAnchorRejectedAndUnreadEditBlocked(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	orig := "one\ntwo\n"
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	// Bare line number without hash must be rejected.
	res := runSimpleTool(t, newEditFileTool(dir, nil), map[string]any{
		"path": "a.txt", "start_anchor": "2", "new_str": "TWO",
	})
	if !res.IsError || !strings.Contains(res.Content, "必须包含 #") {
		t.Fatalf("bare line anchor must be rejected, got %+v", res)
	}
	mustUnchanged(t, path, orig)

	// Guarded edit without a prior read must fail closed.
	guard := &Guard{Files: NewFileReadTracker()}
	res = runSimpleTool(t, newEditFileTool(dir, guard), map[string]any{
		"path": "a.txt", "old_str": "two", "new_str": "TWO",
	})
	if !res.IsError || !strings.Contains(res.Content, "尚未读取文件") {
		t.Fatalf("unread edit must be rejected, got %+v", res)
	}
	// After @file-style pre-injection Record(abs) the edit is allowed.
	guard.Files.Record(path, []byte(orig))
	res = runSimpleTool(t, newEditFileTool(dir, guard), map[string]any{
		"path": "a.txt", "old_str": "two", "new_str": "TWO",
	})
	if res.IsError {
		t.Fatalf("pre-recorded file edit should succeed, got %+v", res)
	}
}

func TestH12ApplyPatchPreservesBOMAndForgetsDeleted(t *testing.T) {
	dir := t.TempDir()
	guard := &Guard{Files: NewFileReadTracker()}
	ap := newApplyPatchTool(dir, guard)
	path := filepath.Join(dir, "bom.txt")
	// UTF-8 BOM + content.
	raw := append([]byte{0xEF, 0xBB, 0xBF}, []byte("alpha\nbeta\n")...)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	guard.Files.Record(path, raw)
	patch := "*** Begin Patch\n*** Update File: bom.txt\n@@ -1,2 +1,2 @@\n alpha\n-beta\n+BETA\n*** End Patch"
	res := runSimpleTool(t, ap, map[string]any{"patch": patch})
	if res.IsError {
		t.Fatalf("apply_patch with BOM failed: %s", res.Content)
	}
	got, _ := os.ReadFile(path)
	if len(got) < 3 || got[0] != 0xEF || got[1] != 0xBB || got[2] != 0xBF {
		t.Fatalf("UTF-8 BOM was not preserved: %x", got)
	}
	if !strings.Contains(string(got), "BETA") {
		t.Fatalf("patch not applied: %q", got)
	}
	// Deleting a tracked file must clear its tracking.
	del := "*** Begin Patch\n*** Delete File: bom.txt\n*** End Patch"
	if res := runSimpleTool(t, ap, map[string]any{"patch": del}); res.IsError {
		t.Fatalf("delete failed: %s", res.Content)
	}
	if guard.Files.Known(path) {
		t.Fatal("deleted file should no longer be tracked")
	}
}

func TestH12ComputerRegionAllowsNegativeSecondaryCoords(t *testing.T) {
	r, err := parseComputerRegion(map[string]any{
		"region": map[string]any{"x": -1920, "y": -120, "width": 800, "height": 600},
	})
	if err != nil || r == nil || r.X != -1920 || r.Y != -120 {
		t.Fatalf("negative secondary-screen region should be accepted: r=%+v err=%v", r, err)
	}
	if _, err := parseComputerRegion(map[string]any{
		"region": map[string]any{"x": 0, "y": 0, "width": 0, "height": 10},
	}); err == nil {
		t.Fatal("zero width must still be rejected")
	}
}
