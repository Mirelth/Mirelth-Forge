package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// ProgressNoteToolName is the unified workspace progress ledger tool (S1-2).
const ProgressNoteToolName = "progress_note"

// init exposes progress_note inside run_code (PTC) once the S3-4 bridge hook
// is compiled in, keeping the same Guard pipeline as direct tool calls.
func init() {
	registerPTCBridgeTool(ProgressNoteToolName, newProgressNoteTool)
}

const (
	ProgressActionRead       = "read"
	ProgressActionUpdate     = "update"
	ProgressActionCheckpoint = "checkpoint"
	ProgressActionArchive    = "archive"
)

// ProgressNoteReadOnly reports whether a progress_note call is read-only.
// action=read (and an omitted action) stay read-only so Plan/Ask modes allow
// inspecting the ledger; update/checkpoint/archive are write-gated.
func ProgressNoteReadOnly(args map[string]any) bool {
	action, _ := strArg(args, "action")
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "", ProgressActionRead:
		return true
	default:
		return false
	}
}

// ProgressWriteOptions maps config.workspaceProgressMirror onto
// session.ProgressOptions. The mirror is only written when the workspace is
// trusted (project instructions and project permissions gates both pass).
func ProgressWriteOptions(cfg *config.Config) session.ProgressOptions {
	if cfg == nil || !cfg.WorkspaceProgressMirror || cfg.Cwd == "" {
		return session.ProgressOptions{}
	}
	trusted := security.ProjectInstructionsTrusted(*cfg) && security.ProjectPermissionsTrusted(*cfg)
	if !trusted {
		return session.ProgressOptions{}
	}
	return session.ProgressOptions{Mirror: true, WorkspaceTrusted: true}
}

// SyncGoalProgress mirrors a goal set/clear into the workspace progress ledger
// Active Goal section when automatic progress tracking is enabled.
func SyncGoalProgress(cfg *config.Config, goal string, clear bool) {
	if cfg == nil || cfg.DataDir == "" || cfg.Cwd == "" {
		return
	}
	if !session.ProgressAutoEnabled(cfg.Interactive) {
		return
	}
	goal = strings.TrimSpace(goal)
	if clear {
		if !session.ProgressExists(cfg.DataDir, cfg.Cwd) {
			return
		}
	}
	patch := session.ProgressPatch{ActiveGoal: &goal}
	_, _ = session.UpdateProgress(cfg.DataDir, cfg.Cwd, patch, ProgressWriteOptions(cfg))
}

func syncTodoProgress(guard *Guard) {
	if guard == nil || guard.Cfg == nil || guard.Todos == nil {
		return
	}
	cfg := guard.Cfg
	if cfg.DataDir == "" || cfg.Cwd == "" || !session.ProgressAutoEnabled(cfg.Interactive) {
		return
	}
	items := guard.Todos.List()
	if !session.ProgressExists(cfg.DataDir, cfg.Cwd) && len(items) < 3 {
		return
	}
	checklist := make([]session.ProgressChecklistItem, 0, len(items))
	for _, it := range items {
		state := session.ProgressStateTodo
		switch it.Status {
		case "done":
			state = session.ProgressStateDone
		case "in_progress":
			state = session.ProgressStateDoing
		}
		content := strings.TrimSpace(it.Content)
		if content == "" {
			continue
		}
		checklist = append(checklist, session.ProgressChecklistItem{
			State: state,
			ID:    strings.TrimSpace(it.ID),
			Text:  content,
		})
	}
	_, _ = session.UpdateProgress(cfg.DataDir, cfg.Cwd, session.ProgressPatch{Checklist: checklist}, ProgressWriteOptions(cfg))
}

func progressNoteToolConfig(cfg *config.Config, guard *Guard) *config.Config {
	if cfg != nil {
		return cfg
	}
	if guard != nil {
		return guard.Cfg
	}
	return nil
}

func newProgressNoteTool(cfg *config.Config, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     ProgressNoteToolName,
		desc:     "Read or update the workspace progress ledger (progress, ledger, resume, checkpoint, notes, 进度, 笔记, 续接, 检查点, 待办). Actions: read (read-only view), update (goal/checklist/findings/blockers), checkpoint (append a session trail checkpoint with optional section updates), archive (atomically archive and remove the active ledger).",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"action":{"type":"string","enum":["read","update","checkpoint","archive"],"description":"read 只读查看 | update 更新账本段 | checkpoint 追加检查点 | archive 归档并移除活跃账本"},
				"goal":{"type":"string","description":"更新 Active Goal（也可写 active_goal）"},
				"checklist":{"type":"array","description":"替换 Progress & Checklist；元素可为字符串或 {id,text,status} 对象","items":{"oneOf":[{"type":"string"},{"type":"object","properties":{"id":{"type":"string"},"text":{"type":"string"},"status":{"type":"string","enum":["todo","doing","done","pending","in_progress"]}},"required":["text"]}]}},
				"findings":{"type":"array","items":{"type":"string"},"description":"替换 Key Findings & Decisions"},
				"add_findings":{"type":"array","items":{"type":"string"},"description":"追加 Key Findings & Decisions"},
				"blockers":{"type":"array","items":{"type":"string"},"description":"替换 Blockers & Next Action"},
				"add_blockers":{"type":"array","items":{"type":"string"},"description":"追加 Blockers & Next Action"},
				"summary":{"type":"string","description":"checkpoint/update 的 Session Trail 摘要（也可写 trail/note）"},
				"status":{"type":"string","description":"账本状态（默认 active）"},
				"slug":{"type":"string","description":"账本 slug（归档文件名）"},
				"session":{"type":"string","description":"可选会话 ID，默认当前会话"}
			},
			"required":["action"]
		}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			actionRaw, _ := strArg(args, "action")
			action := strings.ToLower(strings.TrimSpace(actionRaw))
			if action == "" {
				action = ProgressActionRead
			}
			cfg := progressNoteToolConfig(cfg, guard)
			if cfg == nil || cfg.DataDir == "" || cfg.Cwd == "" {
				return synth.NewToolErrorResult("未设置数据目录或工作目录，无法访问工作区进度账本"), nil
			}
			dataDir, cwd := cfg.DataDir, cfg.Cwd
			opts := ProgressWriteOptions(cfg)
			if action != ProgressActionRead && !session.ProgressAutoEnabled(cfg.Interactive) {
				return synth.NewToolErrorResult("当前为无状态/非交互模式（headless/eval/Harbor），已禁用工作区进度账本写入；设置 FORGE_PROGRESS_LEDGER=1 可显式开启"), nil
			}

			switch action {
			case ProgressActionRead:
				active, mirror := session.ProgressPaths(dataDir, cwd)
				raw, err := os.ReadFile(active)
				if err != nil {
					if os.IsNotExist(err) {
						return synth.NewToolResult(fmt.Sprintf("当前没有活跃工作区进度账本（路径：%s）", active)), nil
					}
					return synth.NewToolErrorResult("读取工作区进度账本失败：" + err.Error()), nil
				}
				text := string(raw)
				if redacted, _ := security.RedactSecrets(text); redacted != "" {
					text = redacted
				}
				var sb strings.Builder
				fmt.Fprintf(&sb, "Path: %s\n", active)
				if mirror != "" {
					if info, merr := os.Stat(mirror); merr == nil && info.Mode().IsRegular() {
						fmt.Fprintf(&sb, "Mirror: %s\n", mirror)
					}
				}
				sb.WriteString(strings.TrimRight(text, "\n"))
				return synth.NewToolResult(sb.String()), nil

			case ProgressActionUpdate:
				patch, err := buildProgressPatch(args)
				if err != nil {
					return synth.NewToolErrorResult(err.Error()), nil
				}
				if patch.Trail == "" {
					patch.Session = ""
				} else if strings.TrimSpace(patch.Session) == "" {
					patch.Session = progressNoteSessionID(guard)
				}
				ledger, err := session.UpdateProgress(dataDir, cwd, patch, opts)
				if err != nil {
					return synth.NewToolErrorResult("更新工作区进度账本失败：" + err.Error()), nil
				}
				return synth.NewToolResult(progressNoteWriteResult("更新", ledger, dataDir, cwd, opts)), nil

			case ProgressActionCheckpoint:
				patch, err := buildProgressPatch(args)
				if err != nil {
					return synth.NewToolErrorResult(err.Error()), nil
				}
				if patch.Trail == "" && patch.ActiveGoal == nil && patch.Checklist == nil && patch.Findings == nil && len(patch.AddFindings) == 0 && patch.Blockers == nil && len(patch.AddBlockers) == 0 && patch.Status == "" && patch.Slug == "" {
					return synth.NewToolErrorResult("checkpoint 需要 summary 或至少一个更新字段"), nil
				}
				if patch.Trail == "" {
					patch.Session = ""
				} else if strings.TrimSpace(patch.Session) == "" {
					patch.Session = progressNoteSessionID(guard)
				}
				cp := session.ProgressCheckpoint{
					Session:     patch.Session,
					Summary:     patch.Trail,
					ActiveGoal:  patch.ActiveGoal,
					Checklist:   patch.Checklist,
					Findings:    patch.Findings,
					Blockers:    patch.Blockers,
					AddFindings: patch.AddFindings,
					AddBlockers: patch.AddBlockers,
					Status:      patch.Status,
					Slug:        patch.Slug,
				}
				ledger, err := session.CheckpointProgress(dataDir, cwd, cp, opts)
				if err != nil {
					return synth.NewToolErrorResult("写入工作区进度检查点失败：" + err.Error()), nil
				}
				return synth.NewToolResult(progressNoteWriteResult("写入检查点", ledger, dataDir, cwd, opts)), nil

			case ProgressActionArchive:
				archivePath, err := session.ArchiveProgress(dataDir, cwd, opts)
				if err != nil {
					if errors.Is(err, session.ErrProgressNotFound) {
						return synth.NewToolErrorResult("当前没有活跃工作区进度账本可归档"), nil
					}
					return synth.NewToolErrorResult("归档工作区进度账本失败：" + err.Error()), nil
				}
				return synth.NewToolResult(fmt.Sprintf("✓ 已归档进度账本并移除活跃文件：%s", archivePath)), nil

			default:
				return synth.NewToolErrorResult("未知 action：" + action + "（支持 read/update/checkpoint/archive）"), nil
			}
		},
	}
}

func progressNoteSessionID(guard *Guard) string {
	if guard != nil && guard.SessionMeta != nil {
		if sid, _ := guard.SessionMeta(); strings.TrimSpace(sid) != "" {
			return strings.TrimSpace(sid)
		}
	}
	return "progress_note"
}

func progressNoteWriteResult(verb string, ledger *session.ProgressLedger, dataDir, cwd string, opts session.ProgressOptions) string {
	active, mirror := session.ProgressPaths(dataDir, cwd)
	rendered := session.RenderProgress(ledger)
	if redacted, _ := security.RedactSecrets(rendered); redacted != "" {
		rendered = redacted
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "✓ 已%s工作区进度账本：%s\n", verb, active)
	if opts.Mirror && mirror != "" {
		fmt.Fprintf(&sb, "Mirror: %s\n", mirror)
	}
	sb.WriteString(strings.TrimRight(rendered, "\n"))
	return sb.String()
}

func buildProgressPatch(args map[string]any) (session.ProgressPatch, error) {
	var patch session.ProgressPatch
	changed := false
	if goal, ok := progressFirstStringArg(args, "goal", "active_goal", "activeGoal"); ok {
		goal = strings.TrimSpace(goal)
		patch.ActiveGoal = &goal
		changed = true
	}
	if raw, ok := args["checklist"]; ok {
		items, err := parseProgressChecklistArg(raw)
		if err != nil {
			return patch, err
		}
		patch.Checklist = items
		changed = true
	}
	replaced := false
	for _, key := range []string{"findings", "key_findings", "keyFindings"} {
		if raw, ok := args[key]; ok {
			if replaced {
				continue
			}
			lines, err := parseProgressStringListArg(raw, key)
			if err != nil {
				return patch, err
			}
			patch.Findings = lines
			changed = true
			replaced = true
		}
	}
	for _, key := range []string{"add_findings", "addFindings"} {
		if raw, ok := args[key]; ok {
			lines, err := parseProgressStringListArg(raw, key)
			if err != nil {
				return patch, err
			}
			if len(lines) > 0 {
				patch.AddFindings = append(patch.AddFindings, lines...)
				changed = true
			}
		}
	}
	replaced = false
	for _, key := range []string{"blockers", "next_action", "nextAction"} {
		if raw, ok := args[key]; ok {
			if replaced {
				continue
			}
			lines, err := parseProgressStringListArg(raw, key)
			if err != nil {
				return patch, err
			}
			patch.Blockers = lines
			changed = true
			replaced = true
		}
	}
	for _, key := range []string{"add_blockers", "addBlockers"} {
		if raw, ok := args[key]; ok {
			lines, err := parseProgressStringListArg(raw, key)
			if err != nil {
				return patch, err
			}
			if len(lines) > 0 {
				patch.AddBlockers = append(patch.AddBlockers, lines...)
				changed = true
			}
		}
	}
	if status, ok := progressFirstStringArg(args, "status"); ok && strings.TrimSpace(status) != "" {
		patch.Status = strings.TrimSpace(status)
		changed = true
	}
	if slug, ok := progressFirstStringArg(args, "slug"); ok && strings.TrimSpace(slug) != "" {
		patch.Slug = strings.TrimSpace(slug)
		changed = true
	}
	if trail, ok := progressFirstStringArg(args, "summary", "trail", "note"); ok && strings.TrimSpace(trail) != "" {
		patch.Trail = strings.TrimSpace(trail)
		changed = true
	}
	if sid, ok := progressFirstStringArg(args, "session", "session_id", "sessionId"); ok {
		patch.Session = strings.TrimSpace(sid)
	}
	if !changed {
		return patch, fmt.Errorf("update 需要至少一个更新字段（goal/checklist/findings/add_findings/blockers/add_blockers/summary/status/slug）")
	}
	return patch, nil
}

func progressFirstStringArg(args map[string]any, keys ...string) (string, bool) {
	for _, key := range keys {
		if v, ok := args[key]; ok {
			if s, ok := v.(string); ok {
				return s, true
			}
		}
	}
	return "", false
}

func parseProgressStringListArg(raw any, key string) ([]string, error) {
	switch v := raw.(type) {
	case nil:
		return []string{}, nil
	case string:
		return []string{v}, nil
	case []string:
		out := append([]string(nil), v...)
		if out == nil {
			out = []string{}
		}
		return out, nil
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%s 数组元素必须是字符串", key)
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%s 必须是字符串数组", key)
	}
}

func parseProgressChecklistArg(raw any) ([]session.ProgressChecklistItem, error) {
	parseItem := func(text, id, status string) session.ProgressChecklistItem {
		state := session.ProgressStateTodo
		switch strings.ToLower(strings.TrimSpace(status)) {
		case "done", "completed", "complete", "x":
			state = session.ProgressStateDone
		case "doing", "in_progress", "in-progress", "active", "~":
			state = session.ProgressStateDoing
		}
		return session.ProgressChecklistItem{
			State: state,
			ID:    strings.TrimSpace(id),
			Text:  strings.TrimSpace(text),
		}
	}
	switch v := raw.(type) {
	case nil:
		return []session.ProgressChecklistItem{}, nil
	case string:
		item := parseItem(v, "", "")
		if item.Text == "" {
			return []session.ProgressChecklistItem{}, nil
		}
		return []session.ProgressChecklistItem{item}, nil
	case []string:
		out := make([]session.ProgressChecklistItem, 0, len(v))
		for _, s := range v {
			if strings.TrimSpace(s) == "" {
				continue
			}
			out = append(out, parseItem(s, "", ""))
		}
		return out, nil
	case []any:
		out := make([]session.ProgressChecklistItem, 0, len(v))
		for _, entry := range v {
			switch item := entry.(type) {
			case string:
				if strings.TrimSpace(item) != "" {
					out = append(out, parseItem(item, "", ""))
				}
			case map[string]any:
				text, _ := strArg(item, "text")
				if strings.TrimSpace(text) == "" {
					text, _ = strArg(item, "content")
				}
				id, _ := strArg(item, "id")
				status, _ := strArg(item, "status")
				if strings.TrimSpace(status) == "" {
					status, _ = strArg(item, "state")
				}
				if strings.TrimSpace(text) == "" {
					continue
				}
				out = append(out, parseItem(text, id, status))
			default:
				return nil, fmt.Errorf("checklist 元素必须是字符串或 {id,text,status} 对象")
			}
		}
		return out, nil
	default:
		return nil, fmt.Errorf("checklist 必须是数组")
	}
}
