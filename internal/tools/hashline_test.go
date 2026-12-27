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
