package tui

import (
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

func planReviewRequest() tools.AskUserRequest {
	return tools.AskUserRequest{
		Question: tools.PlanReviewPrefix + "：迁移到新 API\n\n1. 修改 a.go\n2. 运行 go test\n\n是否批准此计划并切换到 Build 模式执行？",
		Options: []tools.AskUserOption{
			{Label: tools.PlanApproveLabel, Description: "开始执行"},
			{Label: tools.PlanReviseLabel, Description: "继续修订"},
		},
		AllowFreeText: true,
	}
}

func TestTUIPlanReviewRendersPlanBody(t *testing.T) {
	m, _ := setupAskUserPrompt(t, planReviewRequest())
	if !m.Picker.PlanReview || m.Picker.Title != "Plan 审阅" {
		t.Fatalf("picker = %+v", m.Picker)
	}
	frame := StripANSI(strings.Join(renderPickerModal(m.Picker, 100), "\n"))
	for _, want := range []string{"迁移到新 API", "1. 修改 a.go", "2. 运行 go test", tools.PlanApproveLabel, tools.PlanReviseLabel} {
		if !strings.Contains(frame, want) {
			t.Fatalf("plan review modal is missing %q:\n%s", want, frame)
		}
	}
}

func TestTUIPlanReviewApprovalNotice(t *testing.T) {
	m, reply := setupAskUserPrompt(t, planReviewRequest())
	pressAskUserKey(t, m, KeyEvent{Kind: KeyEnter})

	got := receiveAskUserReply(t, reply)
	if got.err != nil {
		t.Fatalf("err = %v", got.err)
	}
	if !tools.PlanReviewApproved(planReviewRequest(), got.resp) {
		t.Fatalf("response should approve the plan: %+v", got.resp)
	}
	if len(m.Entries) == 0 || !strings.Contains(m.Entries[len(m.Entries)-1].Body, "Plan 已批准") {
		t.Fatalf("approval notice missing: %+v", m.Entries)
	}
}

func TestTUIPlanReviewReviseNotice(t *testing.T) {
	m, reply := setupAskUserPrompt(t, planReviewRequest())
	pressAskUserKey(t, m, KeyEvent{Kind: KeyDown})
	pressAskUserKey(t, m, KeyEvent{Kind: KeyEnter})

	got := receiveAskUserReply(t, reply)
	if got.err != nil {
		t.Fatalf("err = %v", got.err)
	}
	if tools.PlanReviewApproved(planReviewRequest(), got.resp) {
		t.Fatalf("revise option must not approve the plan: %+v", got.resp)
	}
	if len(m.Entries) == 0 || !strings.Contains(m.Entries[len(m.Entries)-1].Body, "Plan 未批准") {
		t.Fatalf("rejection notice missing: %+v", m.Entries)
	}
}
