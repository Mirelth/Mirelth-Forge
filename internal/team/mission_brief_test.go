package team

import (
	"strings"
	"testing"
)

func TestM41BriefParseMarkdownAndJSON(t *testing.T) {
	md := `## 目标
修复跨包重命名后测试失败

## 完成线
- go test ./... 全部通过
- 不再引用 LegacyFetch

## 必须提交的证据
- go test ./... 输出
- git diff --stat

## 已知线索
- internal/store/fetch.go 定义了 LegacyFetch

## 非目标
- 不重构 API 层

## 硬约束
- 不允许修改测试文件
`
	b, err := ParseMissionBrief(md)
	if err != nil {
		t.Fatalf("parse markdown: %v", err)
	}
	if b.Goal != "修复跨包重命名后测试失败" || len(b.CompletionCriteria) != 2 || len(b.RequiredEvidence) != 2 || len(b.KnownClues) != 1 || len(b.NonGoals) != 1 || len(b.HardConstraints) != 1 {
		t.Fatalf("unexpected brief: %+v", b)
	}
	rendered := b.RenderMarkdown()
	for _, want := range []string{"## Goal", "## Completion Criteria", "## Required Evidence", "go test ./...", "不允许修改测试文件"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered brief missing %q:\n%s", want, rendered)
		}
	}
	if _, err := ParseMissionBrief(rendered); err != nil {
		t.Fatalf("rendered brief must round-trip: %v", err)
	}

	jsonBrief := `{"goal":"Ship v1.4","completionCriteria":["go test ./..."],"requiredEvidence":["test log"],"hardConstraints":["no force push"]}`
	jb, err := ParseMissionBrief(jsonBrief)
	if err != nil || jb.Goal != "Ship v1.4" || len(jb.HardConstraints) != 1 {
		t.Fatalf("parse json: %+v err=%v", jb, err)
	}

	if _, err := ParseMissionBrief("## Goal\nonly a goal\n"); err == nil {
		t.Fatal("brief without completion criteria/evidence must fail validation")
	}
}

func TestM41BriefPersistedOnMissionRecord(t *testing.T) {
	store := NewMissionStore(t.TempDir())
	brief := &MissionBrief{
		Goal:               "Fix flaky test",
		CompletionCriteria: []string{"go test -race ./... passes"},
		RequiredEvidence:   []string{"race log"},
	}
	rec := &MissionRecord{
		ID: "mission-brief-1", Worker: "coder", Role: "coder",
		Branch: "wt/x", WorktreePath: "/tmp/wt", Status: MissionRunning,
		Brief: brief,
	}
	if err := store.Save(rec); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded, err := store.Load("mission-brief-1")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loaded.Brief == nil || loaded.Brief.Goal != "Fix flaky test" || len(loaded.Brief.CompletionCriteria) != 1 {
		t.Fatalf("brief not persisted: %+v", loaded.Brief)
	}
}
