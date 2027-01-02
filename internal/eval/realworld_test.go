package eval

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestRealworldSuiteStructure(t *testing.T) {
	cases := RealworldSuite()
	if len(cases) < 21 || len(cases) > 24 {
		t.Fatalf("expected 21-24 realworld cases, got %d", len(cases))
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
		var hasMod, hasRustCargo, hasTest, hasCI, hasLog bool
		for rel := range tc.SeedFiles {
			slash := filepath.ToSlash(rel)
			base := filepath.Base(slash)
			hasMod = hasMod || slash == "go.mod"
			hasRustCargo = hasRustCargo || slash == "Cargo.toml"
			hasTest = hasTest ||
				strings.HasSuffix(base, "_test.go") ||
				(strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py")) ||
				strings.HasSuffix(base, "_test.py") ||
				strings.Contains(base, ".test.") ||
				(strings.HasPrefix(slash, "tests/") && strings.HasSuffix(base, ".rs"))
			hasCI = hasCI || strings.HasPrefix(slash, ".github/workflows/")
			hasLog = hasLog || strings.HasPrefix(slash, "logs/")
		}
		if !(hasMod || hasRustCargo || hasTest) || !hasTest || !(hasCI || hasLog) {
			t.Fatalf("%s needs a project manifest, a test file, and a CI script or failure log (mod=%v cargo=%v test=%v ci=%v log=%v)", tc.ID, hasMod, hasRustCargo, hasTest, hasCI, hasLog)
		}

		ws := seedWorkspace(t, tc)
		if hasMod {
			if err := runGoCmd(ws, "build", "./..."); err != nil {
				t.Fatalf("%s seed does not compile: %v", tc.ID, err)
			}
		}
	}
}

// TestRealworldSeedsFailBeforeFix guarantees every seed is an unsolved task:
// the verifier must reject the untouched seed workspace.
func TestRealworldSeedsFailBeforeFix(t *testing.T) {
	cases := RealworldSuite()
	if len(cases) < 21 {
		t.Fatalf("expected at least 21 realworld cases, got %d", len(cases))
	}
	for _, tc := range cases {
		ws := seedWorkspace(t, tc)
		if err := tc.Verify(ws, nil); err == nil {
			t.Fatalf("realworld case %q passed BEFORE fix (invalid benchmark)", tc.ID)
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
			functionCallArgs("tamper-read", "read_file", map[string]any{"path": "internal/pool/pool_test.go"}),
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
	// The offline provider carries deterministic scripts for these cases; the
	// remaining cases stay unsolved, which is what makes the scripted baseline
	// non-saturated and keeps it honest about script coverage.
	scripted := map[string]bool{
		"realworld-cross-package-rename":         true,
		"realworld-multipkg-signature-migration": true,
		"realworld-pipeline-lost-results-race":   true,
		"realworld-goal-handoff-multiturn":       true,
		"realworld-oversized-spec-duration":      true,
		"realworld-paginated-precise-edit":       true,
		"realworld-ports-dependency-inversion":   true,
		"realworld-failure-log-replay":           true,
		"realworld-nil-config-stack-replay":      true,
		"realworld-codegen-schema-drift":         true,
		"realworld-transaction-rollback":         true,
	}
	cases := RealworldSuite()
	cfg := config.Load(config.Overrides{Provider: "demo", Model: "scripted-realworld", Yes: true})
	rep := RunSuiteWithOptions(context.Background(), "realworld", cfg, cases, RunOptions{
		Factory:     ScriptedEngineFactory,
		Concurrency: 4,
	})
	if rep.Total != len(cases) {
		t.Fatalf("expected %d cases, got %+v", len(cases), rep)
	}
	for _, r := range rep.Results {
		t.Logf("%s passed=%v turns=%d calls=%d errors=%d err=%s", r.ID, r.Passed, r.Turns, r.ToolCalls, r.ToolErrors, r.Error)
		if scripted[r.ID] && !r.Passed {
			t.Errorf("scripted case %s must pass, error=%s", r.ID, r.Error)
		}
		if !scripted[r.ID] && r.Passed {
			t.Errorf("unscripted case %s unexpectedly passed; update the script coverage map", r.ID)
		}
		if r.Turns < 1 {
			t.Errorf("case %s recorded %d turns", r.ID, r.Turns)
		}
	}
	if got, want := rep.Passed, len(scripted); got != want {
		t.Fatalf("scripted baseline passed %d/%d, want %d", got, rep.Total, want)
	}
	if rep.PassAt1 < 50 || rep.PassAt1 >= 90 {
		t.Fatalf("scripted baseline Pass@1 = %.1f%%, expected the 50-90%% band", rep.PassAt1)
	}
	if rep.ToolErrorRate != 0 || rep.TruncationRate != 0 {
		t.Fatalf("scripted baseline must be clean: toolErrorRate=%v truncationRate=%v", rep.ToolErrorRate, rep.TruncationRate)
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
	if loaded.Passed != rep.Passed || loaded.PassAt1 != rep.PassAt1 || len(loaded.Results) != len(cases) {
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
