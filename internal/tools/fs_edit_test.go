package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustUnchanged(t *testing.T, path string, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("file changed on failed edit:\n got: %q\nwant: %q", string(got), want)
	}
}

func TestEditFileMissHintBlankLineAndIndent(t *testing.T) {
	dir := t.TempDir()
	orig := "func foo() {\n\treturn 1\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newEditFileTool(dir, nil)
	res := runSimpleTool(t, tool, map[string]any{
		"path":    "a.go",
		"old_str": "func foo() {\n\treturn 1\n\n}",
		"new_str": "func foo() {\n\treturn 2\n}",
	})
	if !res.IsError {
		t.Fatalf("expected miss for extra blank line, got %+v", res)
	}
	for _, want := range []string{"第 1-3 行", "忽略缩进/空白/空行", "空行", "read_file"} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("hint missing %q:\n%s", want, res.Content)
		}
	}
	mustUnchanged(t, filepath.Join(dir, "a.go"), orig)
}

func TestEditFileMissHintWhitespaceOnlyDifferenceInsideLine(t *testing.T) {
	dir := t.TempDir()
	orig := "    x = compute(a, b)\n"
	if err := os.WriteFile(filepath.Join(dir, "b.go"), []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newEditFileTool(dir, nil)
	res := runSimpleTool(t, tool, map[string]any{
		"path":    "b.go",
		"old_str": "compute(a,b)",
		"new_str": "compute(a,b)+1",
	})
	if !res.IsError {
		t.Fatalf("expected miss for inner whitespace difference, got %+v", res)
	}
	for _, want := range []string{"文件第 1 行", "忽略空白后包含相同片段", "整行", "read_file"} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("hint missing %q:\n%s", want, res.Content)
		}
	}
	mustUnchanged(t, filepath.Join(dir, "b.go"), orig)
}

func TestEditFileMissHintAbsentText(t *testing.T) {
	dir := t.TempDir()
	orig := "alpha\nbeta\ngamma\n"
	if err := os.WriteFile(filepath.Join(dir, "c.go"), []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newEditFileTool(dir, nil)
	res := runSimpleTool(t, tool, map[string]any{
		"path":    "c.go",
		"old_str": "zzzz-not-present",
		"new_str": "nope",
	})
	if !res.IsError {
		t.Fatalf("expected miss, got %+v", res)
	}
	for _, want := range []string{"未发现近似片段", "文件共 4 行", "read_file"} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("hint missing %q:\n%s", want, res.Content)
		}
	}
	if strings.Contains(res.Content, "包含相同片段") {
		t.Fatalf("absent text must not claim a partial match:\n%s", res.Content)
	}
	mustUnchanged(t, filepath.Join(dir, "c.go"), orig)
}

func TestEditFileMissHintWhitespaceOnlyOldStr(t *testing.T) {
	dir := t.TempDir()
	orig := "one\ntwo\n"
	path := filepath.Join(dir, "d.go")
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newEditFileTool(dir, nil)
	res := runSimpleTool(t, tool, map[string]any{
		"path":    "d.go",
		"old_str": "   \n\t\n",
		"new_str": "x",
	})
	if !res.IsError || !strings.Contains(res.Content, "只包含空白字符") {
		t.Fatalf("expected whitespace-only hint, got %+v", res)
	}
	mustUnchanged(t, path, orig)
}

func TestEditFileFuzzyStillWorksAndNotesWhitespace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "e.go")
	if err := os.WriteFile(path, []byte("func a() {\n\t\treturn 1\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newEditFileTool(dir, nil)
	res := runSimpleTool(t, tool, map[string]any{
		"path":    "e.go",
		"old_str": "return   1",
		"new_str": "return 2",
	})
	if res.IsError || !strings.Contains(res.Content, "模糊匹配") || !strings.Contains(res.Content, "已忽略空白/缩进差异") {
		t.Fatalf("expected fuzzy edit with whitespace note, got %+v", res)
	}
	got, _ := os.ReadFile(path)
	if !strings.Contains(string(got), "return 2") {
		t.Fatalf("fuzzy edit did not update file: %q", string(got))
	}
}
