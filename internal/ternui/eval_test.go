package ternui

import (
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/eval"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

func TestSampleRowID(t *testing.T) {
	res := eval.CaseResult{ID: "case-a"}
	// Single runs keep the plain case id.
	if got := sampleRowID(res, 0, 4, 1); got != "case-a" {
		t.Fatalf("single-run row id = %q, want case-a", got)
	}
	// Degenerate case lists never divide.
	if got := sampleRowID(res, 5, 0, 3); got != "case-a" {
		t.Fatalf("zero-case row id = %q, want case-a", got)
	}
	// Multi-run rows are scoped per sequential sample.
	for appended, want := range map[int]string{0: "case-a#1", 3: "case-a#1", 4: "case-a#2", 8: "case-a#3"} {
		if got := sampleRowID(res, appended, 4, 3); got != want {
			t.Fatalf("row id at appended=%d = %q, want %q", appended, got, want)
		}
	}
}

func TestBuildCompareView(t *testing.T) {
	base := eval.SuiteReport{
		SuiteName: "smoke", Provider: "demo", Model: "m1",
		PassRate: 100, PassAt1: 100,
		Results: []eval.CaseResult{
			{ID: "case-a", Passed: true},
			{ID: "case-b", Passed: true},
		},
	}
	cur := eval.SuiteReport{
		SuiteName: "smoke", Provider: "demo", Model: "m2",
		PassRate: 66.7, PassAt1: 66.7, TotalCostUSD: 0.5, TotalMs: 200,
		Results: []eval.CaseResult{
			{ID: "case-a", Passed: true},
			{ID: "case-b", Passed: false},
			{ID: "case-c", Passed: true},
		},
	}
	cmp := eval.CompareReports(base, cur)
	v := buildCompareView(cmp, base, cur)

	table := findFirst[ui.Table](v.Main)
	if table == nil {
		t.Fatal("compare view has no table")
	}
	if len(table.Rows) != 3 {
		t.Fatalf("compare rows = %d, want 3 (current report cases)", len(table.Rows))
	}
	byID := map[string]ui.TableRow{}
	for _, r := range table.Rows {
		byID[r.ID] = r
	}
	badge := func(row ui.TableRow, col string) ui.BadgeCell {
		t.Helper()
		b, ok := row.Cells[col].(ui.BadgeCell)
		if !ok {
			t.Fatalf("row %q cell %q is not a badge", row.ID, col)
		}
		return b
	}

	// case-b regressed: baseline PASS → current FAIL → 回归.
	b := byID["case-b"]
	if got := badge(b, "base"); got.Text != "PASS" || got.Tone != ui.ToneSuccess {
		t.Fatalf("case-b baseline cell = %+v", got)
	}
	if got := badge(b, "cur"); got.Text != "FAIL" || got.Tone != ui.ToneError {
		t.Fatalf("case-b current cell = %+v", got)
	}
	if got := badge(b, "delta"); got.Text != "回归" || got.Tone != ui.ToneError {
		t.Fatalf("case-b delta cell = %+v", got)
	}

	// case-a is unchanged.
	if got := badge(byID["case-a"], "delta"); got.Text != "不变" || got.Tone != ui.ToneMuted {
		t.Fatalf("case-a delta cell = %+v", got)
	}

	// case-c is new: no baseline outcome, accented 新增 delta.
	c := byID["case-c"]
	if got := badge(c, "base"); got.Text != "—" || got.Tone != ui.ToneMuted {
		t.Fatalf("case-c baseline cell = %+v", got)
	}
	if got := badge(c, "delta"); got.Text != "新增" || got.Tone != ui.ToneAccent {
		t.Fatalf("case-c delta cell = %+v", got)
	}

	stats := findFirst[ui.Stats](v.Main)
	if stats == nil || len(stats.Items) != 6 {
		t.Fatalf("compare stats = %+v, want 6 headline items", stats)
	}
	var regr, impr ui.Stat
	for _, s := range stats.Items {
		switch s.Label.String() {
		case "回归":
			regr = s
		case "改善":
			impr = s
		}
	}
	if regr.Value.String() != "1" || regr.Tone != ui.ToneError {
		t.Fatalf("regression stat = %+v, want 1 in error tone", regr)
	}
	if impr.Value.String() != "0" || impr.Tone != ui.ToneMuted {
		t.Fatalf("improvement stat = %+v, want 0 muted", impr)
	}
}
