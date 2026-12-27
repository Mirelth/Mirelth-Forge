package ternui

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

func TestChatProgressResumeBannerAndSlash(t *testing.T) {
	clear := []string{
		session.ProgressEnvHeadless, session.ProgressEnvEval, session.ProgressEnvHarbor,
		session.ProgressUsageJSONEnv, session.ProgressEvalModeEnv, session.ProgressHarborTaskEnv,
		session.ProgressModeEnv,
	}
	for _, key := range clear {
		t.Setenv(key, "")
	}
	dataDir := t.TempDir()
	cwd := t.TempDir()
	if _, err := session.UpdateProgress(dataDir, cwd, session.ProgressPatch{
		ActiveGoal: strPtrLocal("继续 TUI 进度账本"),
		Checklist:  []session.ProgressChecklistItem{{State: session.ProgressStateDoing, ID: "t1", Text: "恢复会话"}},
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
	defer eng.Close()

	a := &chatApp{
		ctx:    context.Background(),
		oscOut: &bytes.Buffer{},
		eng:    eng,
		clip:   newClipboardDecoder(),
	}
	a.refreshProgressResume()
	view := a.view()
	banner := findFirst[ui.Card](view.Main)
	if banner == nil || banner.Key != "progress-resume" {
		t.Fatalf("expected progress-resume banner at top, got %+v", banner)
	}
	var buttons []ui.Button
	for _, child := range banner.Children {
		findAll[ui.Button](child, &buttons)
	}
	if len(buttons) != 3 {
		t.Fatalf("banner buttons = %d, want continue/archive/ignore", len(buttons))
	}
	labels := []string{buttons[0].Text, buttons[1].Text, buttons[2].Text}
	for i, want := range []string{"继续", "归档", "忽略"} {
		if labels[i] != want {
			t.Fatalf("banner button[%d] = %q, want %q", i, labels[i], want)
		}
	}

	// Continue hides the banner and keeps the ledger.
	a.handleProgressBannerAction("continue")
	if a.progressResume != nil {
		t.Fatal("continue should hide banner")
	}
	if !session.ProgressExists(dataDir, cwd) {
		t.Fatal("continue should keep active ledger")
	}

	// /progress show renders the ledger inline.
	a.handleSlash("/progress show")
	if len(a.messages) == 0 || !strings.Contains(a.messages[len(a.messages)-1].text, "继续 TUI 进度账本") {
		t.Fatalf("progress show did not append ledger: %+v", a.messages)
	}

	// /progress edit explains manual editing when the surface has no inline editor.
	a.handleSlash("/progress edit")
	if len(a.messages) == 0 || !strings.Contains(a.messages[len(a.messages)-1].text, "手动编辑") {
		t.Fatalf("/progress edit hint missing: %+v", a.messages)
	}

	// /progress archive removes the active ledger and reports success.
	a.handleSlash("/progress archive")
	if session.ProgressExists(dataDir, cwd) {
		t.Fatal("/progress archive did not remove active ledger")
	}
	if !strings.Contains(a.notice, "归档") {
		t.Fatalf("archive notice = %q", a.notice)
	}
}

func TestChatProgressBannerIgnoreAndArchiveActions(t *testing.T) {
	for _, key := range []string{session.ProgressEnvHeadless, session.ProgressEnvEval, session.ProgressEnvHarbor, session.ProgressModeEnv} {
		t.Setenv(key, "")
	}
	dataDir := t.TempDir()
	cwd := t.TempDir()
	if _, err := session.UpdateProgress(dataDir, cwd, session.ProgressPatch{
		ActiveGoal: strPtrLocal("横幅动作测试"),
		Checklist:  []session.ProgressChecklistItem{{State: session.ProgressStateTodo, ID: "t1", Text: "步骤"}},
		Session:    "seed",
		Trail:      "seed",
	}, session.ProgressOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, Yes: true})
	eng, err := runtime.NewEngine(context.Background(), cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	a := &chatApp{ctx: context.Background(), oscOut: &bytes.Buffer{}, eng: eng, clip: newClipboardDecoder()}
	a.refreshProgressResume()

	a.handleProgressBannerAction("ignore")
	if a.progressResume != nil {
		t.Fatal("ignore should hide banner")
	}
	if !session.ProgressExists(dataDir, cwd) {
		t.Fatal("ignore must keep the ledger file")
	}

	eng2, err := runtime.NewEngine(context.Background(), cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng2.Close()
	a2 := &chatApp{ctx: context.Background(), oscOut: &bytes.Buffer{}, eng: eng2, clip: newClipboardDecoder()}
	a2.refreshProgressResume()
	if a2.progressResume == nil {
		t.Fatal("new session should show banner for archive check")
	}
	a2.handleProgressBannerAction("archive")
	if a2.progressResume != nil {
		t.Fatal("archive should hide banner")
	}
	if session.ProgressExists(dataDir, cwd) {
		t.Fatal("archive action did not remove active ledger")
	}
	if !strings.Contains(a2.notice, "已归档") {
		t.Fatalf("archive notice = %q", a2.notice)
	}
}

func strPtrLocal(s string) *string { return &s }
