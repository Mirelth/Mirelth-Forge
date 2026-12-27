package tui

import (
	"context"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
)

func newProgressBannerTestEngine(t *testing.T, dataDir, cwd, goal string) *runtime.Engine {
	t.Helper()
	for _, key := range []string{
		session.ProgressEnvHeadless, session.ProgressEnvEval, session.ProgressEnvHarbor,
		session.ProgressUsageJSONEnv, session.ProgressEvalModeEnv, session.ProgressHarborTaskEnv,
		session.ProgressModeEnv,
	} {
		t.Setenv(key, "")
	}
	if _, err := session.UpdateProgress(dataDir, cwd, session.ProgressPatch{
		ActiveGoal: &goal,
		Checklist:  []session.ProgressChecklistItem{{State: session.ProgressStateDoing, ID: "t1", Text: "恢复会话"}, {State: session.ProgressStateDone, ID: "t2", Text: "完成前置"}},
		Blockers:   []string{"下一步：选择继续"},
		Session:    "seed",
		Trail:      "seed",
		Findings:   []string{"seed finding"},
	}, session.ProgressOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, Yes: true})
	eng, err := runtime.NewEngine(context.Background(), cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	return eng
}

func testRefreshBanner(eng *runtime.Engine, m *Model) func() {
	return func() {
		if info, ok := eng.ProgressResumeInfo(); ok {
			m.Banner = buildProgressResumeBanner(info)
		} else {
			m.Banner = nil
		}
	}
}

func TestProgressResumeBannerContinueArchiveIgnoreAndEsc(t *testing.T) {
	ctx := context.Background()

	// 1. Continue via empty Enter -> picker -> Enter
	dataDir, cwd := t.TempDir(), t.TempDir()
	eng := newProgressBannerTestEngine(t, dataDir, cwd, "继续经典 TUI 进度账本")
	m := NewModel(80, 24)
	refresh := testRefreshBanner(eng, m)
	refresh()
	if m.Banner == nil || m.Banner.Kind != progressResumeKind {
		t.Fatalf("expected progress_resume banner, got %+v", m.Banner)
	}
	if !strings.Contains(m.Banner.Body, "继续经典 TUI 进度账本") || !strings.Contains(m.Banner.Body, "1/2") {
		t.Fatalf("unexpected banner body: %q", m.Banner.Body)
	}
	var cancel context.CancelFunc
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyEnter}, &cancel, func(string) {}, func(string, string) {}, func() {}, refresh)
	if m.Picker == nil || m.Picker.Kind != progressResumeKind || len(m.Picker.Items) != 3 {
		t.Fatalf("expected 3-item progress_resume picker, got %+v", m.Picker)
	}
	handleKeyEvent(ctx, eng, m, KeyEvent{Kind: KeyEnter}, &cancel, func(string) {}, func(string, string) {}, func() {}, refresh)
	if m.Picker != nil || m.Banner != nil {
		t.Fatalf("continue should close picker and banner: picker=%+v banner=%+v", m.Picker, m.Banner)
	}
	if !session.ProgressExists(dataDir, cwd) {
		t.Fatal("continue must keep active ledger file")
	}
	if _, ok := eng.ProgressResumeInfo(); ok {
		t.Fatal("banner should remain hidden after continue")
	}

	// 2. Archive via picker item index 1
	dataDir2, cwd2 := t.TempDir(), t.TempDir()
	eng2 := newProgressBannerTestEngine(t, dataDir2, cwd2, "归档测试目标")
	m2 := NewModel(80, 24)
	refresh2 := testRefreshBanner(eng2, m2)
	refresh2()
	handleKeyEvent(ctx, eng2, m2, KeyEvent{Kind: KeyEnter}, &cancel, func(string) {}, func(string, string) {}, func() {}, refresh2)
	handleKeyEvent(ctx, eng2, m2, KeyEvent{Kind: KeyDown}, &cancel, func(string) {}, func(string, string) {}, func() {}, refresh2)
	handleKeyEvent(ctx, eng2, m2, KeyEvent{Kind: KeyEnter}, &cancel, func(string) {}, func(string, string) {}, func() {}, refresh2)
	if m2.Banner != nil {
		t.Fatal("archive should clear banner")
	}
	if session.ProgressExists(dataDir2, cwd2) {
		t.Fatal("archive must remove active ledger file")
	}

	// 3. Ignore via picker item index 2
	dataDir3, cwd3 := t.TempDir(), t.TempDir()
	eng3 := newProgressBannerTestEngine(t, dataDir3, cwd3, "忽略测试目标")
	m3 := NewModel(80, 24)
	refresh3 := testRefreshBanner(eng3, m3)
	refresh3()
	handleKeyEvent(ctx, eng3, m3, KeyEvent{Kind: KeyEnter}, &cancel, func(string) {}, func(string, string) {}, func() {}, refresh3)
	handleKeyEvent(ctx, eng3, m3, KeyEvent{Kind: KeyDown}, &cancel, func(string) {}, func(string, string) {}, func() {}, refresh3)
	handleKeyEvent(ctx, eng3, m3, KeyEvent{Kind: KeyDown}, &cancel, func(string) {}, func(string, string) {}, func() {}, refresh3)
	handleKeyEvent(ctx, eng3, m3, KeyEvent{Kind: KeyEnter}, &cancel, func(string) {}, func(string, string) {}, func() {}, refresh3)
	if m3.Banner != nil {
		t.Fatal("ignore should clear banner")
	}
	if !session.ProgressExists(dataDir3, cwd3) {
		t.Fatal("ignore must preserve active ledger file")
	}

	// 4. Esc ignores and preserves ledger
	dataDir4, cwd4 := t.TempDir(), t.TempDir()
	eng4 := newProgressBannerTestEngine(t, dataDir4, cwd4, "Esc 忽略目标")
	m4 := NewModel(80, 24)
	refresh4 := testRefreshBanner(eng4, m4)
	refresh4()
	handleKeyEvent(ctx, eng4, m4, KeyEvent{Kind: KeyEsc}, &cancel, func(string) {}, func(string, string) {}, func() {}, refresh4)
	if m4.Banner != nil {
		t.Fatal("Esc should clear progress banner")
	}
	if !session.ProgressExists(dataDir4, cwd4) {
		t.Fatal("Esc ignore must preserve active ledger file")
	}
	if !strings.Contains(m4.StatusNote, "忽略") {
		t.Fatalf("expected ignore status note, got %q", m4.StatusNote)
	}
}

func TestSlashCatalogIncludesProgressAndColonyRetry(t *testing.T) {
	ed := &InputEditor{}
	ed.Set("/pro")
	kind, items := ComputeCompletions(t.TempDir(), ed)
	if kind != "slash" {
		t.Fatalf("kind = %q, want slash", kind)
	}
	foundProgress := false
	for _, it := range items {
		if it.Insert == "/progress" {
			foundProgress = true
		}
	}
	if !foundProgress {
		t.Fatalf("/progress missing from completions: %+v", items)
	}

	ed.Set("/col")
	_, colItems := ComputeCompletions(t.TempDir(), ed)
	foundRetry := false
	for _, it := range colItems {
		if it.Insert == "/colony" && strings.Contains(it.Label, "retry") {
			foundRetry = true
		}
	}
	if !foundRetry {
		t.Fatalf("/colony completion missing retry: %+v", colItems)
	}

	ed.Set("/tea")
	_, teamItems := ComputeCompletions(t.TempDir(), ed)
	foundTeamRetry := false
	for _, it := range teamItems {
		if it.Insert == "/team" && strings.Contains(it.Label, "retry") {
			foundTeamRetry = true
		}
	}
	if !foundTeamRetry {
		t.Fatalf("/team completion missing retry: %+v", teamItems)
	}
}

func TestFormatCacheBadge(t *testing.T) {
	cases := []struct {
		in, hit int
		want    string
	}{
		{10000, 0, "cache 0% ⚠"},
		{10000, 1500, "cache 15% ⚠"},
		{10000, 8200, "cache 82%"},
		{500, 0, ""},
		{500, 250, "cache 50%"},
	}
	for _, tc := range cases {
		if got := FormatCacheBadge(tc.in, tc.hit); got != tc.want {
			t.Fatalf("FormatCacheBadge(%d, %d) = %q, want %q", tc.in, tc.hit, got, tc.want)
		}
	}
}
