package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

const (
	// ExitPlanModeToolName is the approval tool that ends Plan mode.
	ExitPlanModeToolName = "exit_plan_mode"
	// PlanReviewPrefix marks an ask_user request as a Plan approval prompt so
	// frontends can render it as a plan review instead of a plain question.
	PlanReviewPrefix = "Plan 审阅"
	// PlanApproveLabel is the ordinary-approval option shown when the model
	// supplies no alternatives.
	PlanApproveLabel = "批准并执行"
	// PlanReviseLabel is always the last option: selecting it keeps the
	// session in Plan mode.
	PlanReviseLabel = "继续修订"

	maxPlanOptions  = maxAskUserOptions - 1
	planReviewRunes = 3000
)

// PlansDir returns <dataDir>/plans, or "" when no data directory is configured.
func PlansDir(dataDir string) string {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return ""
	}
	return filepath.Join(dataDir, "plans")
}

// SessionPlanPath returns <dataDir>/plans/<session>.md. Unsafe session IDs are
// mapped to "default" so a malformed session ID can never escape the plans dir.
func SessionPlanPath(dataDir, sessionID string) string {
	dir := PlansDir(dataDir)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, safePlanSessionID(sessionID)+".md")
}

func safePlanSessionID(sessionID string) string {
	id := strings.TrimSpace(sessionID)
	if id == "" || id == "." || id == ".." || strings.Contains(id, "..") {
		return "default"
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-', r == '_', r == '.':
		default:
			return "default"
		}
	}
	return id
}

// PlanStore persists the current session plan so it survives context
// compaction, restarts, and Plan-mode re-entry.
type PlanStore struct {
	dataDir   string
	sessionID string
}

// NewPlanStore scopes a plan file to one session.
func NewPlanStore(dataDir, sessionID string) *PlanStore {
	return &PlanStore{dataDir: dataDir, sessionID: sessionID}
}

// Path returns the absolute plan file path, or "" when dataDir is unset.
func (s *PlanStore) Path() string {
	if s == nil {
		return ""
	}
	return SessionPlanPath(s.dataDir, s.sessionID)
}

// Load returns the persisted plan body. A missing file is not an error.
func (s *PlanStore) Load() (string, error) {
	path := s.Path()
	if path == "" {
		return "", nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// Save writes the latest summary/plan atomically. The summary is kept as the
// leading block so a re-entry reminder can show the intent even if the model
// supplied only a plan body.
func (s *PlanStore) Save(summary, plan string) error {
	path := s.Path()
	if path == "" {
		return errors.New("数据目录（dataDir）未配置，无法持久化 Plan 文件")
	}
	summary = strings.TrimSpace(summary)
	plan = strings.TrimSpace(plan)
	body := plan
	if body == "" {
		body = summary
	}
	var content string
	if summary != "" && summary != body && !strings.HasPrefix(body, summary) {
		content = summary + "\n\n" + body
	} else {
		content = body
	}
	if content == "" {
		return errors.New("Plan 内容为空")
	}
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("创建 plans 目录失败：%w", err)
	}
	tmp, err := os.CreateTemp(dir, ".plan-*.tmp")
	if err != nil {
		return fmt.Errorf("创建 Plan 临时文件失败：%w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("写入 Plan 文件失败：%w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("写入 Plan 文件失败：%w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("保存 Plan 文件失败：%w", err)
	}
	return nil
}

// RecordDecision appends the user's approval outcome to the plan file so the
// next turn (or a resumed session) knows what was accepted.
func (s *PlanStore) RecordDecision(approved bool, choice, feedback string) error {
	path := s.Path()
	if path == "" {
		return errors.New("数据目录（dataDir）未配置，无法记录 Plan 审批结果")
	}
	status := "未批准"
	if approved {
		status = "已批准"
	}
	var b strings.Builder
	b.WriteString("\n---\n## 审批结果：")
	b.WriteString(status)
	b.WriteString("\n")
	if choice != "" {
		fmt.Fprintf(&b, "- 选择：%s\n", choice)
	}
	if feedback != "" {
		fmt.Fprintf(&b, "- 反馈：%s\n", feedback)
	}
	fmt.Fprintf(&b, "- 时间：%s\n", time.Now().Format(time.RFC3339))

	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("记录 Plan 审批结果失败：%w", err)
	}
	if _, err := f.WriteString(b.String()); err != nil {
		_ = f.Close()
		return fmt.Errorf("记录 Plan 审批结果失败：%w", err)
	}
	return f.Close()
}

// buildPlanReviewRequest renders the plan review prompt on top of the existing
// ask_user channel. The last option is always PlanReviseLabel.
func buildPlanReviewRequest(summary, plan string, options []AskUserOption, path string) AskUserRequest {
	summary = strings.TrimSpace(summary)
	body := strings.TrimSpace(plan)
	if body == "" {
		body = summary
	}
	shown := body
	if summary != "" && body != "" && !strings.HasPrefix(body, summary) {
		shown = summary + "\n\n" + body
	}
	shown, _ = textutil.TruncateRunes(shown, planReviewRunes)

	var b strings.Builder
	b.WriteString(PlanReviewPrefix)
	b.WriteString("：")
	b.WriteString(summary)
	if strings.TrimSpace(shown) != "" && strings.TrimSpace(shown) != summary {
		b.WriteString("\n\n")
		b.WriteString(strings.TrimSpace(shown))
	}
	if path != "" {
		b.WriteString("\n\n计划文件：")
		b.WriteString(path)
	}

	if len(options) == 0 {
		b.WriteString("\n\n是否批准此计划并切换到 Build 模式执行？")
		options = []AskUserOption{
			{Label: PlanApproveLabel, Description: "切换到 Build 模式并开始按计划执行"},
			{Label: PlanReviseLabel, Description: "留在 Plan 模式继续修订方案"},
		}
	} else {
		b.WriteString("\n\n请选择一个方案；选择任意方案即批准并切换到 Build 模式执行。也可直接输入修订意见。")
		options = append(options, AskUserOption{
			Label:       PlanReviseLabel,
			Description: "留在 Plan 模式继续修订方案",
		})
	}
	return AskUserRequest{
		Question:      b.String(),
		Options:       options,
		AllowFreeText: true,
	}
}

// PlanReviewApproved reports whether the response approved the plan. The last
// option is always the revise option; free text is revision feedback.
func PlanReviewApproved(req AskUserRequest, resp AskUserResponse) bool {
	if resp.FreeText || resp.SelectedIndex < 0 || len(req.Options) == 0 {
		return false
	}
	return resp.SelectedIndex < len(req.Options)-1
}

func planReviewChoice(req AskUserRequest, resp AskUserResponse) string {
	if resp.FreeText {
		return "自由反馈"
	}
	if resp.SelectedIndex >= 0 && resp.SelectedIndex < len(req.Options) {
		return req.Options[resp.SelectedIndex].Label
	}
	if answer := strings.TrimSpace(resp.Answer); answer != "" {
		return answer
	}
	return "未选择"
}

func firstPlanLine(plan string) string {
	for _, line := range strings.Split(plan, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(line, "#>-* "))
		if line == "" {
			continue
		}
		if trimmed, _ := textutil.TruncateRunes(line, 120); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// newExitPlanModeTool exposes the Plan-mode approval gate. It is read-only so
// the Plan write gate lets it execute, persists the plan, asks the user through
// the shared ask_user channel, and switches to Build mode only on approval.
func newExitPlanModeTool(cfg *config.Config, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     ExitPlanModeToolName,
		desc:     "Request user approval in Plan mode: saves the plan to <dataDir>/plans/<session>.md and opens interactive ask_user (with optional options[]). Approval switches to Build mode; rejection/feedback stays in Plan mode. Errors if non-interactive.",
		readOnly: true,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"summary":{"type":"string","description":"方案摘要（1-3 句），展示给用户审阅并写入 Plan 文件首段"},
				"plan":{"type":"string","description":"完整分步计划（Markdown），持久化到 <dataDir>/plans/<session>.md；省略时使用 summary"},
				"options":{
					"type":"array",
					"description":"可选方案列表（最多 7 个）；用户选择任意一项即视为批准该方案，系统会自动追加「继续修订」选项",
					"items":{
						"type":"object",
						"properties":{
							"label":{"type":"string","description":"选项标题"},
							"description":{"type":"string","description":"选项说明或影响"}
						},
						"required":["label"]
					}
				}
			},
			"required":["summary"]
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			liveCfg := cfg
			if guard != nil && guard.Cfg != nil {
				liveCfg = guard.Cfg
			}
			if liveCfg == nil || liveCfg.Mode != config.ModePlan {
				return synth.NewToolErrorResult("exit_plan_mode 只能在 Plan（只读规划）模式下调用；当前已是 Build 模式或模式未配置。"), nil
			}

			summary, _ := strArg(args, "summary")
			plan, _ := strArg(args, "plan")
			summary = strings.TrimSpace(summary)
			plan = strings.TrimSpace(plan)
			if summary == "" {
				summary = firstPlanLine(plan)
			}
			if summary == "" {
				return synth.NewToolErrorResult("exit_plan_mode 需要 summary（方案摘要）或 plan（完整计划）"), nil
			}

			options, err := parseAskUserOptions(args["options"])
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if len(options) > maxPlanOptions {
				return synth.NewToolErrorResult(fmt.Sprintf("exit_plan_mode 的 options 最多 %d 个（需要保留「%s」选项）", maxPlanOptions, PlanReviseLabel)), nil
			}

			sessionID := ""
			if guard != nil && guard.SessionMeta != nil {
				sessionID, _ = guard.SessionMeta()
			}
			store := NewPlanStore(liveCfg.DataDir, sessionID)
			if err := store.Save(summary, plan); err != nil {
				return synth.NewToolErrorResult("exit_plan_mode 无法持久化 Plan 文件：" + err.Error()), nil
			}

			req := buildPlanReviewRequest(summary, plan, options, store.Path())
			resp, err := guard.AskUserQuestion(ctx, req)
			if err != nil {
				if errors.Is(err, ErrAskUserUnavailable) {
					return synth.NewToolErrorResult("exit_plan_mode 失败：当前运行环境没有交互式审批通道（非交互模式，或 RPC 客户端未声明 ask_user 能力），无法请求用户批准。请输出完整计划，并明确说明需要在交互式前端批准后才能执行。Plan 文件：" + store.Path()), nil
				}
				return synth.NewToolErrorResult("exit_plan_mode 未获得用户批准：" + err.Error() + "。仍停留在 Plan 模式。"), nil
			}

			approved := PlanReviewApproved(req, resp)
			choice := planReviewChoice(req, resp)
			feedback := ""
			if resp.FreeText {
				feedback = strings.TrimSpace(resp.Answer)
			}
			_ = store.RecordDecision(approved, choice, feedback)
			if approved {
				liveCfg.Mode = config.ModeBuild
				return synth.NewToolResult(fmt.Sprintf("用户已批准方案「%s」。已自动切换到 Build 模式，可以开始按计划执行。Plan 文件：%s", choice, store.Path())), nil
			}
			reason := choice
			if feedback != "" {
				reason = "修订反馈：" + feedback
			}
			return synth.NewToolResult(fmt.Sprintf("用户未批准计划（%s）。仍停留在 Plan 模式。请根据反馈修订计划，然后再次调用 exit_plan_mode 请求批准。Plan 文件：%s", reason, store.Path())), nil
		},
	}
}
