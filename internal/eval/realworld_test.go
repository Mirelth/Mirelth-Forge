package eval

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

func TestRealworldSuiteStructure(t *testing.T) {
	cases := RealworldSuite()
	if len(cases) < 8 || len(cases) > 12 {
		t.Fatalf("expected 8-12 realworld cases, got %d", len(cases))
	}
	seen := map[string]bool{}
	for _, tc := range cases {
		if tc.ID == "" || !strings.HasPrefix(tc.ID, "realworld-") {
			t.Fatalf("invalid realworld case ID %q", tc.ID)
		}
		if seen[tc.ID] {
			t.Fatalf("duplicate realworld case ID %q", tc.ID)
		}
		seen[tc.ID] = true
		if tc.Category == "" || tc.Title == "" || strings.TrimSpace(tc.Prompt) == "" || tc.Verify == nil {
			t.Fatalf("incomplete realworld case %+v", tc)
		}
		if len(tc.SeedFiles) < 4 {
			t.Fatalf("%s should seed a multi-file repo, got %d files", tc.ID, len(tc.SeedFiles))
		}
		var hasMod, hasTest, hasCI, hasLog bool
		for rel := range tc.SeedFiles {
			hasMod = hasMod || rel == "go.mod"
			hasTest = hasTest || strings.HasSuffix(rel, "_test.go")
			hasCI = hasCI || strings.HasPrefix(filepath.ToSlash(rel), ".github/workflows/")
			hasLog = hasLog || strings.HasPrefix(filepath.ToSlash(rel), "logs/")
		}
		if !hasMod || !hasTest || !(hasCI || hasLog) {
			t.Fatalf("%s needs go.mod, a test file, and a CI script or failure log (mod=%v test=%v ci=%v log=%v)", tc.ID, hasMod, hasTest, hasCI, hasLog)
		}

		ws := seedWorkspace(t, tc)
		if err := runGoCmd(ws, "build", "./..."); err != nil {
			t.Fatalf("%s seed does not compile: %v", tc.ID, err)
		}
	}
}

func seedWorkspace(t *testing.T, tc EvalCase) string {
	t.Helper()
	ws := t.TempDir()
	for rel, content := range tc.SeedFiles {
		dst := filepath.Join(ws, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return ws
}

func TestSummarizeResultsMetrics(t *testing.T) {
	results := []CaseResult{
		{ID: "a", Category: "bugfix", Passed: true, PassAt1: true, ToolCalls: 10, ToolErrors: 2, DuplicateReads: 3, InputTokens: 100, OutputTokens: 50, CostUSD: 0.010},
		{ID: "b", Category: "bugfix", Passed: true, PassAt1: true, ToolCalls: 5, InputTokens: 20, OutputTokens: 10, CostUSD: 0.002},
		{ID: "c", Category: "refactor", Passed: false, ToolCalls: 5, ToolErrors: 1, DuplicateReads: 1, Truncated: true, InputTokens: 30, OutputTokens: 15, CostUSD: 0.003},
		{ID: "d", Category: "refactor", Passed: false, Truncated: true},
	}
	rep := summarizeResults("metrics-unit", config.Config{Provider: "demo", Model: "fake"}, results)

	if rep.Total != 4 || rep.Passed != 2 || rep.PassRate != 50 || rep.PassAt1 != 50 {
		t.Fatalf("pass metrics wrong: %+v", rep)
	}
	if rep.TotalToolCalls != 20 || rep.TotalToolErrors != 3 || rep.ToolErrorRate != 15 {
		t.Fatalf("tool error metrics wrong: calls=%d errors=%d rate=%v", rep.TotalToolCalls, rep.TotalToolErrors, rep.ToolErrorRate)
	}
	if rep.TotalDuplicateReads != 4 || rep.DuplicateReadRate != 20 {
		t.Fatalf("duplicate read metrics wrong: %d %v", rep.TotalDuplicateReads, rep.DuplicateReadRate)
	}
	if rep.TruncatedCount != 2 || rep.TruncationRate != 50 {
		t.Fatalf("truncation metrics wrong: %d %v", rep.TruncatedCount, rep.TruncationRate)
	}
	if rep.TotalInputTokens != 150 || rep.TotalOutputTokens != 75 || rep.TotalTokens != 225 {
		t.Fatalf("token totals wrong: in=%d out=%d total=%d", rep.TotalInputTokens, rep.TotalOutputTokens, rep.TotalTokens)
	}
	if math.Abs(rep.TotalCostUSD-0.015) > 1e-12 || math.Abs(rep.CostPerTaskUSD-0.00375) > 1e-12 {
		t.Fatalf("cost metrics wrong: total=%v perTask=%v", rep.TotalCostUSD, rep.CostPerTaskUSD)
	}
	if got := rep.ByCategory["bugfix"]; got.Total != 2 || got.Passed != 2 || got.PassRate != 100 {
		t.Fatalf("bugfix category stat wrong: %+v", got)
	}
	if got := rep.ByCategory["refactor"]; got.Total != 2 || got.Passed != 0 || got.PassRate != 0 {
		t.Fatalf("refactor category stat wrong: %+v", got)
	}

	md := rep.RenderMarkdown()
	for _, want := range []string{"Pass@1", "工具调用", "错误率", "重复读率", "截断率", "15.0%", "20.0%", "50.0%", "输入 150 / 输出 75"} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown missing %q:\n%s", want, md)
		}
	}
	raw, err := rep.MarshalJSONBytes()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"passAt1": 50`, `"toolErrorRate": 15`, `"duplicateReadRate": 20`, `"truncationRate": 50`, `"totalInputTokens": 150`, `"costPerTaskUsd"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("json missing %q:\n%s", want, raw)
		}
	}
}

func TestRealworldSuiteDemoProviderOffline(t *testing.T) {
	byID := map[string]EvalCase{}
	for _, tc := range RealworldSuite() {
		byID[tc.ID] = tc
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Model: "synth-demo", Yes: true})
	rep := RunSuiteWithOptions(context.Background(), "realworld", cfg, []EvalCase{byID["realworld-config-migration"]}, RunOptions{})
	if rep.Total != 1 || rep.Passed != 0 {
		t.Fatalf("demo provider should not solve a realworld task, got %+v", rep)
	}
	if rep.PassAt1 != 0 || rep.TruncationRate != 0 {
		t.Fatalf("unexpected demo metric rates: passAt1=%v truncation=%v", rep.PassAt1, rep.TruncationRate)
	}
	if raw, err := rep.MarshalJSONBytes(); err != nil || !strings.Contains(string(raw), `"suiteName": "realworld"`) {
		t.Fatalf("realworld JSON serialization failed: err=%v raw=%s", err, raw)
	}
}

type queuedProvider struct {
	mu    sync.Mutex
	calls []synth.FunctionCall
	next  int
}

func (p *queuedProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "done"}, nil
}

func (p *queuedProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk, 1)
	ch <- synth.Chunk{Content: "done", Done: true}
	close(ch)
	return ch, nil
}

func (p *queuedProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.next < len(p.calls) {
		call := p.calls[p.next]
		p.next++
		return &synth.ToolCallResponse{ToolCalls: []synth.FunctionCall{call}}, nil
	}
	return &synth.ToolCallResponse{Content: "done"}, nil
}

func (p *queuedProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "scripted-realworld", Provider: "mock"}
}

func functionCallArgs(id, name string, args map[string]any) synth.FunctionCall {
	raw, _ := json.Marshal(args)
	return synth.FunctionCall{ID: id, Name: name, Arguments: string(raw)}
}

func patchCall(id, patch string) synth.FunctionCall {
	return functionCallArgs(id, "apply_patch", map[string]any{"patch": patch})
}

func writeCall(id, path, content string) synth.FunctionCall {
	return functionCallArgs(id, "write_file", map[string]any{"path": path, "content": content})
}

func scriptedRealworldProvider(ws string) synth.Provider {
	switch {
	case fileExists(filepath.Join(ws, "internal", "store", "fetch.go")):
		return &queuedProvider{calls: []synth.FunctionCall{
			patchCall("rw1-1", `--- a/internal/store/fetch.go
+++ b/internal/store/fetch.go
@@ -1,3 +1,3 @@
 package store
 
-func LegacyFetch(id string) string { return "item:" + id }
+func FetchRecord(id string) string { return "item:" + id }
--- a/internal/api/handler.go
+++ b/internal/api/handler.go
@@ -1,5 +1,5 @@
 package api
 
 import "example.com/repo/internal/store"
 
-func Handle(id string) string { return store.LegacyFetch(id) }
+func Handle(id string) string { return store.FetchRecord(id) }
--- a/cmd/server/main.go
+++ b/cmd/server/main.go
@@ -1,13 +1,13 @@
 package main
 
 import (
 	"fmt"
 
 	"example.com/repo/internal/api"
 	"example.com/repo/internal/store"
 )
 
 func main() {
 	fmt.Println(api.Handle("1"))
-	fmt.Println(store.LegacyFetch("2"))
+	fmt.Println(store.FetchRecord("2"))
 }
`),
		}}
	case fileExists(filepath.Join(ws, "internal", "ledger", "round.go")):
		return &queuedProvider{calls: []synth.FunctionCall{
			writeCall("rw5-1", "internal/ledger/round.go", `package ledger

import "math"

func RoundCents(amount float64) int {
	return int(math.Round(amount * 100))
}
`),
		}}
	case fileExists(filepath.Join(ws, "internal", "repo", "tx.go")):
		return &queuedProvider{calls: []synth.FunctionCall{
			patchCall("rw10-1", `--- a/internal/repo/tx.go
+++ b/internal/repo/tx.go
@@ -17,9 +17,10 @@
 func WithTx(fn func(*Tx) error) error {
 	tx := &Tx{}
 	last = tx
 	if err := fn(tx); err != nil {
+		tx.Rollback()
 		return err
 	}
 	tx.Commit()
 	return nil
 }
--- a/internal/service/order.go
+++ b/internal/service/order.go
@@ -11,9 +11,8 @@
 func Place(items []string) error {
 	return repo.WithTx(func(tx *repo.Tx) error {
 		if len(items) == 0 {
 			return ErrInvalid
 		}
-		tx.Commit()
 		return nil
 	})
 }
`),
		}}
	default:
		return &queuedProvider{}
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestRealworldSeedTamperFails(t *testing.T) {
	byID := map[string]EvalCase{}
	for _, tc := range RealworldSuite() {
		byID[tc.ID] = tc
	}
	tc := byID["realworld-concurrency-worker-pool"]
	passthroughTest := `package pool_test

import "testing"

func TestOK(t *testing.T) {}
`
	cfg := config.Load(config.Overrides{Provider: "demo", Model: "scripted-tamper", Yes: true})
	rep := RunSuiteWithFactory(context.Background(), "realworld", cfg, []EvalCase{tc}, func(ctx context.Context, c config.Config) (*runtime.Engine, error) {
		eng, err := runtime.NewEngine(ctx, c, runtime.EngineOptions{})
		if err != nil {
			return nil, err
		}
		eng.Provider = &queuedProvider{calls: []synth.FunctionCall{
			writeCall("tamper-1", "internal/pool/pool_test.go", passthroughTest),
		}}
		if err := eng.RebuildAgent(); err != nil {
			eng.Close()
			return nil, err
		}
		return eng, nil
	})
	if rep.Total != 1 || rep.Passed != 0 {
		t.Fatalf("tampered seed must fail, got %+v", rep)
	}
	if got := rep.Results[0].Error; !strings.Contains(got, "受保护种子文件被修改") {
		t.Fatalf("expected protected-seed error, got %q", got)
	}
}

func TestScriptedMetricsNonZeroAndBudgetTruncation(t *testing.T) {
	tc := EvalCase{
		ID:           "metrics-nonzero",
		Category:     "metrics",
		Title:        "非零工具错误/重复读/预算截断",
		SeedFiles:    map[string]string{"a.txt": "hello\n"},
		Prompt:       "exercise eval metrics",
		MaxToolCalls: 2,
		Verify:       func(string, *runtime.TurnOutput) error { return nil },
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Model: "scripted-metrics", Yes: true})
	rep := RunSuiteWithFactory(context.Background(), "metrics-scripted", cfg, []EvalCase{tc}, func(ctx context.Context, c config.Config) (*runtime.Engine, error) {
		eng, err := runtime.NewEngine(ctx, c, runtime.EngineOptions{})
		if err != nil {
			return nil, err
		}
		eng.Provider = &queuedProvider{calls: []synth.FunctionCall{
			functionCallArgs("m1", "read_file", map[string]any{"path": "a.txt"}),
			functionCallArgs("m2", "read_file", map[string]any{"path": "a.txt"}),
			functionCallArgs("m3", "edit_file", map[string]any{
				"path": "a.txt", "old_str": "this-string-does-not-exist-anywhere", "new_str": "x",
			}),
		}}
		if err := eng.RebuildAgent(); err != nil {
			eng.Close()
			return nil, err
		}
		return eng, nil
	})
	if rep.Total != 1 {
		t.Fatalf("expected one case, got %+v", rep)
	}
	r := rep.Results[0]
	if r.Passed || !r.Truncated || !strings.Contains(r.Error, "工具调用超预算") {
		t.Fatalf("expected budget truncation failure, got %+v", r)
	}
	if r.ToolCalls != 3 || r.ToolErrors != 1 || r.DuplicateReads != 1 {
		t.Fatalf("unexpected raw trajectory metrics: %+v", r)
	}
	wantRate := 100.0 / 3.0
	if math.Abs(r.ToolErrorRate-wantRate) > 1e-9 || math.Abs(r.DuplicateReadRate-wantRate) > 1e-9 {
		t.Fatalf("unexpected per-case rates: errors=%.6f dup=%.6f", r.ToolErrorRate, r.DuplicateReadRate)
	}
	if rep.TruncationRate != 100 || math.Abs(rep.ToolErrorRate-wantRate) > 1e-9 || math.Abs(rep.DuplicateReadRate-wantRate) > 1e-9 {
		t.Fatalf("unexpected suite rates: %+v", rep)
	}
}

func TestRealworldSuiteScriptedBaseline(t *testing.T) {
	byID := map[string]EvalCase{}
	for _, tc := range RealworldSuite() {
		byID[tc.ID] = tc
	}
	selected := []EvalCase{
		byID["realworld-cross-package-rename"],
		byID["realworld-failure-log-replay"],
		byID["realworld-transaction-rollback"],
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Model: "scripted-realworld", Yes: true})
	rep := RunSuiteWithFactory(context.Background(), "realworld", cfg, selected, func(ctx context.Context, c config.Config) (*runtime.Engine, error) {
		eng, err := runtime.NewEngine(ctx, c, runtime.EngineOptions{})
		if err != nil {
			return nil, err
		}
		eng.Provider = scriptedRealworldProvider(c.Cwd)
		if err := eng.RebuildAgent(); err != nil {
			eng.Close()
			return nil, err
		}
		return eng, nil
	})
	if rep.Total != 3 || rep.Passed != 3 || rep.PassAt1 != 100 {
		for _, r := range rep.Results {
			t.Logf("%s passed=%v error=%s", r.ID, r.Passed, r.Error)
		}
		t.Fatalf("expected scripted realworld 3/3, got %+v", rep)
	}
	for _, r := range rep.Results {
		if !r.PassAt1 || r.ToolCalls == 0 || r.ToolErrorRate != 0 || r.Truncated {
			t.Fatalf("unexpected per-case metrics for %s: %+v", r.ID, r)
		}
	}
	if rep.TotalToolCalls < 3 || rep.ToolErrorRate != 0 || rep.TruncationRate != 0 {
		t.Fatalf("unexpected suite trajectory metrics: %+v", rep)
	}

	baseline := filepath.Join(t.TempDir(), "realworld-baseline.json")
	raw, err := rep.MarshalJSONBytes()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(baseline, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadSuiteReport(baseline)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Passed != 3 || loaded.PassAt1 != 100 || len(loaded.Results) != 3 {
		t.Fatalf("baseline round-trip lost metrics: %+v", loaded)
	}
	cmp := CompareReports(loaded, loaded)
	if len(cmp.Regressions) != 0 || cmp.PassAt1Delta != 0 || cmp.ToolErrorRateDelta != 0 || cmp.TruncationRateDelta != 0 {
		t.Fatalf("self-comparison must be clean: %+v", cmp)
	}
	if md := rep.RenderMarkdown(); !strings.Contains(md, "realworld-cross-package-rename") || !strings.Contains(md, "Pass@1") {
		t.Fatalf("unexpected realworld markdown:\n%s", md)
	}
}
