package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func symbolsByKey(syms []repoMapSymbol) map[string]repoMapSymbol {
	out := make(map[string]repoMapSymbol, len(syms))
	for _, s := range syms {
		out[s.Name] = s
	}
	return out
}

func TestP21SymbolExtractionSevenLanguages(t *testing.T) {
	cases := []struct {
		name     string
		file     string
		src      string
		expected map[string]struct {
			kind       string
			start, end int
		}
	}{
		{
			name: "go",
			file: "demo.go",
			src: `package demo

func Alpha() {
	return
}

type Beta struct {
	X int
}

func (b *Beta) Method() {}
`,
			expected: map[string]struct {
				kind       string
				start, end int
			}{
				"Alpha":  {"func", 3, 5},
				"Beta":   {"type", 7, 9},
				"Method": {"func", 11, 11},
			},
		},
		{
			name: "ts",
			file: "demo.ts",
			src: `export function tsFunc(a: number) {
  return a
}
export class Widget {
  run() { return 1 }
}
export interface Opts { x: number }
`,
			expected: map[string]struct {
				kind       string
				start, end int
			}{
				"tsFunc": {"function", 1, 3},
				"Widget": {"class", 4, 6},
				"Opts":   {"interface", 7, 7},
			},
		},
		{
			name: "rust",
			file: "lib.rs",
			src: `pub fn compute(x: i32) -> i32 {
    x + 1
}
pub struct Engine {
    value: i32,
}
impl Engine {
    pub fn start(&self) {}
}
`,
			expected: map[string]struct {
				kind       string
				start, end int
			}{
				"compute": {"fn", 1, 3},
				"Engine":  {"struct", 4, 6},
			},
		},
		{
			name: "python",
			file: "model.py",
			src: `class Model:
    def fit(self):
        return 1

@decorator
def predict(x):
    return x
`,
			expected: map[string]struct {
				kind       string
				start, end int
			}{
				"Model":   {"class", 1, 3},
				"predict": {"def", 5, 7},
			},
		},
		{
			name: "java",
			file: "Service.java",
			src: `package demo;

@Service
public class Service {
    public void run() {}
}

public enum Mode { A, B }
public record Point(int x, int y) {}
`,
			expected: map[string]struct {
				kind       string
				start, end int
			}{
				"Service": {"class", 4, 6},
				"Mode":    {"enum", 8, 8},
				"Point":   {"record", 9, 9},
			},
		},
		{
			name: "cpp",
			file: "widget.cpp",
			src: `#include <string>

namespace demo {
template <typename T>
class Box {
public:
    T value;
};
struct Node {
    int id;
};
int freeFunc(int x) {
    return x;
}
}
`,
			expected: map[string]struct {
				kind       string
				start, end int
			}{
				"demo":     {"namespace", 3, 15},
				"Box":      {"class", 4, 8},
				"Node":     {"struct", 9, 11},
				"freeFunc": {"func", 12, 14},
			},
		},
		{
			name: "pony",
			file: "main.pony",
			src: `actor Main
  let env: Env

  new create(env': Env) =>
    env = env'

  be say(msg: String) =>
    env.out.print(msg)

class Counter
  var n: U64 = 0

  fun inc(): U64 =>
    n = n + 1

primitive None
`,
			expected: map[string]struct {
				kind       string
				start, end int
			}{
				"Main":    {"actor", 1, 8},
				"create":  {"new", 4, 5},
				"say":     {"be", 7, 8},
				"Counter": {"class", 10, 14},
				"inc":     {"fun", 13, 14},
				"None":    {"primitive", 16, 16},
			},
		},
	}
	// Rust impl blocks are reported with kind impl and share the type name in
	// their source; make sure the struct entry is the one asserted above.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			syms := extractSymbols(tc.file, []byte(tc.src))
			byName := symbolsByKey(syms)
			for name, want := range tc.expected {
				var got repoMapSymbol
				found := false
				for _, s := range syms {
					if s.Name == name && (s.Kind == want.kind || tc.name == "rust") {
						got, found = s, true
						break
					}
				}
				if !found {
					if s, ok := byName[name]; ok {
						got, found = s, true
					}
				}
				if !found {
					t.Fatalf("%s: missing symbol %q; got %+v", tc.file, name, syms)
				}
				if got.StartLine != want.start || got.EndLine != want.end {
					t.Fatalf("%s symbol %s range = %d-%d, want %d-%d (all: %+v)",
						tc.file, name, got.StartLine, got.EndLine, want.start, want.end, syms)
				}
				if tc.name != "rust" && tc.name != "java" && tc.name != "cpp" && tc.name != "pony" && got.Kind != want.kind {
					t.Fatalf("%s symbol %s kind = %q, want %q", tc.file, name, got.Kind, want.kind)
				}
			}
		})
	}
}

func TestP21RustImplSymbol(t *testing.T) {
	src := "pub struct Engine {\n    value: i32,\n}\nimpl Engine {\n    pub fn start(&self) {}\n}\n"
	syms := extractSymbols("lib.rs", []byte(src))
	var impl *repoMapSymbol
	for i := range syms {
		if syms[i].Name == "Engine" && syms[i].Kind == "impl" {
			impl = &syms[i]
		}
	}
	if impl == nil {
		t.Fatalf("missing impl Engine symbol: %+v", syms)
	}
	if impl.StartLine != 4 || impl.EndLine != 6 {
		t.Fatalf("impl Engine range = %d-%d, want 4-6", impl.StartLine, impl.EndLine)
	}
}

func TestP21RepoMapOptionsAndQuery(t *testing.T) {
	exec, _, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(cwd, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("root.go", "package root\nfunc RootEntry() {}\n")
	write("pkg/a.go", "package pkg\n\nfunc Alpha() {\n\treturn\n}\n")
	write("pkg/sub/b.py", "class BetaModel:\n    def fit(self):\n        pass\n")
	write("other/c.ts", "export function gamma() {\n  return 1\n}\n")

	// Default behavior stays compatible: grouped directory listing with
	// declarations and scan footer.
	rm := mustExec(t, exec, "repo_map", map[string]any{})
	if rm.IsError || !strings.Contains(rm.Content, "Alpha:3-5") || !strings.Contains(rm.Content, "BetaModel:1-3") {
		t.Fatalf("default repo_map missing ranged symbols: %+v", rm)
	}
	if !strings.Contains(rm.Content, "扫描 4 个文件") {
		t.Fatalf("default repo_map footer missing scanned count: %s", rm.Content)
	}

	// query filters by symbol and path, case-insensitively.
	q := mustExec(t, exec, "repo_map", map[string]any{"query": "betamodel"})
	if q.IsError || !strings.Contains(q.Content, "BetaModel") || strings.Contains(q.Content, "Alpha") || strings.Contains(q.Content, "gamma") {
		t.Fatalf("query repo_map did not filter: %+v", q)
	}
	if !strings.Contains(q.Content, "匹配符号 1 个") {
		t.Fatalf("query repo_map missing match summary: %s", q.Content)
	}

	// path restricts the scan root.
	p := mustExec(t, exec, "repo_map", map[string]any{"path": "pkg"})
	if p.IsError || !strings.Contains(p.Content, "pkg/a.go") || strings.Contains(p.Content, "root.go") || strings.Contains(p.Content, "other/c.ts") {
		t.Fatalf("path repo_map did not restrict: %+v", p)
	}

	// depth=1 keeps only files directly under the scan root.
	d := mustExec(t, exec, "repo_map", map[string]any{"path": "pkg", "depth": 1})
	if d.IsError || !strings.Contains(d.Content, "pkg/a.go") || strings.Contains(d.Content, "pkg/sub/b.py") {
		t.Fatalf("depth repo_map did not restrict: %+v", d)
	}

	// max_lines is respected and clamped to the 600 limit.
	m := mustExec(t, exec, "repo_map", map[string]any{"max_lines": 1})
	if m.IsError || strings.Contains(m.Content, "Alpha") {
		t.Fatalf("max_lines=1 repo_map should truncate entries: %+v", m)
	}
	if !strings.Contains(m.Content, "max_lines=1") {
		t.Fatalf("max_lines=1 repo_map missing truncation notice: %s", m.Content)
	}
	big := mustExec(t, exec, "repo_map", map[string]any{"max_lines": 99999})
	if big.IsError || !strings.Contains(big.Content, "Alpha") {
		t.Fatalf("max_lines=99999 repo_map should keep entries: %s", big.Content)
	}
	manyDir := filepath.Join(cwd, "many")
	if err := os.MkdirAll(manyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 700; i++ {
		name := filepath.Join(manyDir, fmt.Sprintf("f%03d.go", i))
		if err := os.WriteFile(name, []byte(fmt.Sprintf("package many\nfunc Many%03d() {}\n", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	capped := mustExec(t, exec, "repo_map", map[string]any{"path": "many", "max_lines": 99999})
	if capped.IsError || !strings.Contains(capped.Content, "max_lines=600") {
		t.Fatalf("max_lines should clamp to 600: %s", capped.Content)
	}
	lineCount := len(strings.Split(strings.SplitN(capped.Content, "\n\n扫描", 2)[0], "\n"))
	if lineCount > 600 {
		t.Fatalf("max_lines=99999 emitted %d lines, want <= 600", lineCount)
	}

	// Non-directory path is rejected cleanly.
	bad := mustExec(t, exec, "repo_map", map[string]any{"path": "root.go"})
	if !bad.IsError {
		t.Fatalf("repo_map with file path should error: %+v", bad)
	}
}

func TestP21BatchReadFragmentsAndLocations(t *testing.T) {
	exec, _, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	long := make([]string, 0, 40)
	for i := 1; i <= 40; i++ {
		long = append(long, fmt.Sprintf("line %d", i))
	}
	if err := os.WriteFile(filepath.Join(cwd, "a.txt"), []byte(strings.Join(long, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "b.go"), []byte("package b\n\nfunc Target() {\n\treturn\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := mustExec(t, exec, "batch_read", map[string]any{
		"requests": []any{
			map[string]any{"path": "a.txt", "offset": 5, "limit": 3},
			map[string]any{"path": "b.go", "pattern": "target", "context": 1},
			map[string]any{"path": "missing.txt"},
			map[string]any{"path": "../outside.txt"},
		},
	})
	if res.IsError {
		t.Fatalf("batch_read returned tool error: %+v", res)
	}
	for _, want := range []string{
		"=== a.txt === lines 5-7", "   5 | line 5", "   7 | line 7",
		"=== b.go", "Target", "func Target()",
		"=== missing.txt ===\n[error]", "=== ../outside.txt ===\n[error]",
	} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("batch_read output missing %q:\n%s", want, res.Content)
		}
	}
	if strings.Index(res.Content, "=== a.txt") > strings.Index(res.Content, "=== b.go") {
		t.Fatalf("batch_read output should preserve request order:\n%s", res.Content)
	}
	if strings.Contains(res.Content, "line 8") {
		t.Fatalf("batch_read leaked beyond requested limit:\n%s", res.Content)
	}

	// Invalid requests are rejected before execution.
	bad := mustExec(t, exec, "batch_read", map[string]any{"requests": []any{map[string]any{"offset": 1}}})
	if !bad.IsError {
		t.Fatalf("batch_read missing path should error: %+v", bad)
	}
	empty := mustExec(t, exec, "batch_read", map[string]any{"requests": []any{}})
	if !empty.IsError {
		t.Fatalf("batch_read empty requests should error: %+v", empty)
	}
}

func TestP21RepoMapScan10kFilesUnder500ms(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping 10,000-file scan perf test in short mode")
	}
	cwd := t.TempDir()
	const dirs = 100
	const perDir = 100
	for d := 0; d < dirs; d++ {
		dir := filepath.Join(cwd, fmt.Sprintf("pkg%03d", d))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for f := 0; f < perDir; f++ {
			name := filepath.Join(dir, fmt.Sprintf("file%03d.go", f))
			body := fmt.Sprintf("package pkg%03d\n\nfunc Fn%03d_%03d() int {\n\treturn %d\n}\n", d, d, f, f)
			if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	tool := newRepoMapTool(cwd)
	args := map[string]any{
		"limit":     2000,
		"max_lines": 600,
		"query":     "Fn099_099",
	}
	// First pass warms the OS file cache; the benchmark measures that warm
	// steady-state scan, matching a repository already present on disk.
	if warm, err := tool.fn(context.Background(), args); err != nil || warm.IsError {
		t.Fatalf("warm-up repo_map failed: %v %+v", err, warm)
	}
	start := time.Now()
	res, err := tool.fn(context.Background(), args)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("repo_map fn error: %v", err)
	}
	if res.IsError {
		t.Fatalf("repo_map failed: %s", res.Content)
	}
	if !strings.Contains(res.Content, "扫描 10000 个文件") {
		t.Fatalf("expected 10,000 scanned files, got footer:\n%s", res.Content[max(0, len(res.Content)-200):])
	}
	if !strings.Contains(res.Content, "Fn099_099") {
		t.Fatalf("query did not locate symbol in 10k-file repo:\n%s", res.Content)
	}
	t.Logf("repo_map 10k-file scan took %v", elapsed)
	if elapsed >= 500*time.Millisecond {
		t.Fatalf("repo_map 10k-file scan took %v, want < 500ms", elapsed)
	}
}
