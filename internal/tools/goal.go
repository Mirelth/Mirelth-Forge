package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// newGoalTool exposes session-goal management plus an independent completion
// evaluator, so the agent can ask "is this actually done?" instead of stopping
// at "I think I am done".
func newGoalTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "goal",
		desc:     "管理当前会话目标并做独立达成判定。action=set 设置目标，get 查看，check 让独立评估器判断目标是否真正完成，clear 清除。目标未达成时评估器会给出还缺什么。",
		readOnly: true,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"action":{"type":"string","enum":["set","get","check","clear"],"description":"set|get|check|clear"},
				"text":{"type":"string","description":"action=set 时的目标描述"}
			},
			"required":["action"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			action, _ := strArg(args, "action")
			switch strings.ToLower(strings.TrimSpace(action)) {
			case "set":
				text, _ := strArg(args, "text")
				if strings.TrimSpace(text) == "" {
					return synth.NewToolErrorResult("action=set 需要 text 参数"), nil
				}
				guard.SetGoal(text)
				return synth.NewToolResult("✓ 已设置会话目标：" + strings.TrimSpace(text)), nil
			case "get", "":
				goal := guard.Goal()
				if goal == "" {
					return synth.NewToolResult("(当前未设置会话目标)"), nil
				}
				return synth.NewToolResult(goal), nil
			case "clear":
				guard.SetGoal("")
				return synth.NewToolResult("已清除会话目标"), nil
			case "check":
				goal := guard.Goal()
				if goal == "" {
					return synth.NewToolErrorResult("当前未设置目标；先调用 goal(action=\"set\", text=...)"), nil
				}
				if guard.JudgeGoal == nil {
					return synth.NewToolErrorResult("当前运行环境不支持目标评估"), nil
				}
				done, reason, err := guard.JudgeGoal(ctx, goal)
				if err != nil {
					return synth.NewToolErrorResult("目标评估失败：" + err.Error()), nil
				}
				if done {
					return synth.NewToolResult(fmt.Sprintf("目标已达成：%s", reason)), nil
				}
				return synth.NewToolResult(fmt.Sprintf("目标尚未达成：%s\n请继续完成剩余工作，然后再调用 goal(action=\"check\")。", reason)), nil
			default:
				return synth.NewToolErrorResult("未知 action：" + action), nil
			}
		},
	}
}
