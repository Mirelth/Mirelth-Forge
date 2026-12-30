package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestM31MethodExtractionAcrossLanguages(t *testing.T) {
	cases := []struct {
		file string
		src  string
		meth string
	}{
		{"a.go", "package a\ntype S struct{}\nfunc (s *S) Run() {}\n", "Run"},
		{"a.ts", "export class Widget {\n  run(x: number): number {\n    return x\n  }\n}\n", "run"},
		{"a.rs", "pub struct Engine {}\nimpl Engine {\n    pub fn start(&self) {}\n}\n", "start"},
		{"a.java", "public class Service {\n    public int run(String x) {\n        return 1;\n    }\n}\n", "run"},
		{"a.py", "class Model:\n    def fit(self):\n        return 1\n", "fit"},
		{"a.cpp", "class Box {\npublic:\n    int size() const {\n        return 1;\n    }\n};\n", "size"},
	}
	for _, tc := range cases {
		syms := extractSymbols(tc.file, []byte(tc.src))
		found := false
		for _, s := range syms {
			if s.Name == tc.meth && (s.Kind == "method" || s.Kind == "func") {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: method %q not extracted: %+v", tc.file, tc.meth, syms)
		}
	}
}

func TestM31ReferenceGraphRankingAndImportEdges(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("internal/core/core.go", "package core\nfunc CoreSymbol(x int) int { return x }\n")
	write("internal/core/zz_leaf.go", "package core\nfunc LeafSymbol() int { return 0 }\n")
	for i := 0; i < 8; i++ {
		write(fmt.Sprintf("internal/user/u%d.go", i),
			fmt.Sprintf("package user\nimport \"example.com/app/internal/core\"\nfunc Use%d() int { return core.CoreSymbol(%d) }\n", i, i))
	}

	files, scanned := scanRepoMap(root, root, repoMapOptions{path: ".", limit: 600, maxLines: 600})
	if scanned != 10 {
		t.Fatalf("scanned=%d want 10", scanned)
	}
	scores := repoMapImportance(files)
	byRel := map[string]float64{}
	for i, f := range files {
		byRel[filepath.ToSlash(f.rel)] = scores[i]
	}
	if byRel["internal/core/core.go"] <= byRel["internal/core/zz_leaf.go"] {
		t.Fatalf("core file (referenced+imported) should outrank leaf: %v", byRel)
	}

	tool := newRepoMapTool(root)
	res, err := tool.fn(context.Background(), map[string]any{"path": "internal", "max_lines": 200})
	if err != nil || res.IsError {
		t.Fatalf("repo_map failed: %v %+v", err, res)
	}
	coreIdx := strings.Index(res.Content, "internal/core/core.go")
	leafIdx := strings.Index(res.Content, "internal/core/zz_leaf.go")
	if coreIdx < 0 || leafIdx < 0 {
		t.Fatalf("missing ranked files:\n%s", res.Content)
	}
	if coreIdx > leafIdx {
		t.Fatalf("core file should be listed before leaf:\n%s", res.Content)
	}
	// Query weighting surfaces matching symbol even when many files exist.
	qres, err := tool.fn(context.Background(), map[string]any{"path": "internal", "query": "CoreSymbol"})
	if err != nil || qres.IsError || !strings.Contains(qres.Content, "CoreSymbol") || strings.Contains(qres.Content, "LeafSymbol") {
		t.Fatalf("query weighting/filtering wrong: %v %+v", err, qres)
	}
}

func TestM31Top200KeepsHighCitationCore(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "pkg")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "zzzz_core.go"), []byte("package pkg\nfunc HotCore() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 240; i++ {
		body := fmt.Sprintf("package pkg\nfunc Aaa%03d() {}\n", i)
		if i < 30 {
			body += "var _ = HotCore\n"
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("aaa%03d.go", i)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tool := newRepoMapTool(root)
	res, err := tool.fn(context.Background(), map[string]any{"max_lines": 200})
	if err != nil || res.IsError {
		t.Fatalf("repo_map failed: %v %+v", err, res)
	}
	if !strings.Contains(res.Content, "zzzz_core.go") || !strings.Contains(res.Content, "HotCore") {
		t.Fatalf("high-citation core file dropped from top-200:\n%s", res.Content)
	}
}
