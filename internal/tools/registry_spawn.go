package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func spawnAgentIsReadOnly(guard *Guard, args map[string]any) bool {
	if guard == nil || guard.Cfg == nil {
		return false
	}
	cfg := guard.Cfg
	roles := team.LoadRoles(cfg.Cwd, cfg.DataDir)
	roleReadOnly := func(r, resumeID string) bool {
		key := strings.ToLower(strings.TrimSpace(r))
		if key == "" && strings.TrimSpace(resumeID) != "" {
			if guard.TeamBoard != nil {
				if pw, ok := guard.TeamBoard.WorkerByNameOrID(resumeID); ok && pw.Role != "" {
					key = strings.ToLower(strings.TrimSpace(pw.Role))
				}
			}
			if key == "" {
				return false
			}
		}
		if key == "" {
			key = "explorer"
		}
		spec, ok := roles[key]
		if !ok {
			spec = roles["explorer"]
		}
		return spec.ReadOnly
	}
	defaultRole, _ := strArg(args, "role")
	defaultResume, _ := strArg(args, "resume_id")
	hasAny := false
	if single, _ := strArg(args, "task"); strings.TrimSpace(single) != "" {
		hasAny = true
		if !roleReadOnly(defaultRole, defaultResume) {
			return false
		}
	}
	if list, ok := args["tasks"].([]any); ok {
		for _, item := range list {
			switch v := item.(type) {
			case string:
				if strings.TrimSpace(v) != "" {
					hasAny = true
					if !roleReadOnly(defaultRole, "") {
						return false
					}
				}
			case map[string]any:
				if t, _ := v["task"].(string); strings.TrimSpace(t) != "" {
					hasAny = true
					r, _ := v["role"].(string)
					if r == "" {
						r = defaultRole
					}
					resID, _ := v["resume_id"].(string)
					if !roleReadOnly(r, resID) {
						return false
					}
				}
			}
		}
	}
	if !hasAny {
		return roleReadOnly(defaultRole, defaultResume)
	}
	return true
}

func newSpawnAgentTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "spawn_agent",
		desc:     "Dispatch 1–6 specialist subagents concurrently (explorer, architect, coder, reviewer, tester, or custom .forge/agents/*.md roles) with optional per-task model, thinking effort, and worktree isolation.",
		readOnly: true,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"task":{"type":"string","description":"单个子代理任务描述"},
				"role":{"type":"string","description":"子代理角色名（默认 explorer，可选 architect/coder/reviewer/tester 或自定义角色）"},
				"resume_id":{"type":"string","description":"可选：续聊已有子代理的 ID 或名称，自动继承其上下文与改动记录"},
				"provider":{"type":"string","description":"可选：覆盖此子代理的 LLM 服务商"},
				"model":{"type":"string","description":"可选：覆盖此子代理的模型名"},
				"thinking":{"type":"string","description":"可选：思考强度 off/low/medium/high"},
				"worktree":{"type":"boolean","description":"可选：写入型角色是否启用 git worktree 隔离"},
				"tasks":{
					"type":"array",
					"description":"并行子代理任务列表（最多 6 项；每项可为字符串或 {name,role,task,depends_on,max_retries,timeout_seconds,provider,model,base_url,thinking,files_scope,worktree} 对象；带 depends_on 或 max_retries 时自动路由 RunDAG）",
					"items":{"oneOf":[{"type":"string"},{"type":"object"}]}
				}
			}
		}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			if guard == nil || (guard.SubagentDispatch == nil && guard.SubagentRunner == nil) {
				return synth.NewToolErrorResult("当前运行环境未启用子代理调度器"), nil
			}
			defaultRole, _ := strArg(args, "role")
			defaultResume, _ := strArg(args, "resume_id")
			defaultProv, _ := strArg(args, "provider")
			defaultModel, _ := strArg(args, "model")
			defaultThinkStr, _ := strArg(args, "thinking")
			defaultThink, _ := config.ParseThinkingEffort(defaultThinkStr)
			var defaultWT *bool
			if v, ok := args["worktree"].(bool); ok {
				b := v
				defaultWT = &b
			}

			var tasks []team.SubagentTask
			if single, ok := strArg(args, "task"); ok && strings.TrimSpace(single) != "" {
				tasks = append(tasks, team.SubagentTask{
					Role:     defaultRole,
					ResumeID: defaultResume,
					Task:     strings.TrimSpace(single),
					Provider: defaultProv,
					Model:    defaultModel,
					Thinking: defaultThink,
					Worktree: defaultWT,
				})
			}
			if list, ok := args["tasks"].([]any); ok {
				for _, item := range list {
					switch v := item.(type) {
					case string:
						if strings.TrimSpace(v) != "" {
							tasks = append(tasks, team.SubagentTask{
								Role:     defaultRole,
								Task:     strings.TrimSpace(v),
								Provider: defaultProv,
								Model:    defaultModel,
								Thinking: defaultThink,
								Worktree: defaultWT,
							})
						}
					case map[string]any:
						rawObj, _ := json.Marshal(v)
						var st team.SubagentTask
						if err := json.Unmarshal(rawObj, &st); err == nil && strings.TrimSpace(st.Task) != "" {
							if st.Role == "" {
								st.Role = defaultRole
							}
							if st.Provider == "" {
								st.Provider = defaultProv
							}
							if st.Model == "" {
								st.Model = defaultModel
							}
							if st.Thinking == "" {
								st.Thinking = defaultThink
							}
							if st.Worktree == nil {
								st.Worktree = defaultWT
							}
							tasks = append(tasks, st)
						}
					}
				}
			}
			if len(tasks) == 0 {
				return synth.NewToolErrorResult("缺少 task 或 tasks 参数"), nil
			}
			if len(tasks) > 6 {
				tasks = tasks[:6]
			}

			if guard.SubagentDispatch != nil {
				results, err := guard.SubagentDispatch(ctx, tasks)
				if err != nil {
					return synth.NewToolErrorResult("子代理执行失败：" + err.Error()), nil
				}
				var sb strings.Builder
				for i, r := range results {
					if i > 0 {
						sb.WriteString("\n\n---\n\n")
					}
					fmt.Fprintf(&sb, "[%s | role=%s | model=%s]\n", r.Name, r.Role, r.Model)
					if r.Err != nil {
						fmt.Fprintf(&sb, "[error] %v", r.Err)
						continue
					}
					sb.WriteString(strings.TrimSpace(r.Output))
					if len(r.ChangedFiles) > 0 {
						fmt.Fprintf(&sb, "\n\n[worktree 改动文件: %s（可用 /colony apply %s 合回主工作区）]", strings.Join(r.ChangedFiles, ", "), r.Name)
					}
				}
				return synth.NewToolResult(sb.String()), nil
			}

			// Fallback to legacy string-only runner
			prompts := make([]string, len(tasks))
			for i, t := range tasks {
				prompts[i] = t.Task
			}
			results, err := guard.SubagentRunner(ctx, prompts)
			if err != nil {
				return synth.NewToolErrorResult("子代理执行失败：" + err.Error()), nil
			}
			var sb strings.Builder
			for i, res := range results {
				if i > 0 {
					sb.WriteString("\n\n---\n\n")
				}
				fmt.Fprintf(&sb, "[subagent-%d]\n%s", i+1, strings.TrimSpace(res))
			}
			return synth.NewToolResult(sb.String()), nil
		},
	}
}

func newTeamBoardTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "team_board",
		desc:     "Read current colony/team status, isolated worktree diffs, and the shared message board.",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{}}`),
		fn: func(_ context.Context, _ map[string]any) (*synth.ToolResult, error) {
			if guard == nil || guard.TeamBoard == nil {
				return synth.NewToolResult("当前未启用子代理团队看板。"), nil
			}
			return synth.NewToolResult(team.RenderBoard(guard.TeamBoard.Snapshot())), nil
		},
	}
}
