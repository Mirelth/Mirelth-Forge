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

func TestEditFileMissDiagnoseClosestBlockAndIndentDifference(t *testing.T) {
	dir := t.TempDir()
	orig := "package x\n\nfunc calculate(a, b int) int {\n    total := a + b\n    return total\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "closest.go"), []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newEditFileTool(dir, nil)
	res := runSimpleTool(t, tool, map[string]any{
		"path":    "closest.go",
		"old_str": "func calculate(a, b int) int {\n\ttotal := a + b\n\treturn totel\n}",
		"new_str": "func calculate(a, b int) int {\n\ttotal := a + b\n\treturn total * 2\n}",
	})
	if !res.IsError {
		t.Fatalf("expected match failure for typo, got %+v", res)
	}
	for _, want := range []string{"最接近 old_str 的代码块", "文件第 3-6 行", "缩进差异", "Tab", "内容不完全一致", "read_file"} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("hint missing %q:\n%s", want, res.Content)
		}
	}
	if !strings.Contains(res.Content, "文件使用空格缩进") || !strings.Contains(res.Content, "old_str 使用 Tab") {
		t.Fatalf("expected explicit Tab-vs-space indentation hint:\n%s", res.Content)
	}
	mustUnchanged(t, filepath.Join(dir, "closest.go"), orig)
}

func TestEditFileMissDiagnoseClosestSingleLineRange(t *testing.T) {
	dir := t.TempDir()
	orig := "alpha\nbeta\n    value := computeTotal(items)\ngamma\n"
	path := filepath.Join(dir, "single.go")
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newEditFileTool(dir, nil)
	res := runSimpleTool(t, tool, map[string]any{
		"path":    "single.go",
		"old_str": "\tvalue := computeTotl(items)",
		"new_str": "\tvalue := computeTotal(items) + 1",
	})
	if !res.IsError {
		t.Fatalf("expected miss for typo line, got %+v", res)
	}
	for _, want := range []string{"最接近 old_str 的代码块", "文件第 3 行", "相似度", "缩进差异", "文件行首缩进为4 个空格", "old_str 为1 个 Tab", "read_file"} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("hint missing %q:\n%s", want, res.Content)
		}
	}
	mustUnchanged(t, path, orig)
}

func TestEditFileMissDiagnoseBlankLinesUseOriginalOldStrLineNumber(t *testing.T) {
	dir := t.TempDir()
	orig := "func calc() int {\n    total := a + b\n\n    extra := 2\n    return total\n}\n"
	path := filepath.Join(dir, "blank.go")
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newEditFileTool(dir, nil)
	res := runSimpleTool(t, tool, map[string]any{
		"path":    "blank.go",
		"old_str": "func calc() int {\n    total := a + b\n\n    extra := 3\n    return total\n}",
		"new_str": "func calc() int {\n    total := a + b\n\n    extra := 2 + 1\n    return total\n}",
	})
	if !res.IsError {
		t.Fatalf("expected miss for changed value, got %+v", res)
	}
	for _, want := range []string{"最接近 old_str 的代码块", "文件第 1-6 行", "old_str 第 4 行与文件第 4 行内容不完全一致", "read_file"} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("hint missing %q:\n%s", want, res.Content)
		}
	}
	if strings.Contains(res.Content, "old_str 第 3 行") {
		t.Fatalf("blank old_str line must not shift reported line number:\n%s", res.Content)
	}
	mustUnchanged(t, path, orig)
}

func TestEditFileMissDiagnoseClosestBlockWithoutIndentHintsStillReportsRange(t *testing.T) {
	dir := t.TempDir()
	orig := "func first() int {\n\treturn 100\n}\n\nfunc second() int {\n\tcount := 0\n\tfor i := 0; i < 10; i++ {\n\t\tcount += i\n\t}\n\treturn count\n}\n"
	path := filepath.Join(dir, "block.go")
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newEditFileTool(dir, nil)
	res := runSimpleTool(t, tool, map[string]any{
		"path":    "block.go",
		"old_str": "func second() int {\n\tcount := 0\n\tfor i := 0; i < 10; i++ {\n\t\tcount += j\n\t}\n\treturn count\n}",
		"new_str": "func second() int {\n\tcount := 0\n\tfor i := 0; i < 10; i++ {\n\t\tcount += i\n\t}\n\treturn count + 1\n}",
	})
	if !res.IsError {
		t.Fatalf("expected miss for changed variable, got %+v", res)
	}
	for _, want := range []string{"最接近 old_str 的代码块", "文件第 5-11 行", "old_str 第 4 行与文件第 8 行内容不完全一致", "read_file"} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("hint missing %q:\n%s", want, res.Content)
		}
	}
	if strings.Contains(res.Content, "缩进差异") {
		t.Fatalf("matching indentation should not report indentation differences:\n%s", res.Content)
	}
	mustUnchanged(t, path, orig)
}

func TestMultiEditAtomicSuccessAndRollbackOnFailure(t *testing.T) {
	dir := t.TempDir()
	orig := "alpha = 1\r\nbeta = 2\r\ngamma = 3\r\n"
	path := filepath.Join(dir, "cfg.ini")
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	guard := &Guard{Files: NewFileReadTracker()}
	guard.Files.Record(path, []byte(orig))
	tool := newMultiEditTool(dir, guard)

	// Failure on the 2nd hunk must leave the file completely untouched.
	resFail := runSimpleTool(t, tool, map[string]any{
		"path": "cfg.ini",
		"edits": []any{
			map[string]any{"old_str": "alpha = 1", "new_str": "alpha = 10"},
			map[string]any{"old_str": "nonexistent = 99", "new_str": "nope = 0"},
		},
	})
	if !resFail.IsError || !strings.Contains(resFail.Content, "第 2 处修改失败") {
		t.Fatalf("expected atomic failure on hunk 2, got %+v", resFail)
	}
	mustUnchanged(t, path, orig)

	// Successful multi-hunk edit applies all edits atomically and preserves CRLF.
	resOK := runSimpleTool(t, tool, map[string]any{
		"path": "cfg.ini",
		"edits": []any{
			map[string]any{"old_str": "alpha = 1", "new_str": "alpha = 10"},
			map[string]any{"old_str": "gamma = 3", "new_str": "gamma = 30"},
		},
	})
	if resOK.IsError {
		t.Fatalf("expected multi_edit success, got %+v", resOK)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "alpha = 10\r\nbeta = 2\r\ngamma = 30\r\n"
	if string(got) != want {
		t.Fatalf("content = %q, want %q", string(got), want)
	}
	if err := guard.Files.CheckNotStale(path); err != nil {
		t.Fatalf("guard.Files tracker not updated after multi_edit: %v", err)
	}
}
