package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func runTool(t *testing.T, tool *simpleTool, args map[string]any) *synthResult {
	t.Helper()
	res, err := tool.fn(context.Background(), args)
	if err != nil {
		t.Fatalf("tool %s: %v", tool.name, err)
	}
	if res == nil {
		t.Fatalf("tool %s returned nil result", tool.name)
	}
	return &synthResult{content: res.Content, isError: res.IsError}
}

type synthResult struct {
	content string
	isError bool
}

func TestParseGoalBudget(t *testing.T) {
	cases := []struct {
		goal string
		want GoalBudget
	}{
		{"30 分钟内完成迁移", GoalBudget{MaxMinutes: 30}},
		{"最多 30 分钟完成迁移", GoalBudget{MaxMinutes: 30}},
		{"预算 5 分钟", GoalBudget{MaxMinutes: 5}},
		{"把超时从 30 分钟改成 5 分钟", GoalBudget{}},
		{"总超时设为 30 分钟", GoalBudget{}},
		{"最多 10 轮，最多 20 次工具调用", GoalBudget{MaxRounds: 10, MaxToolCalls: 20}},
		{"最多 10 轮/20 次工具调用", GoalBudget{MaxRounds: 10, MaxToolCalls: 20}},
		{"预算 8 次工具调用", GoalBudget{MaxToolCalls: 8}},
		{"第 20 次工具调用失败要重试", GoalBudget{}},
		{"3 轮内完成修复", GoalBudget{MaxRounds: 3}},
		{"先复现 3 轮迭代再修", GoalBudget{}},
		{"超过 20 次工具调用也不降级", GoalBudget{}},
		{"within 15 minutes, max 4 rounds, up to 12 tool calls", GoalBudget{MaxMinutes: 15, MaxRounds: 4, MaxToolCalls: 12}},
		{"修复登录 bug，补测试", GoalBudget{}},
		{"goal: feel free to refactor", GoalBudget{}},
		{"不要超过 3 轮：先复现再修", GoalBudget{MaxRounds: 3}},
	}
	for _, tc := range cases {
		if got := ParseGoalBudget(tc.goal); got != tc.want {
			t.Errorf("ParseGoalBudget(%q) = %+v, want %+v", tc.goal, got, tc.want)
		}
	}
}

func TestGoalToolBudgetAndBlockedState(t *testing.T) {
	guard := &Guard{}
	tool := newGoalTool(guard)

	res := runTool(t, tool, map[string]any{"action": "set", "text": "最多 3 轮完成文档，30 分钟内"})
	if res.isError || !strings.Contains(res.content, "3 轮") || !strings.Contains(res.content, "30 分钟") {
		t.Fatalf("set result: %+v", res)
	}
	res = runTool(t, tool, map[string]any{"action": "get"})
	if !strings.Contains(res.content, "预算上限") || !strings.Contains(res.content, "3 轮") {
		t.Fatalf("get should show budget: %q", res.content)
	}

	guard.SetGoalBlocked("同一 blocker 重复 3 轮：tests fail")
	res = runTool(t, tool, map[string]any{"action": "get"})
	if !strings.Contains(res.content, "blocked") || !strings.Contains(res.content, "tests fail") {
		t.Fatalf("get should show blocked reason: %q", res.content)
	}
	called := false
	guard.JudgeGoal = func(context.Context, string) (bool, string, error) {
		called = true
		return false, "should not run", nil
	}
	res = runTool(t, tool, map[string]any{"action": "check"})
	if called {
		t.Fatal("check must not re-run the evaluator while blocked")
	}
	if !strings.Contains(res.content, "blocked") {
		t.Fatalf("check should report blocked state: %q", res.content)
	}

	res = runTool(t, tool, map[string]any{"action": "clear"})
	if res.isError {
		t.Fatalf("clear: %+v", res)
	}
	if blocked, _ := guard.GoalBlocked(); blocked {
		t.Fatal("clear must reset the blocked state")
	}
}

func TestGoalToolCheckUsesEvaluator(t *testing.T) {
	guard := &Guard{}
	guard.SetGoal("write report")
	guard.JudgeGoal = func(_ context.Context, goal string) (bool, string, error) {
		if goal != "write report" {
			t.Fatalf("goal = %q", goal)
		}
		return false, "report.md missing", nil
	}
	res := runTool(t, newGoalTool(guard), map[string]any{"action": "check"})
	if res.isError || !strings.Contains(res.content, "report.md missing") {
		t.Fatalf("check result: %+v", res)
	}
}

func TestGoalToolJSONCompatibility(t *testing.T) {
	// The public JSON schema must keep the same action enum and text parameter.
	raw := string(newGoalTool(&Guard{}).Parameters())
	var schema struct {
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
		Required []string `json:"required"`
	}
	if err := json.Unmarshal([]byte(raw), &schema); err != nil {
		t.Fatalf("schema JSON: %v", err)
	}
	got := strings.Join(schema.Properties["action"].Enum, ",")
	if got != "set,get,check,clear" {
		t.Fatalf("action enum = %q", got)
	}
	if _, ok := schema.Properties["text"]; !ok {
		t.Fatal("text parameter missing")
	}
	if len(schema.Required) != 1 || schema.Required[0] != "action" {
		t.Fatalf("required = %v", schema.Required)
	}
}
