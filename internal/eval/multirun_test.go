package eval

import (
	"context"
	"fmt"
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

func rel(t *testing.T, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-6 {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func syntheticRun(provider string, results ...CaseResult) SuiteReport {
	rep := SuiteReport{
		SuiteName: provider, Provider: "demo", Model: "synthetic",
		Total: len(results), ByCategory: map[string]CategoryStat{}, Results: results,
	}
	for _, r := range results {
		if r.Passed {
			rep.Passed++
		}
		rep.TotalToolCalls += r.ToolCalls
		rep.TotalToolErrors += r.ToolErrors
		rep.TotalTokens += r.InputTokens + r.OutputTokens
		rep.TotalCostUSD += r.CostUSD
		rep.TotalTurns += r.Turns
		if r.Truncated {
			rep.TruncatedCount++
		}
	}
	if rep.Total > 0 {
		rep.PassRate = float64(rep.Passed) / float64(rep.Total) * 100
		rep.PassAt1 = rep.PassRate
	}
	return rep
}

func TestAggregateRunsStatistics(t *testing.T) {
	runs := []SuiteReport{
		syntheticRun("run1",
			CaseResult{ID: "a", Category: "c", Passed: true, ToolCalls: 4, InputTokens: 10, OutputTokens: 5, CostUSD: 0.01, Turns: 1},
			CaseResult{ID: "b", Category: "c", Passed: false, ToolCalls: 2, Turns: 1},
			CaseResult{ID: "c", Category: "d", Passed: true, ToolCalls: 2, Turns: 2},
		),
		syntheticRun("run2",
			CaseResult{ID: "a", Category: "c", Passed: true, ToolCalls: 4, Turns: 1},
			CaseResult{ID: "b", Category: "c", Passed: true, ToolCalls: 3, Turns: 1},
			CaseResult{ID: "c", Category: "d", Passed: false, ToolCalls: 1, Turns: 1, Truncated: true},
		),
		syntheticRun("run3",
			CaseResult{ID: "a", Category: "c", Passed: false, ToolCalls: 5, Turns: 1},
			CaseResult{ID: "b", Category: "c", Passed: false, ToolCalls: 2, Turns: 1},
			CaseResult{ID: "c", Category: "d", Passed: true, ToolCalls: 2, Turns: 1},
		),
	}
	agg := AggregateRuns("multi", config.Config{Provider: "demo", Model: "synthetic"}, runs)
	if agg.Runs != 3 || agg.MultiRun == nil {
		t.Fatalf("aggregate missing multi-run section: %+v", agg)
	}
	rel(t, agg.MultiRun.PassAt1Mean, 500.0/9.0)
	// Per-run Pass@1 are 200/3, 200/3 and 100/3; population variance is 2000/9.
	rel(t, agg.MultiRun.PassAt1Variance, 20000.0/81.0)
	rel(t, agg.MultiRun.PassAt1StdDev, math.Sqrt(20000.0/81.0))
	rel(t, agg.MultiRun.PassAt1Min, 100.0/3.0)
	rel(t, agg.MultiRun.PassAt1Max, 200.0/3.0)
	rel(t, agg.MultiRun.PassAtK, 100)
	rel(t, agg.MultiRun.PassAllK, 0)
	if agg.Passed != 0 {
		t.Fatalf("strict Passed must be 0 when no case passed every run, got %d", agg.Passed)
	}
	rel(t, agg.PassAt1, agg.MultiRun.PassAt1Mean)
	if agg.TotalToolCalls != 25 || agg.TruncatedCount != 1 {
		t.Fatalf("tool/truncation totals wrong: calls=%d truncated=%d", agg.TotalToolCalls, agg.TruncatedCount)
	}
	rel(t, agg.MultiRun.MeanTokensPerRun, 5)
	byID := map[string]CaseResult{}
	for _, r := range agg.Results {
		byID[r.ID] = r
	}
	if got := byID["a"]; got.Samples != 3 || got.Passes != 2 || !got.PassAtK || got.PassAllK {
		t.Fatalf("case a aggregate wrong: %+v", got)
	}
	if got := byID["b"]; got.Samples != 3 || got.Passes != 1 {
		t.Fatalf("case b aggregate wrong: %+v", got)
	}
	// Case-level Pass@1 reflects the first single attempt, not a >50% majority.
	if !byID["a"].PassAt1 || byID["b"].PassAt1 || !byID["c"].PassAt1 {
		t.Fatalf("case PassAt1 must mirror the first sample: a=%v b=%v c=%v",
			byID["a"].PassAt1, byID["b"].PassAt1, byID["c"].PassAt1)
	}
	rel(t, byID["a"].SamplePassRate, 200.0/3.0)
	rel(t, byID["a"].SampleVariance, (200.0/3.0)*(100-200.0/3.0))
	md := agg.RenderMarkdown()
	for _, want := range []string{"多次采样", "Pass@1 均值", "Pass^3", "Pass@3", "逐题多次采样"} {
		if !strings.Contains(md, want) {
			t.Fatalf("multi-run markdown missing %q:\n%s", want, md)
		}
	}
	// Labels must match values: per-sample average first, all-sample total second.
	if !strings.Contains(md, "平均轮次（每次采样 / 全局） | 1.11 / 3.33 |") {
		t.Fatalf("multi-run avg-turn label/value mismatch:\n%s", md)
	}
	if _, err := agg.MarshalJSONBytes(); err != nil {
		t.Fatalf("aggregate JSON failed: %v", err)
	}
}

func TestRepeatedSamplingProducesVariance(t *testing.T) {
	var mu sync.Mutex
	attempt := 0
	factory := func(ctx context.Context, c config.Config) (*runtime.Engine, error) {
		mu.Lock()
		attempt++
		current := attempt
		mu.Unlock()
		eng, err := runtime.NewEngine(ctx, c, runtime.EngineOptions{})
		if err != nil {
			return nil, err
		}
		var calls []synth.FunctionCall
		if current%2 == 1 {
			calls = []synth.FunctionCall{
				readCall("flaky-r", "a.txt"),
				writeCall("flaky-1", "a.txt", "ok\n"),
			}
		}
		eng.Provider = NewScriptedProvider(calls)
		if err := eng.RebuildAgent(); err != nil {
			eng.Close()
			return nil, err
		}
		return eng, nil
	}
	tc := EvalCase{
		ID:        "sampling-flaky",
		Category:  "unit",
		Title:     "奇数次采样通过、偶数次失败",
		SeedFiles: map[string]string{"a.txt": "bad\n"},
		Prompt:    "write ok",
		Verify: func(ws string, _ *runtime.TurnOutput) error {
			raw, err := os.ReadFile(filepath.Join(ws, "a.txt"))
			if err != nil {
				return err
			}
			if string(raw) != "ok\n" {
				return fmt.Errorf("a.txt = %q", raw)
			}
			return nil
		},
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Model: "scripted-flaky", Yes: true})
	rep := RunSuiteWithOptions(context.Background(), "flaky", cfg, []EvalCase{tc}, RunOptions{Factory: factory, Runs: 3, Concurrency: 1})
	if rep.MultiRun == nil || rep.MultiRun.Runs != 3 {
		t.Fatalf("expected 3 samples, got %+v", rep)
	}
	if rep.Total != 1 || rep.Passed != 0 {
		t.Fatalf("strict pass count must be 0 for a flaky case, got %+v", rep)
	}
	rel(t, rep.PassAt1, 200.0/3.0)
	rel(t, rep.MultiRun.PassAt1Variance, 20000.0/9.0)
	rel(t, rep.MultiRun.PassAtK, 100)
	rel(t, rep.MultiRun.PassAllK, 0)
	r := rep.Results[0]
	if r.Samples != 3 || r.Passes != 2 || !r.PassAtK || r.PassAllK {
		t.Fatalf("per-case sampling stats wrong: %+v", r)
	}
	if got := rep.MultiRun.AvgTurns; math.Abs(got-1) > 1e-9 {
		t.Fatalf("avg turns = %v, want 1", got)
	}
}

func TestMultiTurnFollowUpsDriveSameSession(t *testing.T) {
	tc := EvalCase{
		ID:        "multiturn-scripted",
		Category:  "long-horizon",
		Title:     "三轮续轮：每轮各写一次，后续轮必须真的执行工具",
		SeedFiles: map[string]string{"a.txt": ""},
		Prompt:    "第一轮：把 one 写入 a.txt",
		FollowUps: []string{"第二轮：把 a.txt 覆盖为 one-two", "第三轮：把 a.txt 覆盖为 one-two-three"},
		Verify: func(ws string, _ *runtime.TurnOutput) error {
			raw, err := os.ReadFile(filepath.Join(ws, "a.txt"))
			if err != nil {
				return err
			}
			if string(raw) != "three" {
				return fmt.Errorf("a.txt = %q", raw)
			}
			return nil
		},
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Model: "scripted-multiturn", Yes: true})
	rep := RunSuiteWithOptions(context.Background(), "multiturn", cfg, []EvalCase{tc}, RunOptions{
		Factory: func(ctx context.Context, c config.Config) (*runtime.Engine, error) {
			eng, err := runtime.NewEngine(ctx, c, runtime.EngineOptions{})
			if err != nil {
				return nil, err
			}
			eng.Provider = NewScriptedProvider(
				[]synth.FunctionCall{readCall("t1-r", "a.txt"), writeCall("t1-w", "a.txt", "one")},
				[]synth.FunctionCall{readCall("t2-r", "a.txt"), editCall("t2-e", "a.txt", "one", "two")},
				[]synth.FunctionCall{bashCall("t3-b", "printf three > a.txt")},
			)
			if err := eng.RebuildAgent(); err != nil {
				eng.Close()
				return nil, err
			}
			return eng, nil
		},
		Concurrency: 1,
	})
	if rep.Total != 1 || rep.Passed != 1 {
		t.Fatalf("expected multi-turn case to pass, got %+v", rep.Results)
	}
	if rep.Results[0].Turns != 3 || rep.TotalTurns != 3 {
		t.Fatalf("turns = %d (suite %d), want 3", rep.Results[0].Turns, rep.TotalTurns)
	}
	if got := rep.Results[0].ToolCalls; got != 5 {
		t.Fatalf("tool calls = %d, want 5 (read+write, read+edit, bash)", got)
	}
	if rep.AvgTurns != 3 {
		t.Fatalf("avg turns = %v, want 3", rep.AvgTurns)
	}
}

func TestLoadLegacyReportKeepsCompareWorking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.json")
	legacy := `{"suiteName":"legacy","provider":"openai","model":"old","total":1,"passed":1,"passRate":100,"results":[{"id":"case-a","title":"t","passed":true,"toolCalls":3,"inputTokens":10,"outputTokens":5}]}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	rep, err := LoadSuiteReport(path)
	if err != nil {
		t.Fatal(err)
	}
	if rep.PassAt1 != 100 || rep.MultiRun != nil || len(rep.Results) != 1 || !rep.Results[0].PassAt1 {
		t.Fatalf("legacy report not normalized: %+v", rep)
	}
	cmp := CompareReports(rep, rep)
	if len(cmp.Regressions) != 0 || cmp.PassAt1Delta != 0 {
		t.Fatalf("legacy self-compare failed: %+v", cmp)
	}
}

func TestRenderMarkdownMultiRunSeparatesPassAt1MeanFromPassAllK(t *testing.T) {
	run1 := SuiteReport{
		Results: []CaseResult{{ID: "c1", Category: "bugfix", Passed: true, PassAt1: true}},
		Total:   1, Passed: 1, PassRate: 100, PassAt1: 100,
	}
	run2 := SuiteReport{
		Results: []CaseResult{{ID: "c1", Category: "bugfix", Passed: false}},
		Total:   1, Passed: 0, PassRate: 0, PassAt1: 0,
	}
	agg := AggregateRuns("multi", config.Config{Provider: "demo", Model: "m"}, []SuiteReport{run1, run2})
	md := agg.RenderMarkdown()
	if !strings.Contains(md, "Pass@1 均值**：50.0%") {
		t.Fatalf("multi-run header missing Pass@1 mean:\n%s", md)
	}
	if !strings.Contains(md, "Pass^2（全部通过）**：0/1 (0.0%)") {
		t.Fatalf("multi-run header missing strict Pass^k count:\n%s", md)
	}
	if strings.Contains(md, "Pass@1**：0/1") {
		t.Fatalf("multi-run header still mixes PassAllK count with Pass@1 label:\n%s", md)
	}
	if !strings.Contains(md, "Pass^k 严格通过") || !strings.Contains(md, "| bugfix | 50.0% | 0 / 1 |") {
		t.Fatalf("multi-run category table mixes metrics:\n%s", md)
	}
}

func TestAggregateRunsPreservesJudgeScores(t *testing.T) {
	run1 := SuiteReport{Results: []CaseResult{{ID: "c1", Passed: true, Judge: &JudgeScore{Correctness: 4, Minimality: 4, Clarity: 5, Overall: 4.33, Rationale: "r1"}}}}
	run2 := SuiteReport{Results: []CaseResult{{ID: "c1", Passed: true, Judge: &JudgeScore{Correctness: 5, Minimality: 4, Clarity: 5, Overall: 4.67, Rationale: "r2"}}}}
	agg := AggregateRuns("test", config.Config{}, []SuiteReport{run1, run2})
	if len(agg.Results) != 1 || agg.Results[0].Judge == nil {
		t.Fatalf("expected aggregated Judge score, got %+v", agg.Results)
	}
	if agg.Results[0].Judge.Overall < 4.49 || agg.Results[0].Judge.Overall > 4.51 {
		t.Fatalf("averaged Overall = %v, want 4.5", agg.Results[0].Judge.Overall)
	}
	if agg.AvgJudgeScore < 4.49 || agg.AvgJudgeScore > 4.51 {
		t.Fatalf("report.AvgJudgeScore = %v, want 4.5", agg.AvgJudgeScore)
	}
}

func TestAggregateRunsPassAt1UsesSingleAttempt(t *testing.T) {
	runs := []SuiteReport{
		syntheticRun("r1", CaseResult{ID: "x", Passed: false}),
		syntheticRun("r2", CaseResult{ID: "x", Passed: true}),
		syntheticRun("r3", CaseResult{ID: "x", Passed: true}),
	}
	agg := AggregateRuns("multi", config.Config{Provider: "demo", Model: "synthetic"}, runs)
	if len(agg.Results) != 1 {
		t.Fatalf("expected one aggregated case, got %+v", agg.Results)
	}
	got := agg.Results[0]
	if got.PassAt1 {
		t.Fatalf("PassAt1 must reflect the first single attempt (failed), got %+v", got)
	}
	if !got.PassAtK || got.PassAllK {
		t.Fatalf("PassAtK/PassAllK wrong: %+v", got)
	}
}
