package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// GoalBudget is the explicit resource budget parsed from the goal text, e.g.
// "30 分钟内完成", "最多 10 轮", "最多 20 次工具调用". Zero values mean unbounded.
type GoalBudget struct {
	MaxMinutes   int
	MaxRounds    int
	MaxToolCalls int
}

// Empty reports whether the goal text declared no explicit limits.
func (b GoalBudget) Empty() bool {
	return b.MaxMinutes == 0 && b.MaxRounds == 0 && b.MaxToolCalls == 0
}

// String renders the parsed budget for prompts and tool output.
func (b GoalBudget) String() string {
	var parts []string
	if b.MaxMinutes > 0 {
		parts = append(parts, fmt.Sprintf("%d 分钟", b.MaxMinutes))
	}
	if b.MaxRounds > 0 {
		parts = append(parts, fmt.Sprintf("%d 轮", b.MaxRounds))
	}
	if b.MaxToolCalls > 0 {
		parts = append(parts, fmt.Sprintf("%d 次工具调用", b.MaxToolCalls))
	}
	if len(parts) == 0 {
		return "未声明"
	}
	return strings.Join(parts, " · ")
}

var (
	goalMinutesRe      = regexp.MustCompile(`(?i)(\d+)\s*(?:分钟|minutes?|mins?)`)
	goalMinutesInnerRe = regexp.MustCompile(`(?i)(\d+)\s*(?:分钟|minutes?|mins?)(?:内|以内)`)
	goalRoundsRe       = regexp.MustCompile(`(?i)(\d+)\s*(?:轮|回合|rounds?|turns?)`)
	goalRoundsInnerRe  = regexp.MustCompile(`(?i)(\d+)\s*(?:轮|回合)(?:内|以内)`)
	goalToolCallRe     = regexp.MustCompile(`(?i)(\d+)\s*(?:次\s*)?(?:工具调用|tool\s*calls?)`)
	goalBudgetHint     = regexp.MustCompile(`(?i)(不要超过|不超过|最多|上限|预算|限制|限时|within|budget|max(?:imum)?|up\s*to|at\s*most).{0,20}$`)
)

// ParseGoalBudget extracts explicit limits from goal text. A number only counts
// as a time/round/tool-call budget when the unit is unambiguous and a budget cue
// ("最多", "预算", "within", ...) or the "N 分钟内 / N 轮内" form is present.
// This keeps phrases such as "把超时从 30 分钟改成 5 分钟" from silently
// imposing a 5-minute budget.
func ParseGoalBudget(goal string) GoalBudget {
	var b GoalBudget
	text := strings.TrimSpace(goal)
	if text == "" {
		return b
	}
	b.MaxMinutes = firstBudgetNumber(goalMinutesRe, text, true)
	if inner := firstBudgetNumber(goalMinutesInnerRe, text, false); inner > 0 && (b.MaxMinutes == 0 || inner < b.MaxMinutes) {
		b.MaxMinutes = inner
	}
	b.MaxRounds = firstBudgetNumber(goalRoundsRe, text, true)
	if inner := firstBudgetNumber(goalRoundsInnerRe, text, false); inner > 0 && (b.MaxRounds == 0 || inner < b.MaxRounds) {
		b.MaxRounds = inner
	}
	b.MaxToolCalls = firstBudgetNumber(goalToolCallRe, text, true)
	return b
}

func firstBudgetNumber(re *regexp.Regexp, text string, requireMarker bool) int {
	best := 0
	for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
		if len(m) < 4 {
			continue
		}
		num, err := strconv.Atoi(text[m[2]:m[3]])
		if err != nil || num <= 0 {
			continue
		}
		if requireMarker {
			prefixStart := m[0] - 16
			if prefixStart < 0 {
				prefixStart = 0
			}
			if !goalBudgetHint.MatchString(text[prefixStart:m[0]]) {
				continue
			}
		}
		if best == 0 || num < best {
			best = num
		}
	}
	return best
}

// newGoalTool exposes session-goal management plus an independent completion
// evaluator, so the agent can ask "is this actually done?" instead of stopping
// at "I think I am done". The evaluator independently audits workspace evidence;
// session-goal budgets and a blocked state are surfaced through get/check.
func newGoalTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "goal",
		desc:     "Manage the session goal and independent completion check: set (supports budgets like turns/calls/time), get, check (evaluates git diff, exit codes, and tests), or clear.",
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
				SyncGoalProgress(guard.Cfg, text, false)
				msg := "✓ 已设置会话目标：" + strings.TrimSpace(text)
				if budget := ParseGoalBudget(text); !budget.Empty() {
					msg += "\n解析到预算上限：" + budget.String()
				}
				return synth.NewToolResult(msg), nil
			case "get", "":
				goal := guard.Goal()
				if goal == "" {
					return synth.NewToolResult("(当前未设置会话目标)"), nil
				}
				var sb strings.Builder
				sb.WriteString(goal)
				if budget := ParseGoalBudget(goal); !budget.Empty() {
					sb.WriteString("\n预算上限：" + budget.String())
				}
				if blocked, reason := guard.GoalBlocked(); blocked {
					sb.WriteString("\n状态：blocked（已停止自动续轮）")
					if reason != "" {
						sb.WriteString(" — " + reason)
					}
				}
				return synth.NewToolResult(sb.String()), nil
			case "clear":
				guard.SetGoal("")
				SyncGoalProgress(guard.Cfg, "", true)
				return synth.NewToolResult("已清除会话目标"), nil
			case "check":
				goal := guard.Goal()
				if goal == "" {
					return synth.NewToolErrorResult("当前未设置目标；先调用 goal(action=\"set\", text=...)"), nil
				}
				if blocked, reason := guard.GoalBlocked(); blocked {
					msg := "目标已标记 blocked："
					if strings.TrimSpace(reason) == "" {
						msg += "(无详细原因)"
					} else {
						msg += reason
					}
					msg += "\n已停止自动续轮。请补充信息后重新调用 goal(action=\"set\", text=...) 设定目标，或由用户明确解除阻塞。"
					return synth.NewToolResult(msg), nil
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
