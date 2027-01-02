package tools

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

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
			for name, want := range tc.expected {
				var got repoMapSymbol
				found := false
				for _, s := range syms {
					if s.Name == name && s.Kind == want.kind {
						got, found = s, true
						break
					}
				}
				if !found {
					t.Fatalf("%s: missing symbol %q (kind %q); got %+v", tc.file, name, want.kind, syms)
				}
				if got.StartLine != want.start || got.EndLine != want.end {
					t.Fatalf("%s symbol %s range = %d-%d, want %d-%d (all: %+v)",
						tc.file, name, got.StartLine, got.EndLine, want.start, want.end, syms)
				}
			}
		})
	}
}

func TestP21OneLineAndBracelessRanges(t *testing.T) {
	t.Run("go", func(t *testing.T) {
		src := `package p
type ID string

func Short() {}

const Max = 1

type Multi struct {
	A int
}

func MultiLine(
	a int,
) int {
	return a
}
`
		syms := extractSymbols("p.go", []byte(src))
		got := map[string]string{}
		for _, s := range syms {
			got[s.Kind+":"+s.Name] = fmt.Sprintf("%d-%d", s.StartLine, s.EndLine)
		}
		want := map[string]string{
			"type:ID":        "2-2",
			"func:Short":     "4-4",
			"const:Max":      "6-6",
			"type:Multi":     "8-10",
			"func:MultiLine": "12-16",
		}
		for k, v := range want {
			if got[k] != v {
				t.Fatalf("%s range = %q, want %q (all: %v, syms: %+v)", k, got[k], v, got, syms)
			}
		}
	})

	t.Run("java one-line enum before class", func(t *testing.T) {
		src := `public enum Mode { A, B }
public class Service {
    void run() {}
}
`
		syms := extractSymbols("S.java", []byte(src))
		got := map[string]string{}
		for _, s := range syms {
			got[s.Kind+":"+s.Name] = fmt.Sprintf("%d-%d", s.StartLine, s.EndLine)
		}
		if got["enum:Mode"] != "1-1" || got["class:Service"] != "2-4" {
			t.Fatalf("unexpected Java ranges: %v (syms: %+v)", got, syms)
		}
	})

	t.Run("ts one-line interface before class", func(t *testing.T) {
		src := `export interface Opts { x: number }
export class Widget {
  run() {}
}
`
		syms := extractSymbols("w.ts", []byte(src))
		got := map[string]string{}
		for _, s := range syms {
			got[s.Kind+":"+s.Name] = fmt.Sprintf("%d-%d", s.StartLine, s.EndLine)
		}
		if got["interface:Opts"] != "1-1" || got["class:Widget"] != "2-4" {
			t.Fatalf("unexpected TS ranges: %v (syms: %+v)", got, syms)
		}
	})

	t.Run("java allman class", func(t *testing.T) {
		src := `public class Allman
{
    void run() {}
}
`
		syms := extractSymbols("A.java", []byte(src))
		got := map[string]string{}
		for _, s := range syms {
			got[s.Kind+":"+s.Name] = fmt.Sprintf("%d-%d", s.StartLine, s.EndLine)
		}
		if got["class:Allman"] != "1-4" {
			t.Fatalf("unexpected Allman class ranges: %v (syms: %+v)", got, syms)
		}
	})
}

func TestP21LongDeclarationRange(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("package long\n\nfunc LongFunction(a int) int {\n")
	for i := 0; i < 25; i++ {
		sb.WriteString("\t_ = a\n")
	}
	sb.WriteString("\treturn a\n}\n\ntype LongType struct {\n")
	for i := 0; i < 22; i++ {
		fmt.Fprintf(&sb, "\tField%d int\n", i)
	}
	sb.WriteString("}\n")
	syms := extractSymbols("long.go", []byte(sb.String()))
	byKey := map[string]repoMapSymbol{}
	for _, s := range syms {
		byKey[s.Kind+":"+s.Name] = s
	}
	fn, ok := byKey["func:LongFunction"]
	if !ok {
		t.Fatalf("missing LongFunction: %+v", syms)
	}
	// Lines 3..30: 25 body lines plus the closing brace must not be truncated
	// at the old 16-line grace window.
	if fn.StartLine != 3 || fn.EndLine != 30 {
		t.Fatalf("LongFunction range = %d-%d, want 3-30", fn.StartLine, fn.EndLine)
	}
	typ, ok := byKey["type:LongType"]
	if !ok {
		t.Fatalf("missing LongType: %+v", syms)
	}
	if typ.StartLine != 32 || typ.EndLine != 55 {
		t.Fatalf("LongType range = %d-%d, want 32-55", typ.StartLine, typ.EndLine)
	}
}

func TestP21ExtractorEdgeCases(t *testing.T) {
	t.Run("go grouped and block comment", func(t *testing.T) {
		src := `package x

const (
	MaxSize = 10
	MinSize = 1
)

var (
	Global = 2
)

type (
	Reader struct {
		n int
	}
	Writer interface {
		Write() error
	}
)

/*
func Commented() {
}
*/

func Real() {
}
`
		syms := extractSymbols("x.go", []byte(src))
		got := map[string]string{}
		for _, s := range syms {
			got[s.Name+":"+s.Kind] = fmt.Sprintf("%d-%d", s.StartLine, s.EndLine)
		}
		for _, want := range []string{"MaxSize:const", "MinSize:const", "Global:var", "Reader:type", "Writer:type", "Real:func"} {
			if _, ok := got[want]; !ok {
				t.Fatalf("missing %s in %v (all: %+v)", want, got, syms)
			}
		}
		if _, ok := got["Commented:func"]; ok {
			t.Fatalf("declaration inside block comment should not be emitted: %+v", syms)
		}
		exact := map[string]string{
			"MaxSize:const": "4-4",
			"MinSize:const": "5-5",
			"Global:var":    "9-9",
			"Reader:type":   "13-15",
			"Writer:type":   "16-18",
			"Real:func":     "26-27",
		}
		for k, want := range exact {
			if got[k] != want {
				t.Fatalf("%s range = %q, want %q (all: %v)", k, got[k], want, got)
			}
		}
	})

	t.Run("c extern block and block comment", func(t *testing.T) {
		src := `#ifdef __cplusplus
extern "C" {
#endif

int exported(int x) {
    return x;
}

#ifdef __cplusplus
}
#endif

extern "C" int inlineFunc(int x) {
    return x;
}

/*
struct Fake {
};
*/

struct Real {
    int x;
};
`
		syms := extractSymbols("api.h", []byte(src))
		got := map[string]string{}
		for _, s := range syms {
			got[s.Name+":"+s.Kind] = fmt.Sprintf("%d-%d", s.StartLine, s.EndLine)
		}
		for _, want := range []string{"exported:func", "inlineFunc:func", "Real:struct"} {
			if _, ok := got[want]; !ok {
				t.Fatalf("missing %s in %v (all: %+v)", want, got, syms)
			}
		}
		if _, ok := got["Fake:struct"]; ok {
			t.Fatalf("struct inside block comment should not be emitted: %+v", syms)
		}
		if got["exported:func"] != "5-7" {
			t.Fatalf("exported range = %s, want 5-7", got["exported:func"])
		}
	})

	t.Run("c allman and qualified namespace", func(t *testing.T) {
		src := `namespace demo
{
int exported(int x) {
    return x;
}
}

namespace a::b {
struct Inner {
    int x;
};
}
`
		syms := extractSymbols("allman.h", []byte(src))
		got := map[string]string{}
		for _, s := range syms {
			got[s.Name+":"+s.Kind] = fmt.Sprintf("%d-%d", s.StartLine, s.EndLine)
		}
		want := map[string]string{
			"demo:namespace": "1-6",
			"exported:func":  "3-5",
			"a::b:namespace": "8-12",
			"Inner:struct":   "9-11",
		}
		for k, v := range want {
			if got[k] != v {
				t.Fatalf("%s range = %q, want %q (all: %v, syms: %+v)", k, got[k], v, got, syms)
			}
		}
	})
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
	// A path-only match lists the file's declarations but must not count
	// non-matching symbols in the matched-symbol footer.
	pq := mustExec(t, exec, "repo_map", map[string]any{"query": "pkg"})
	if pq.IsError || !strings.Contains(pq.Content, "pkg/a.go") || !strings.Contains(pq.Content, "匹配符号 0 个") {
		t.Fatalf("path-match query footer should count only matching symbols: %+v", pq)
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

func TestP21BatchReadRecordsReadsForWriteAndStaleGuard(t *testing.T) {
	exec, guard, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	guard.Files = NewFileReadTracker()

	if err := os.WriteFile(filepath.Join(cwd, "existing.txt"), []byte("original one\noriginal two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := mustExec(t, exec, "batch_read", map[string]any{
		"requests": []any{map[string]any{"path": "existing.txt", "offset": 1, "limit": 2}},
	})
	if res.IsError || !strings.Contains(res.Content, "original one") {
		t.Fatalf("batch_read failed: %+v", res)
	}
	// write_file must accept the file read via batch_read (no "never read").
	w := mustExec(t, exec, "write_file", map[string]any{"path": "existing.txt", "content": "updated\n"})
	if w.IsError || !strings.Contains(w.Content, "已覆盖") {
		t.Fatalf("write_file after batch_read should succeed: %+v", w)
	}

	// Stale-read guard: externally modify a file after batch_read and expect
	// write_file to refuse with the external-modification error.
	stalePath := filepath.Join(cwd, "stale.txt")
	if err := os.WriteFile(stalePath, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = mustExec(t, exec, "batch_read", map[string]any{
		"requests": []any{map[string]any{"path": "stale.txt"}},
	})
	if res.IsError {
		t.Fatalf("batch_read stale.txt failed: %+v", res)
	}
	if err := os.WriteFile(stalePath, []byte("external change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	staleWrite := mustExec(t, exec, "write_file", map[string]any{"path": "stale.txt", "content": "mine\n"})
	if !staleWrite.IsError || !strings.Contains(staleWrite.Content, "已被外部修改") {
		t.Fatalf("write_file after external change should trigger stale guard: %+v", staleWrite)
	}

	// Repeated-range loop guard applies to batch_read as well.
	loopPath := filepath.Join(cwd, "loop.txt")
	if err := os.WriteFile(loopPath, []byte("loop line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var last string
	for i := 0; i < repeatedReadBlockAt; i++ {
		r := mustExec(t, exec, "batch_read", map[string]any{
			"requests": []any{map[string]any{"path": "loop.txt", "offset": 1, "limit": 1}},
		})
		last = r.Content
	}
	if !strings.Contains(last, "已阻止本次 batch_read") {
		t.Fatalf("repeated batch_read range should be blocked: %s", last)
	}
}

func TestP21BatchReadStrictBudget(t *testing.T) {
	exec, _, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	lines := make([]string, 0, 300)
	for i := 1; i <= 300; i++ {
		lines = append(lines, fmt.Sprintf("line %d 这是一段用于测试预算的较长中文内容", i))
	}
	if err := os.WriteFile(filepath.Join(cwd, "big.txt"), []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	reqs := make([]any, 0, 24)
	for i := 0; i < 24; i++ {
		reqs = append(reqs, map[string]any{"path": "big.txt", "offset": 1, "limit": 50})
	}
	res := mustExec(t, exec, "batch_read", map[string]any{"requests": reqs, "max_chars": 1000})
	if res.IsError {
		t.Fatalf("batch_read budget test failed: %+v", res)
	}
	if got := len([]rune(res.Content)); got > 1000 {
		t.Fatalf("batch_read output %d runes exceeds max_chars=1000", got)
	}
}

func TestP21RustWhereClauseRange(t *testing.T) {
	src := `pub fn f<T>(x: T) -> T
where
    T: Clone,
{
    x
}

pub trait Tr<T>
where
    T: Clone,
{
}

impl<T> Foo<T>
where
    T: Clone,
{
}
`
	syms := extractSymbols("where.rs", []byte(src))
	got := map[string]string{}
	for _, s := range syms {
		got[s.Kind+":"+s.Name] = fmt.Sprintf("%d-%d", s.StartLine, s.EndLine)
	}
	want := map[string]string{
		"fn:f":     "1-6",
		"trait:Tr": "8-12",
		"impl:Foo": "14-18",
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s range = %q, want %q (all: %v, syms: %+v)", k, got[k], v, got, syms)
		}
	}
}

func TestP21BatchReadPatternGuardBuckets(t *testing.T) {
	_, guard, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	guard.Files = NewFileReadTracker()
	// Call the tool directly so the test exercises the batch_read read tracker
	// rather than the outer identical-call duplicate guard.
	tool := newBatchReadTool(cwd, guard)
	call := func(pattern string) *synth.ToolResult {
		t.Helper()
		res, err := tool.fn(context.Background(), map[string]any{
			"requests": []any{map[string]any{"path": "words.txt", "pattern": pattern}},
		})
		if err != nil {
			t.Fatalf("batch_read fn error: %v", err)
		}
		return res
	}
	words := make([]string, 0, 16)
	for i := 0; i < 16; i++ {
		words = append(words, fmt.Sprintf("word%d", i))
	}
	if err := os.WriteFile(filepath.Join(cwd, "words.txt"), []byte(strings.Join(words, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Distinct patterns on the same file must not share a repeated-read bucket.
	for i := 0; i < 16; i++ {
		res := call(fmt.Sprintf("word%d", i))
		if res.IsError || strings.Contains(res.Content, "已阻止本次 batch_read") {
			t.Fatalf("distinct pattern %d unexpectedly blocked: %+v", i, res)
		}
	}
	// Repeating the same pattern still trips the loop guard, with a pattern note.
	var last string
	for i := 0; i < repeatedReadBlockAt; i++ {
		last = call("word3").Content
	}
	if !strings.Contains(last, "已阻止本次 batch_read") {
		t.Fatalf("repeated pattern should be blocked: %s", last)
	}
	if !strings.Contains(last, `pattern="word3"`) || strings.Contains(last, "offset=0") {
		t.Fatalf("blocked pattern note should show pattern instead of offset=0: %s", last)
	}
}

func TestP21BatchReadStreamedErrorRecordsHash(t *testing.T) {
	exec, guard, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	guard.Files = NewFileReadTracker()
	// UTF-16 BOM > 16 MB takes the streamed path and returns an error, but the
	// file fingerprint must still be recorded so write_file can overwrite it.
	big := make([]byte, 0, readFileStreamThreshold+1024)
	big = append(big, 0xFF, 0xFE)
	for len(big) < readFileStreamThreshold+1024 {
		big = append(big, 'a', 0x00)
	}
	abs := filepath.Join(cwd, "huge.txt")
	if err := os.WriteFile(abs, big, 0o644); err != nil {
		t.Fatal(err)
	}
	res := mustExec(t, exec, "batch_read", map[string]any{
		"requests": []any{map[string]any{"path": "huge.txt", "offset": 1, "limit": 10}},
	})
	if !res.IsError && !strings.Contains(res.Content, "UTF-16") {
		t.Fatalf("expected UTF-16 streamed error, got: %+v", res)
	}
	if !guard.Files.Known(abs) {
		t.Fatalf("streamed batch_read error should record file fingerprint")
	}
}

func TestP21BatchReadBeyondEOFAndLargeFragment(t *testing.T) {
	exec, _, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	if err := os.WriteFile(filepath.Join(cwd, "small.txt"), []byte("a\nb\nc"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := mustExec(t, exec, "batch_read", map[string]any{
		"requests": []any{map[string]any{"path": "small.txt", "offset": 100, "limit": 5}},
	})
	if res.IsError {
		t.Fatalf("batch_read beyond EOF failed: %+v", res)
	}
	if !strings.Contains(res.Content, "文件在 offset=100 之前已结束（共 3 行）") {
		t.Fatalf("beyond-EOF response missing hint: %s", res.Content)
	}
	if strings.Contains(res.Content, "lines 100-3") || strings.Contains(res.Content, "lines 100-0") {
		t.Fatalf("beyond-EOF response rendered inverted range: %s", res.Content)
	}

	// Files above the batch_read stream threshold (2 MB) stream only the
	// requested window instead of loading the whole file.
	var big strings.Builder
	for i := 1; i <= 200000; i++ {
		fmt.Fprintf(&big, "line %06d padding-padding-padding\n", i)
	}
	if err := os.WriteFile(filepath.Join(cwd, "big.log"), []byte(big.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(cwd, "big.log")); err != nil || fi.Size() <= batchReadStreamThreshold {
		t.Fatalf("fixture should exceed batchReadStreamThreshold: size=%v err=%v", fi, err)
	}
	res = mustExec(t, exec, "batch_read", map[string]any{
		"requests": []any{
			map[string]any{"path": "big.log", "offset": 10, "limit": 3},
			map[string]any{"path": "big.log", "pattern": "line"},
		},
	})
	if res.IsError {
		t.Fatalf("batch_read large file failed: %+v", res)
	}
	if !strings.Contains(res.Content, "=== big.log === lines 10-12") || !strings.Contains(res.Content, "line 000010") {
		t.Fatalf("streamed fragment missing expected window: %s", res.Content)
	}
	if !strings.Contains(res.Content, "文件超过 2 MB") {
		t.Fatalf("pattern request over stream threshold should suggest grep: %s", res.Content)
	}
}

func TestP21BatchReadGuardNoteBudget(t *testing.T) {
	_, guard, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	guard.Files = NewFileReadTracker()
	tool := newBatchReadTool(cwd, guard)
	if err := os.WriteFile(filepath.Join(cwd, "warn.txt"), []byte("l1\nl2\nl3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	call := func() *synth.ToolResult {
		t.Helper()
		res, err := tool.fn(context.Background(), map[string]any{
			"requests":  []any{map[string]any{"path": "warn.txt", "offset": 1, "limit": 2}},
			"max_chars": 160,
		})
		if err != nil {
			t.Fatalf("batch_read fn error: %v", err)
		}
		return res
	}
	var third *synth.ToolResult
	for i := 0; i < 3; i++ {
		third = call()
	}
	if !strings.Contains(third.Content, "重复读取警示 3/12") {
		t.Fatalf("guard note should survive tight budget clipping: %s", third.Content)
	}
	if got := len([]rune(third.Content)); got > 160 {
		t.Fatalf("tight-budget output %d runes exceeds max_chars=160", got)
	}
}

func TestP21BatchReadUTF16MidSize(t *testing.T) {
	exec, _, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	var buf bytes.Buffer
	buf.Write([]byte{0xFF, 0xFE}) // UTF-16LE BOM
	for i := 1; i <= 120000; i++ {
		line := fmt.Sprintf("line %06d payload\n", i)
		for j := 0; j < len(line); j++ {
			buf.WriteByte(line[j])
			buf.WriteByte(0)
		}
	}
	abs := filepath.Join(cwd, "utf16.txt")
	if err := os.WriteFile(abs, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(abs)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() <= batchReadStreamThreshold || fi.Size() > readFileStreamThreshold {
		t.Fatalf("fixture size %d should be between batchReadStreamThreshold and readFileStreamThreshold", fi.Size())
	}
	res := mustExec(t, exec, "batch_read", map[string]any{
		"requests": []any{map[string]any{"path": "utf16.txt", "offset": 5, "limit": 2}},
	})
	if res.IsError {
		t.Fatalf("2-16MB UTF-16 fragment should decode in memory: %+v", res)
	}
	if !strings.Contains(res.Content, "lines 5-6") || !strings.Contains(res.Content, "line 000005") {
		t.Fatalf("unexpected UTF-16 fragment output: %s", res.Content)
	}
}

func TestP21BatchReadPatternLargeNotCounted(t *testing.T) {
	_, guard, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	guard.Files = NewFileReadTracker()
	tool := newBatchReadTool(cwd, guard)
	var big strings.Builder
	for i := 1; i <= 200000; i++ {
		fmt.Fprintf(&big, "line %06d padding-padding-padding\n", i)
	}
	if err := os.WriteFile(filepath.Join(cwd, "big.log"), []byte(big.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < repeatedReadBlockAt+2; i++ {
		res, err := tool.fn(context.Background(), map[string]any{
			"requests": []any{map[string]any{"path": "big.log", "pattern": "line"}},
		})
		if err != nil {
			t.Fatalf("fn error: %v", err)
		}
		if !strings.Contains(res.Content, "文件超过 2 MB") || strings.Contains(res.Content, "已阻止本次 batch_read") {
			t.Fatalf("call %d: rejected pattern should report size hint, not repeated-read block: %s", i, res.Content)
		}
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
	limit := 500 * time.Millisecond
	if raceDetectorEnabled {
		// The race detector adds instrumentation overhead; keep the assertion
		// meaningful without making -race flaky.
		limit = 2 * time.Second
	} else if runtime.GOOS == "windows" {
		// Windows NTFS stat/open overhead under parallel package tests is higher.
		limit = 1500 * time.Millisecond
	}
	if elapsed >= limit {
		t.Fatalf("repo_map 10k-file scan took %v, want < %v", elapsed, limit)
	}
}
