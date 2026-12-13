package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func newPlanTestConfig(t *testing.T) *config.Config {
	t.Helper()
	return &config.Config{
		Cwd:     t.TempDir(),
		DataDir: t.TempDir(),
		Mode:    config.ModePlan,
	}
}

func newPlanTestGuard(cfg *config.Config, ask AskUserFunc) *Guard {
	return &Guard{
		Cfg:         cfg,
		SessionMeta: func() (string, string) { return "sess-test", "main" },
		AskUser:     ask,
	}
}

func TestSessionPlanPathSanitizesSessionID(t *testing.T) {
	dataDir := t.TempDir()
	cases := map[string]string{
		"sess-1":   "sess-1.md",
		"":         "default.md",
		"..":       "default.md",
		"../evil":  "default.md",
		"a/b":      "default.md",
		`a\b`:      "default.md",
		"a..b":     "default.md",
		"a_b.c-12": "a_b.c-12.md",
	}
	for id, want := range cases {
		got := SessionPlanPath(dataDir, id)
		if filepath.Base(got) != want {
			t.Fatalf("SessionPlanPath(%q) = %q, want base %q", id, got, want)
		}
		if filepath.Dir(got) != filepath.Join(dataDir, "plans") {
			t.Fatalf("SessionPlanPath(%q) escaped plans dir: %q", id, got)
		}
	}
	if got := SessionPlanPath("", "sess-1"); got != "" {
		t.Fatalf("empty dataDir should produce empty path, got %q", got)
	}
}

func TestPlanStoreSaveLoadAndDecision(t *testing.T) {
	store := NewPlanStore(t.TempDir(), "sess-1")
	if plan, err := store.Load(); err != nil || plan != "" {
		t.Fatalf("missing plan = %q, %v", plan, err)
	}
	if err := store.Save("迁移到新 API", "1. 修改 a.go\n2. 运行 go test"); err != nil {
		t.Fatalf("Save: %v", err)
	}
	plan, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, want := range []string{"迁移到新 API", "1. 修改 a.go", "2. 运行 go test"} {
		if !strings.Contains(plan, want) {
			t.Fatalf("plan missing %q:\n%s", want, plan)
		}
	}
	if err := store.RecordDecision(true, PlanApproveLabel, ""); err != nil {
		t.Fatalf("RecordDecision: %v", err)
	}
	plan, _ = store.Load()
	if !strings.Contains(plan, "审批结果：已批准") || !strings.Contains(plan, PlanApproveLabel) {
		t.Fatalf("decision not recorded:\n%s", plan)
	}
	if _, err := os.Stat(store.Path()); err != nil {
		t.Fatalf("plan file missing: %v", err)
	}
}

func TestPlanStoreSaveDoesNotDuplicateSummary(t *testing.T) {
	store := NewPlanStore(t.TempDir(), "sess-1")
	summary := "迁移到新 API"
	plan := summary + "\n\n1. 修改 a.go\n2. 运行 go test"
	if err := store.Save(summary, plan); err != nil {
		t.Fatalf("Save: %v", err)
	}
	raw, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := strings.Count(raw, summary); got != 1 {
		t.Fatalf("summary repeated %d times:\n%s", got, raw)
	}
	if !strings.HasPrefix(strings.TrimSpace(raw), summary) || !strings.Contains(raw, "1. 修改 a.go") {
		t.Fatalf("unexpected plan content:\n%s", raw)
	}
}

func TestExitPlanModeToolPersistsAndSwitchesToBuild(t *testing.T) {
	cfg := newPlanTestConfig(t)
	var gotReq AskUserRequest
	guard := newPlanTestGuard(cfg, func(_ context.Context, req AskUserRequest) (AskUserResponse, error) {
		gotReq = req
		return AskUserResponse{Answer: PlanApproveLabel, SelectedIndex: 0}, nil
	})

	res := runTool(t, newExitPlanModeTool(cfg, guard), map[string]any{
		"summary": "迁移到新 API",
		"plan":    "1. 修改 a.go\n2. 运行 go test ./...",
	})
	if res.isError {
		t.Fatalf("unexpected error: %s", res.content)
	}
	if cfg.Mode != config.ModeBuild {
		t.Fatalf("approved plan should switch to Build, got mode %q", cfg.Mode)
	}
	if !strings.Contains(res.content, "已自动切换到 Build 模式") || !strings.Contains(res.content, PlanApproveLabel) {
		t.Fatalf("result = %q", res.content)
	}
	if !strings.HasPrefix(gotReq.Question, PlanReviewPrefix) || !strings.Contains(gotReq.Question, "迁移到新 API") {
		t.Fatalf("review question = %q", gotReq.Question)
	}
	if !gotReq.AllowFreeText || len(gotReq.Options) != 2 || gotReq.Options[1].Label != PlanReviseLabel {
		t.Fatalf("review request = %+v", gotReq)
	}

	path := SessionPlanPath(cfg.DataDir, "sess-test")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read plan file: %v", err)
	}
	for _, want := range []string{"迁移到新 API", "1. 修改 a.go", "审批结果：已批准", "计划文件：" + path} {
		if !strings.Contains(string(raw), want) && !strings.Contains(gotReq.Question, want) {
			t.Fatalf("missing %q in plan file or question:\nfile=%s\nquestion=%s", want, raw, gotReq.Question)
		}
	}
}

func TestExitPlanModeToolRejectsAndStaysInPlan(t *testing.T) {
	cfg := newPlanTestConfig(t)
	guard := newPlanTestGuard(cfg, func(_ context.Context, _ AskUserRequest) (AskUserResponse, error) {
		return AskUserResponse{Answer: PlanReviseLabel, SelectedIndex: 1}, nil
	})

	res := runTool(t, newExitPlanModeTool(cfg, guard), map[string]any{"summary": "方案 A"})
	if res.isError {
		t.Fatalf("unexpected error: %s", res.content)
	}
	if cfg.Mode != config.ModePlan {
		t.Fatalf("rejected plan must stay in Plan, got %q", cfg.Mode)
	}
	if !strings.Contains(res.content, "用户未批准") || !strings.Contains(res.content, PlanReviseLabel) {
		t.Fatalf("result = %q", res.content)
	}
	raw, err := os.ReadFile(SessionPlanPath(cfg.DataDir, "sess-test"))
	if err != nil {
		t.Fatalf("plan should persist before approval: %v", err)
	}
	if !strings.Contains(string(raw), "审批结果：未批准") {
		t.Fatalf("rejection not recorded:\n%s", raw)
	}
}

func TestExitPlanModeToolFreeTextFeedbackStaysInPlan(t *testing.T) {
	cfg := newPlanTestConfig(t)
	guard := newPlanTestGuard(cfg, func(_ context.Context, _ AskUserRequest) (AskUserResponse, error) {
		return AskUserResponse{Answer: "先补测试再改实现", SelectedIndex: -1, FreeText: true}, nil
	})

	res := runTool(t, newExitPlanModeTool(cfg, guard), map[string]any{"summary": "方案 A"})
	if res.isError {
		t.Fatalf("unexpected error: %s", res.content)
	}
	if cfg.Mode != config.ModePlan {
		t.Fatalf("free-text feedback must stay in Plan, got %q", cfg.Mode)
	}
	if !strings.Contains(res.content, "先补测试再改实现") {
		t.Fatalf("feedback not surfaced: %q", res.content)
	}
}

func TestExitPlanModeToolOptionsAreSelectable(t *testing.T) {
	cfg := newPlanTestConfig(t)
	var gotReq AskUserRequest
	guard := newPlanTestGuard(cfg, func(_ context.Context, req AskUserRequest) (AskUserResponse, error) {
		gotReq = req
		return AskUserResponse{Answer: "方案 B", SelectedIndex: 1}, nil
	})

	res := runTool(t, newExitPlanModeTool(cfg, guard), map[string]any{
		"summary": "两条路线",
		"options": []any{
			map[string]any{"label": "方案 A", "description": "快"},
			map[string]any{"label": "方案 B", "description": "稳"},
		},
	})
	if res.isError {
		t.Fatalf("unexpected error: %s", res.content)
	}
	if len(gotReq.Options) != 3 {
		t.Fatalf("expected 2 options plus revise, got %+v", gotReq.Options)
	}
	if gotReq.Options[2].Label != PlanReviseLabel {
		t.Fatalf("last option must be revise: %+v", gotReq.Options)
	}
	if cfg.Mode != config.ModeBuild || !strings.Contains(res.content, "方案 B") {
		t.Fatalf("mode=%q result=%q", cfg.Mode, res.content)
	}
}

func TestExitPlanModeToolRejectsTooManyOptions(t *testing.T) {
	cfg := newPlanTestConfig(t)
	opts := make([]any, 0, maxPlanOptions+1)
	for i := 0; i <= maxPlanOptions; i++ {
		opts = append(opts, map[string]any{"label": string(rune('A' + i))})
	}
	guard := newPlanTestGuard(cfg, nil)
	res := runTool(t, newExitPlanModeTool(cfg, guard), map[string]any{"summary": "too many", "options": opts})
	if !res.isError || !strings.Contains(res.content, "最多") {
		t.Fatalf("expected option cap error, got %+v", res)
	}
}

func TestExitPlanModeToolFailsClearlyWithoutChannel(t *testing.T) {
	cfg := newPlanTestConfig(t)
	guard := newPlanTestGuard(cfg, nil)

	res := runTool(t, newExitPlanModeTool(cfg, guard), map[string]any{"summary": "方案 A"})
	if !res.isError || !strings.Contains(res.content, "交互式审批通道") {
		t.Fatalf("expected explicit non-interactive failure, got %+v", res)
	}
	if cfg.Mode != config.ModePlan {
		t.Fatalf("mode must stay Plan, got %q", cfg.Mode)
	}
	if _, err := os.Stat(SessionPlanPath(cfg.DataDir, "sess-test")); err != nil {
		t.Fatalf("plan should still be persisted before asking: %v", err)
	}
}

func TestExitPlanModeToolRequiresPlanMode(t *testing.T) {
	cfg := newPlanTestConfig(t)
	cfg.Mode = config.ModeBuild
	guard := newPlanTestGuard(cfg, func(_ context.Context, _ AskUserRequest) (AskUserResponse, error) {
		t.Fatal("must not ask outside Plan mode")
		return AskUserResponse{}, nil
	})
	res := runTool(t, newExitPlanModeTool(cfg, guard), map[string]any{"summary": "方案 A"})
	if !res.isError || !strings.Contains(res.content, "只能在 Plan") {
		t.Fatalf("expected mode error, got %+v", res)
	}
}
