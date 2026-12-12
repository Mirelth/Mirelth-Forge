package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGrepContentModesAndCaseSensitivity(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("Alpha\nbeta alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.go"), []byte("alpha alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newGrepTool(dir, nil)

	res := runSimpleTool(t, tool, map[string]any{"pattern": "alpha"})
	if res.IsError {
		t.Fatalf("grep failed: %s", res.Content)
	}
	want := "a.go:1: Alpha\na.go:2: beta alpha\nb.go:1: alpha alpha"
	if strings.TrimSpace(res.Content) != want {
		t.Fatalf("content mode mismatch:\n got: %q\nwant: %q", res.Content, want)
	}

	res = runSimpleTool(t, tool, map[string]any{"pattern": "Alpha", "case_sensitive": true})
	if res.IsError || strings.TrimSpace(res.Content) != "a.go:1: Alpha" {
		t.Fatalf("case_sensitive mismatch: %+v", res)
	}

	res = runSimpleTool(t, tool, map[string]any{"pattern": "Alpha", "output_mode": "files_with_matches", "case_sensitive": true})
	if res.IsError || strings.TrimSpace(res.Content) != "a.go" {
		t.Fatalf("files_with_matches mismatch: %+v", res)
	}

	res = runSimpleTool(t, tool, map[string]any{"pattern": "alpha", "output_mode": "count"})
	if res.IsError || strings.TrimSpace(res.Content) != "a.go:2\nb.go:2" {
		t.Fatalf("count mismatch: %+v", res)
	}

	if res := runSimpleTool(t, tool, map[string]any{"pattern": "alpha", "output_mode": "bogus"}); !res.IsError {
		t.Fatalf("expected invalid output_mode error, got %+v", res)
	}
}

func TestGrepContextMultilineAndPagination(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ctx.txt"), []byte("l1\nl2\nmatch\nl4\nl5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ml.txt"), []byte("foo\nbar\nbaz\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newGrepTool(dir, nil)

	res := runSimpleTool(t, tool, map[string]any{"pattern": "^match$", "context": 1})
	want := "ctx.txt-2- l2\nctx.txt:3: match\nctx.txt-4- l4"
	if res.IsError || strings.TrimSpace(res.Content) != want {
		t.Fatalf("context mismatch:\n got: %q\nwant: %q", res.Content, want)
	}

	res = runSimpleTool(t, tool, map[string]any{"pattern": "foo\nbar", "multiline": true})
	if res.IsError || !strings.Contains(res.Content, "ml.txt:1: foo") {
		t.Fatalf("multiline mismatch: %+v", res)
	}

	res = runSimpleTool(t, tool, map[string]any{"pattern": "l", "head_limit": 2})
	lines := strings.Split(strings.TrimSpace(res.Content), "\n")
	if len(lines) != 3 || !strings.Contains(res.Content, "还有 2 项") {
		t.Fatalf("head_limit mismatch: %q", res.Content)
	}
	res = runSimpleTool(t, tool, map[string]any{"pattern": "l", "offset": 2, "head_limit": 1})
	if first := strings.SplitN(strings.TrimSpace(res.Content), "\n", 2)[0]; first != "ctx.txt:4: l4" {
		t.Fatalf("offset mismatch: %q", res.Content)
	}
}

func TestGrepFilesWithMatchesSortsByMtime(t *testing.T) {
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "old.txt")
	newPath := filepath.Join(dir, "new.txt")
	if err := os.WriteFile(oldPath, []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newPath, []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(oldPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	res := runSimpleTool(t, newGrepTool(dir, nil), map[string]any{"pattern": "needle", "output_mode": "files_with_matches"})
	if res.IsError || strings.TrimSpace(res.Content) != "new.txt\nold.txt" {
		t.Fatalf("mtime ordering mismatch: %q", res.Content)
	}
}

func TestGrepFallbackMatchesBackendContract(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x.go"), []byte("Hello\nworld hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := grepOptions{pattern: "hello", outputMode: "content", headLimit: 100}
	res := grepWithGo(t.Context(), dir, dir, opts)
	out, found := renderGrepResult(dir, opts, res)
	if !found || strings.TrimSpace(out) != "x.go:1: Hello\nx.go:2: world hello" {
		t.Fatalf("fallback content mismatch: %q", out)
	}

	opts.outputMode = "count"
	opts.headLimit = 10
	out, found = renderGrepResult(dir, opts, grepWithGo(t.Context(), dir, dir, opts))
	if !found || out != "x.go:2" {
		t.Fatalf("fallback count mismatch: %q", out)
	}

	opts.outputMode = "files_with_matches"
	opts.caseSensitive = false
	out, found = renderGrepResult(dir, opts, grepWithGo(t.Context(), dir, dir, opts))
	if !found || out != "x.go" {
		t.Fatalf("fallback files mismatch: %q", out)
	}
}

func TestParseGrepCountLineHandlesColons(t *testing.T) {
	for _, tc := range []struct {
		in    string
		path  string
		count int
		ok    bool
	}{
		{`pkg\a.go:12`, `pkg\a.go`, 12, true},
		{`a:b.go:3`, `a:b.go`, 3, true},
		{"nope", "", 0, false},
	} {
		path, count, ok := parseGrepCountLine(tc.in)
		if ok != tc.ok || path != tc.path || count != tc.count {
			t.Fatalf("parse %q = (%q,%d,%v), want (%q,%d,%v)", tc.in, path, count, ok, tc.path, tc.count, tc.ok)
		}
	}
}

func TestGrepContextDedupePrefersMatches(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "dup.txt"), []byte("l1\nmatch-a\nmatch-b\nl4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := runSimpleTool(t, newGrepTool(dir, nil), map[string]any{"pattern": "^match", "context": 1})
	if res.IsError {
		t.Fatalf("grep failed: %s", res.Content)
	}
	lines := strings.Split(strings.TrimSpace(res.Content), "\n")
	want := []string{
		"dup.txt-1- l1",
		"dup.txt:2: match-a",
		"dup.txt:3: match-b",
		"dup.txt-4- l4",
	}
	if len(lines) != len(want) {
		t.Fatalf("expected no duplicate lines, got %q", res.Content)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Fatalf("line %d = %q, want %q (full: %q)", i, lines[i], want[i], res.Content)
		}
	}
}

func TestGrepOffsetBeyondTotal(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := runSimpleTool(t, newGrepTool(dir, nil), map[string]any{"pattern": "needle", "offset": 99})
	if res.IsError {
		t.Fatalf("grep failed: %s", res.Content)
	}
	if !strings.Contains(res.Content, "超出结果总数") || !strings.Contains(res.Content, "99") {
		t.Fatalf("missing explicit offset-beyond message: %q", res.Content)
	}
}

func TestBuildRGArgs(t *testing.T) {
	args := buildRGArgs(grepOptions{pattern: "needle", outputMode: "content", context: 2, multiline: true}, "sub")
	joined := strings.Join(args, " ")
	for _, want := range []string{"--json", "-C 2", "--multiline", "--ignore-case", "--", "needle sub"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("content args missing %q: %v", want, args)
		}
	}
	if args[len(args)-3] != "--" || args[len(args)-2] != "needle" || args[len(args)-1] != "sub" {
		t.Fatalf("pattern and target must follow --: %v", args)
	}

	args = buildRGArgs(grepOptions{pattern: "needle", outputMode: "content", caseSensitive: true, glob: "*.go"}, ".")
	joined = strings.Join(args, " ")
	if strings.Contains(joined, "--ignore-case") || !strings.Contains(joined, "-g *.go") {
		t.Fatalf("case-sensitive/glob args wrong: %v", args)
	}

	args = buildRGArgs(grepOptions{pattern: "needle", outputMode: "files_with_matches"}, ".")
	if joined := strings.Join(args, " "); !strings.Contains(joined, "--files-with-matches") || strings.Contains(joined, "--json") {
		t.Fatalf("files mode args wrong: %v", args)
	}
	args = buildRGArgs(grepOptions{pattern: "needle", outputMode: "count", multiline: true}, ".")
	if joined := strings.Join(args, " "); !strings.Contains(joined, "--count-matches") || !strings.Contains(joined, "--multiline") {
		t.Fatalf("count mode args wrong: %v", args)
	}
}
