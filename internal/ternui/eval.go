package ternui

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/eval"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/stencil-hq/tern/sdk/go/tern"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

// RunEval runs an eval suite with a live native Tern Screen scorecard when TSP
// is available. Returns ran=false when outside Tern so the CLI prints the
// standard Markdown report instead.
func RunEval(
	ctx context.Context,
	suiteName string,
	cfg config.Config,
	cases []eval.EvalCase,
	runOpts eval.RunOptions,
	version string,
) (rep eval.SuiteReport, ran bool) {
	sess, err := Connect(ctx, version)
	if err != nil {
		if errors.Is(err, tern.ErrUnsupported) {
			return eval.SuiteReport{}, false
		}
		return eval.SuiteReport{}, false
	}
	defer sess.Close()
	return runEvalSession(ctx, sess, suiteName, cfg, cases, runOpts), true
}

func runEvalSession(
	ctx context.Context,
	sess *tern.Session,
	suiteName string,
	cfg config.Config,
	cases []eval.EvalCase,
	runOpts eval.RunOptions,
) eval.SuiteReport {
	sf, err := sess.Open(tern.SurfaceOptions{
		Mode:  tern.Screen,
		Title: "Forge Eval · " + suiteName,
		Font:  tern.FontSans,
	})
	if err != nil {
		return eval.RunSuiteWithOptions(ctx, suiteName, cfg, cases, runOpts)
	}

	type liveResult struct {
		res   eval.CaseResult
		rowID string
	}

	var mu sync.Mutex
	results := make([]liveResult, 0, len(cases))
	done := false
	selected := ""
	var rep eval.SuiteReport
	totalCases := len(cases) * max(1, runOpts.Runs)
	runs := runOpts.Runs

	buildView := func() tern.View {
		mu.Lock()
		defer mu.Unlock()
		passed := 0
		tokens := 0
		cost := 0.0
		rows := make([]ui.TableRow, 0, len(results))
		for _, lr := range results {
			r := lr.res
			if r.Passed {
				passed++
			}
			tokens += r.InputTokens + r.OutputTokens
			cost += r.CostUSD
			tone := ui.ToneError
			label := "FAIL"
			if r.Passed {
				tone = ui.ToneSuccess
				label = "PASS"
			}
			rows = append(rows, ui.TableRow{
				ID: lr.rowID,
				Cells: map[string]ui.Cell{
					"id":     ui.T(r.ID),
					"status": ui.BadgeCell{Text: label, Tone: tone},
					"calls":  ui.T(fmt.Sprintf("%d", r.ToolCalls)),
					"tokens": ui.T(fmt.Sprintf("%d", r.InputTokens+r.OutputTokens)),
					"ms":     ui.T(fmt.Sprintf("%dms", r.DurationMs)),
				},
			})
		}
		passRate := 0.0
		if len(results) > 0 {
			passRate = float64(passed) * 100 / float64(len(results))
		}
		statusLabel := i18n.T("运行中…")
		if done {
			statusLabel = i18n.T("已完成")
		}
		items := []ui.Stat{
			{Label: ui.T(i18n.T("进度")), Value: ui.T(fmt.Sprintf("%d/%d", len(results), totalCases))},
			{Label: ui.T(i18n.T("通过率")), Value: ui.T(fmt.Sprintf("%.1f%%", passRate)), Tone: ui.ToneAccent},
			{Label: ui.T("Tokens"), Value: ui.T(fmt.Sprintf("%d", tokens))},
			{Label: ui.T(i18n.T("费用")), Value: ui.T(fmt.Sprintf("$%.4f", cost))},
		}
		// Multi-run aggregation lands only when the suite finishes; its
		// Pass@1 mean, Pass@k and Pass^k join the stats strip then.
		if done && rep.MultiRun != nil {
			m := rep.MultiRun
			items = append(items,
				ui.Stat{Label: ui.T(i18n.T("Pass@1 均值")), Value: ui.T(fmt.Sprintf("%.1f%%", m.PassAt1Mean))},
				ui.Stat{Label: ui.T(fmt.Sprintf("Pass@%d", m.Runs)), Value: ui.T(fmt.Sprintf("%.1f%%", m.PassAtK)), Tone: ui.ToneAccent},
				ui.Stat{Label: ui.T(fmt.Sprintf("Pass^%d", m.Runs)), Value: ui.T(fmt.Sprintf("%.1f%%", m.PassAllK))},
			)
		}
		return tern.View{
			Main: ui.Nodes(
				ui.Row{
					Gap: ui.GapSM,
					Children: ui.Nodes(
						ui.Text{Spans: []ui.Span{{T: "Forge Eval · " + suiteName, S: "title"}}},
						ui.Text{Common: ui.Common{Tone: ui.ToneMuted, Grow: 1}, Text: fmt.Sprintf("%s / %s · %s", cfg.Provider, cfg.Model, statusLabel)},
					),
				},
				ui.Stats{Items: items},
				ui.Table{
					Common: ui.Common{
						Key: "cases",
						OnSelect: func(ev *tern.Select) {
							mu.Lock()
							selected = ev.Item
							mu.Unlock()
						},
					},
					Cols: []ui.Column{
						{ID: "id", Head: ui.T(i18n.T("用例")), Grow: 1, Priority: 5, Mono: true},
						{ID: "status", Head: ui.T(i18n.T("结果")), Priority: 4},
						{ID: "calls", Head: ui.T(i18n.T("工具调用")), Align: ui.AlignEnd, Mono: true, Priority: 3},
						{ID: "tokens", Head: ui.T("Tokens"), Align: ui.AlignEnd, Mono: true, Priority: 2},
						{ID: "ms", Head: ui.T(i18n.T("耗时")), Align: ui.AlignEnd, Mono: true, Priority: 1},
					},
					Rows:       rows,
					Selectable: true,
					Selected:   selected,
					Empty:      ui.T(i18n.T("等待评测用例结果…")),
				},
			),
			Dock: ui.Nodes(ui.Status{
				Children: ui.Nodes(
					ui.Seg{Icon: ui.IconName("app-forge"), Text: suiteName},
					ui.Seg{Side: ui.SideRight, Text: i18n.T("esc/q/enter 结束并输出报告")},
				),
			}),
		}
	}

	_ = sf.Render(buildView())

	prevOnResult := runOpts.OnResult
	runOpts.OnResult = func(res eval.CaseResult) {
		if prevOnResult != nil {
			prevOnResult(res)
		}
		mu.Lock()
		rowID := sampleRowID(res, len(results), len(cases), runs)
		results = append(results, liveResult{res: res, rowID: rowID})
		if selected == "" {
			selected = rowID
		}
		mu.Unlock()
		_ = sf.Render(buildView())
	}
	// Suppress stderr text spam while drawing the live surface.
	runOpts.Progress = nil

	evalDone := make(chan struct{})
	go func() {
		defer close(evalDone)
		r := eval.RunSuiteWithOptions(ctx, suiteName, cfg, cases, runOpts)
		mu.Lock()
		rep = r
		done = true
		mu.Unlock()
		_ = sf.Render(buildView())
	}()

	<-evalDone
	_ = sess.Run(ctx, func(in tern.Input) error {
		k, ok := in.(tern.Key)
		if ok && (k.Is("escape") || k.Is("enter") || k.Is("q") || k.Is("ctrl+c") || k.Is("ctrl+d")) {
			return tern.ErrStop
		}
		return nil
	})
	return rep
}

// sampleRowID scopes a live result row to its sample when a suite runs more
// than once, keeping ui.Table row ids unique so the selection highlight never
// jumps between samples of the same case. Runs are sequential, so the number
// of results appended before this one identifies the sample.
func sampleRowID(res eval.CaseResult, appended, nCases, runs int) string {
	if runs <= 1 || nCases <= 0 {
		return res.ID
	}
	return fmt.Sprintf("%s#%d", res.ID, appended/nCases+1)
}

// RunEvalCompare renders a baseline-vs-current eval comparison natively in
// Tern (headline deltas plus a per-case regression table). Returns (false, 0)
// when TSP is unavailable so the CLI prints the Markdown diff instead.
func RunEvalCompare(ctx context.Context, baseRep, curRep eval.SuiteReport, version string) (ran bool, exitCode int) {
	sess, err := Connect(ctx, version)
	if err != nil {
		return false, 0
	}
	defer sess.Close()
	return true, runEvalCompareSession(ctx, sess, baseRep, curRep)
}

func runEvalCompareSession(ctx context.Context, sess *tern.Session, baseRep, curRep eval.SuiteReport) int {
	sf, err := sess.Open(tern.SurfaceOptions{
		Mode:  tern.Screen,
		Title: "Forge Eval Compare · " + baseRep.SuiteName,
		Font:  tern.FontSans,
	})
	if err != nil {
		return 1
	}
	_ = sf.Render(buildCompareView(eval.CompareReports(baseRep, curRep), baseRep, curRep))
	err = sess.Run(ctx, func(in tern.Input) error {
		k, ok := in.(tern.Key)
		if ok && (k.Is("escape") || k.Is("enter") || k.Is("q") || k.Is("ctrl+c") || k.Is("ctrl+d")) {
			return tern.ErrStop
		}
		return nil
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		return 1
	}
	return 0
}

// buildCompareView renders the regression diff: headline deltas plus a
// per-case table merging baseline and current outcomes.
func buildCompareView(cmp eval.CompareResult, baseRep, curRep eval.SuiteReport) tern.View {
	regr := make(map[string]bool, len(cmp.Regressions))
	for _, id := range cmp.Regressions {
		regr[id] = true
	}
	impr := make(map[string]bool, len(cmp.Improvements))
	for _, id := range cmp.Improvements {
		impr[id] = true
	}
	basePass := make(map[string]bool, len(baseRep.Results))
	for _, r := range baseRep.Results {
		basePass[r.ID] = r.Passed
	}

	rows := make([]ui.TableRow, 0, len(curRep.Results))
	for _, r := range curRep.Results {
		_, inBase := basePass[r.ID]
		status, tone := i18n.T("不变"), ui.ToneMuted
		switch {
		case regr[r.ID]:
			status, tone = i18n.T("回归"), ui.ToneError
		case impr[r.ID]:
			status, tone = i18n.T("改善"), ui.ToneSuccess
		case !inBase:
			status, tone = i18n.T("新增"), ui.ToneAccent
		}
		baseLabel, baseTone := "—", ui.ToneMuted
		if inBase {
			baseLabel, baseTone = "FAIL", ui.ToneError
			if basePass[r.ID] {
				baseLabel, baseTone = "PASS", ui.ToneSuccess
			}
		}
		curLabel, curTone := "FAIL", ui.ToneError
		if r.Passed {
			curLabel, curTone = "PASS", ui.ToneSuccess
		}
		rows = append(rows, ui.TableRow{
			ID: r.ID,
			Cells: map[string]ui.Cell{
				"id":     ui.T(r.ID),
				"base":   ui.BadgeCell{Text: baseLabel, Tone: baseTone},
				"cur":    ui.BadgeCell{Text: curLabel, Tone: curTone},
				"delta":  ui.BadgeCell{Text: status, Tone: tone},
				"tokens": ui.T(fmt.Sprintf("%d", r.InputTokens+r.OutputTokens)),
				"ms":     ui.T(fmt.Sprintf("%dms", r.DurationMs)),
			},
		})
	}

	regrTone := ui.ToneMuted
	if len(cmp.Regressions) > 0 {
		regrTone = ui.ToneError
	}
	imprTone := ui.ToneMuted
	if len(cmp.Improvements) > 0 {
		imprTone = ui.ToneSuccess
	}
	return tern.View{
		Main: ui.Nodes(
			ui.Row{
				Gap: ui.GapSM,
				Children: ui.Nodes(
					ui.Text{Spans: []ui.Span{{T: i18n.T("Forge Eval 对比"), S: "title"}}},
					ui.Text{Common: ui.Common{Tone: ui.ToneMuted, Grow: 1}, Text: fmt.Sprintf("%s → %s", cmp.BaselineName, cmp.CurrentName)},
				),
			},
			ui.Stats{
				Items: []ui.Stat{
					{Label: ui.T(i18n.T("通过率变化")), Value: ui.T(fmt.Sprintf("%+.1f%%", cmp.PassRateDelta))},
					{Label: ui.T(i18n.T("Pass@1 变化")), Value: ui.T(fmt.Sprintf("%+.1f%%", cmp.PassAt1Delta))},
					{Label: ui.T(i18n.T("费用变化")), Value: ui.T(fmt.Sprintf("$%+.4f", cmp.CostDeltaUSD))},
					{Label: ui.T(i18n.T("耗时变化")), Value: ui.T(fmt.Sprintf("%+dms", cmp.LatencyDeltaMs))},
					{Label: ui.T(i18n.T("回归")), Value: ui.T(fmt.Sprintf("%d", len(cmp.Regressions))), Tone: regrTone},
					{Label: ui.T(i18n.T("改善")), Value: ui.T(fmt.Sprintf("%d", len(cmp.Improvements))), Tone: imprTone},
				},
			},
			ui.Table{
				Common: ui.Common{Key: "compare"},
				Cols: []ui.Column{
					{ID: "id", Head: ui.T(i18n.T("用例")), Grow: 1, Priority: 5, Mono: true},
					{ID: "base", Head: ui.T("Baseline"), Priority: 4},
					{ID: "cur", Head: ui.T("Current"), Priority: 4},
					{ID: "delta", Head: ui.T(i18n.T("变化")), Priority: 4},
					{ID: "tokens", Head: ui.T("Tokens"), Align: ui.AlignEnd, Mono: true, Priority: 2},
					{ID: "ms", Head: ui.T(i18n.T("耗时")), Align: ui.AlignEnd, Mono: true, Priority: 1},
				},
				Rows:  rows,
				Empty: ui.T(i18n.T("两次报告均无用例结果。")),
			},
		),
		Dock: ui.Nodes(ui.Status{
			Children: ui.Nodes(
				ui.Seg{Icon: ui.IconName("app-forge"), Text: "eval-compare"},
				ui.Seg{Side: ui.SideRight, Text: i18n.T("esc/q/enter 退出")},
			),
		}),
	}
}
