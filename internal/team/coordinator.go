package team

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// SubagentTask describes a single specialized subagent assignment.
type SubagentTask struct {
	Name       string                `json:"name,omitempty"`
	Role       string                `json:"role,omitempty"`
	Task       string                `json:"task"`
	DependsOn  []string              `json:"depends_on,omitempty"`
	MaxRetries int                   `json:"max_retries,omitempty"`
	ResumeID   string                `json:"resume_id,omitempty"`
	Provider   string                `json:"provider,omitempty"`
	Model      string                `json:"model,omitempty"`
	Thinking   config.ThinkingEffort `json:"thinking,omitempty"`
	FilesScope []string              `json:"files_scope,omitempty"`
	Worktree   *bool                 `json:"worktree,omitempty"`
}

// ToolBuilder creates the guarded toolset for a subagent operating in targetCwd.
type ToolBuilder func(targetCwd string, readOnly bool) []synth.Tool

// Coordinator orchestrates specialized subagents, multi-role agent teams, and
// Synth v8.0 structured debates while publishing live updates to Board.
type Coordinator struct {
	Cfg           config.Config
	Provider      synth.Provider
	Cost          *synth.CostTracker
	Board         *Board
	BuildTools    ToolBuilder
	BaseSysPrompt string

	// AutoGate enables the review + merge gate for writable workers. RunTeam
	// turns it on; direct spawn_agent dispatches keep it off.
	AutoGate bool
	// Gate configures verification commands for the merge gate.
	Gate GateOptions
	// Reviewer overrides the LLM reviewer dispatch (used by tests and embedders).
	// When nil, a read-only reviewer subagent reviews the branch diff.
	Reviewer func(ctx context.Context, prompt string) (string, error)
	// Missions overrides the persistent mission store (defaults to Cfg.DataDir).
	Missions *MissionStore

	mergeMu     sync.Mutex
	missionOnce sync.Once
	// forceReadOnly is set on the short-lived coordinator used for reviewer
	// dispatches so a user role override cannot turn review into a write task.
	forceReadOnly bool
}

// SubagentResult holds the outcome of a single dispatched subagent.
type SubagentResult struct {
	ID           string
	Name         string
	Role         string
	Model        string
	Output       string
	ChangedFiles []string
	PatchText    string
	Branch       string
	WorktreePath string
	MissionID    string
	ReviewStatus string
	ReviewOutput string
	TestOutput   string
	MergeStatus  string
	MergeError   string
	PatchApplied bool
	Err          error

	worktree *WorktreeHandle
}

// DispatchSubagents runs up to 6 specialized subagents with bounded concurrency (max 4),
// isolated git worktrees for writable roles when enabled, and live Board tracking.
func (c *Coordinator) DispatchSubagents(ctx context.Context, goal string, tasks []SubagentTask, reuseBoard bool) ([]SubagentResult, error) {
	if len(tasks) == 0 {
		return nil, nil
	}
	if len(tasks) > 6 {
		tasks = tasks[:6]
	}

	roles := LoadRoles(c.Cfg.Cwd, c.Cfg.DataDir)
	teamID := fmt.Sprintf("team-%d", time.Now().UnixMilli()%1000000)
	if !reuseBoard {
		title := strings.TrimSpace(goal)
		if title == "" {
			title = fmt.Sprintf("并行派发 %d 个子代理", len(tasks))
		}
		c.Board.StartRun(teamID, "subagents", title)
	}

	type prepared struct {
		idx      int
		id       string
		name     string
		spec     RoleSpec
		cfg      config.Config
		provider synth.Provider
		readOnly bool
		useWT    bool
		task     SubagentTask
	}

	preps := make([]prepared, 0, len(tasks))
	for i, t := range tasks {
		roleKey := strings.ToLower(strings.TrimSpace(t.Role))
		var prevWorker *WorkerState
		if strings.TrimSpace(t.ResumeID) != "" && c.Board != nil {
			if pw, ok := c.Board.WorkerByNameOrID(t.ResumeID); ok {
				cp := pw
				prevWorker = &cp
				if roleKey == "" {
					roleKey = pw.Role
				}
			}
		}
		if roleKey == "" {
			roleKey = "explorer"
		}
		if prevWorker != nil {
			var ctxBuf strings.Builder
			fmt.Fprintf(&ctxBuf, "<previous-worker-context id=%q name=%q role=%q>\nOriginal task: %s\n\nPrevious output:\n%s",
				prevWorker.ID, prevWorker.Name, prevWorker.Role, prevWorker.Task, prevWorker.FullOutput)
			if len(prevWorker.ChangedFiles) > 0 {
				fmt.Fprintf(&ctxBuf, "\n\nPreviously changed files: %s", strings.Join(prevWorker.ChangedFiles, ", "))
			}
			ctxBuf.WriteString("\n</previous-worker-context>\n\nFollow-up instruction:\n")
			t.Task = ctxBuf.String() + t.Task
		}
		spec, ok := roles[roleKey]
		if !ok {
			spec = roles["explorer"]
			spec.Name = roleKey
		}
		name := strings.TrimSpace(t.Name)
		if name == "" {
			name = fmt.Sprintf("%s-%d", spec.Name, i+1)
		}
		id := fmt.Sprintf("w-%d-%s", i+1, name)

		// Plan mode always forces subagents to read-only.
		readOnly := spec.ReadOnly || c.Cfg.Mode == config.ModePlan || c.forceReadOnly
		useWT := !readOnly && spec.Worktree
		if t.Worktree != nil {
			useWT = !readOnly && *t.Worktree
		}

		subCfg := c.Cfg
		if readOnly {
			subCfg.Mode = config.ModePlan
		}
		if spec.Provider != "" {
			subCfg.Provider = spec.Provider
		}
		if t.Provider != "" {
			subCfg.Provider = strings.ToLower(strings.TrimSpace(t.Provider))
		}
		if spec.Model != "" {
			subCfg.Model = spec.Model
		}
		if t.Model != "" {
			subCfg.Model = strings.TrimSpace(t.Model)
		}
		if spec.Thinking != "" {
			subCfg.ThinkingEffort = spec.Thinking
		}
		if t.Thinking != "" {
			subCfg.ThinkingEffort = t.Thinking
		}

		prov := c.Provider
		if subCfg.Provider != c.Cfg.Provider || subCfg.Model != c.Cfg.Model {
			if subCfg.Provider != c.Cfg.Provider {
				if pr, ok := config.Presets[subCfg.Provider]; ok {
					subCfg.BaseURL = pr.BaseURL
				}
				subCfg.APIKey = config.ResolveProviderAPIKey(subCfg.DataDir, subCfg.Provider)
			}
			if custom, err := config.BuildProvider(subCfg); err == nil && custom != nil {
				prov = custom
			}
		}

		preps = append(preps, prepared{
			idx:      i,
			id:       id,
			name:     name,
			spec:     spec,
			cfg:      subCfg,
			provider: prov,
			readOnly: readOnly,
			useWT:    useWT,
			task:     t,
		})

		c.Board.AddWorker(WorkerState{
			ID:       id,
			Name:     name,
			Role:     spec.Name,
			Model:    subCfg.Model,
			Thinking: string(subCfg.ThinkingEffort),
			ReadOnly: readOnly,
			Task:     t.Task,
			Status:   StatusQueued,
		})
		c.Board.Post("coordinator", name, "brief", t.Task)
	}

	results := make([]SubagentResult, len(preps))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup

	for _, p := range preps {
		wg.Add(1)
		go func(item prepared) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				c.Board.UpdateWorker(item.id, func(w *WorkerState) {
					w.Status = StatusCancelled
					w.Error = ctx.Err().Error()
				})
				results[item.idx] = SubagentResult{ID: item.id, Name: item.name, Role: item.spec.Name, Model: item.cfg.Model, Err: ctx.Err()}
				return
			}

			start := time.Now()
			targetCwd := c.Cfg.Cwd
			var wt *WorktreeHandle
			if item.useWT {
				h, werr := CreateWorktreeWithOptions(c.Cfg.Cwd, c.Cfg.DataDir, item.id, WorktreeOptions{})
				if werr != nil {
					c.finishWorkerError(item.id, item.name, item.spec.Name, item.cfg.Model, start, fmt.Errorf("创建隔离 worktree 失败：%w", werr), &results[item.idx])
					return
				}
				if h != nil {
					wt = h
					targetCwd = h.Path
				}
			}

			var mission *MissionRecord
			if wt != nil && c.AutoGate {
				mission = c.beginMission(teamID, goal, item.id, item.name, item.spec.Name, wt)
			}

			c.Board.UpdateWorker(item.id, func(w *WorkerState) {
				w.Status = StatusRunning
				w.StartedAt = start
				if wt != nil {
					w.WorktreePath = wt.Path
					w.Branch = wt.Branch
				}
				if mission != nil {
					w.MissionID = mission.ID
					w.MissionState = MissionRunning
				}
			})

			var subTools []synth.Tool
			if c.BuildTools != nil {
				subTools = c.BuildTools(targetCwd, item.readOnly)
			}
			if c.Board != nil {
				subTools = wrapSteeringTools(subTools, c.Board, item.id)
			}
			reg := synth.NewToolRegistry()
			for _, tl := range subTools {
				_ = reg.Register(tl)
			}

			sysPrompt := item.spec.SystemPrompt
			if c.BaseSysPrompt != "" {
				sysPrompt = c.BaseSysPrompt + "\n\n<subagent-role name=\"" + item.spec.Name + "\">\n" + item.spec.SystemPrompt + "\n</subagent-role>"
			}
			if len(item.task.FilesScope) > 0 {
				sysPrompt += "\n\nFocus strictly on files/directories: " + strings.Join(item.task.FilesScope, ", ")
			}

			maxTurns := item.spec.MaxTurns
			if maxTurns <= 0 {
				maxTurns = 14
			}

			runCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
			defer cancel()

			scopedProvider := config.ScopedToolProvider(item.provider, config.ToolDefinitionsFromRegistry(reg.Definitions()))
			agentOpts := []synth.AgentOption{
				synth.WithToolkit(reg),
				synth.WithMaxTurns(maxTurns),
				synth.WithTemperature(item.cfg.Temperature),
				synth.WithContextWindow(synth.NewTokenBudgetStrategy(4)),
			}
			if c.Cost != nil {
				agentOpts = append(agentOpts, synth.WithCostTracker(c.Cost))
			}
			agent, err := synth.NewAgent(
				item.name,
				sysPrompt,
				scopedProvider,
				agentOpts...,
			)
			if err != nil {
				if wt != nil {
					_ = wt.CleanupWorktree(false)
					c.finishMission(mission, MissionFailed, err.Error())
				}
				c.finishWorkerError(item.id, item.name, item.spec.Name, item.cfg.Model, start, err, &results[item.idx])
				return
			}

			var ans strings.Builder
			var runErr error
			for ev, evErr := range agent.EventsSeq(runCtx, synth.Message{Role: "user", Content: item.task.Task}) {
				if evErr != nil {
					runErr = evErr
					break
				}
				switch ev.Type {
				case synth.StreamEventToken:
					ans.WriteString(ev.Content)
				case synth.StreamEventToolCall:
					if detail := strings.TrimSpace(ev.Content); detail != "" {
						live := "⚙ " + summarizeText(detail, 70)
						c.Board.UpdateWorker(item.id, func(w *WorkerState) {
							w.Summary = live
						})
					}
				case synth.StreamEventComplete:
					if ans.Len() == 0 && ev.Content != "" {
						ans.WriteString(ev.Content)
					}
				case synth.StreamEventError:
					runErr = fmt.Errorf("%s", ev.Content)
				}
			}

			var changedFiles []string
			var patchText string
			if wt != nil {
				changedFiles, patchText = wt.CaptureChanges()
			}

			if runErr != nil {
				if wt != nil {
					_ = wt.CleanupWorktree(false)
					c.finishMission(mission, MissionFailed, runErr.Error())
				}
				c.finishWorkerError(item.id, item.name, item.spec.Name, item.cfg.Model, start, runErr, &results[item.idx])
				return
			}

			finalOut := strings.TrimSpace(ans.String())
			summary := summarizeText(finalOut, 110)
			dur := time.Since(start)
			if mission != nil {
				mission.ChangedFiles = changedFiles
				mission.Status = MissionReviewing
				mission.ReviewStatus = ReviewPending
				_ = c.missionStore().Save(mission)
			}
			c.Board.UpdateWorker(item.id, func(w *WorkerState) {
				w.Status = StatusCompleted
				w.FinishedAt = time.Now()
				w.Duration = dur
				w.Summary = summary
				w.FullOutput = finalOut
				w.ChangedFiles = changedFiles
				w.PatchText = patchText
				if mission != nil {
					w.MissionState = mission.Status
					w.ReviewStatus = ReviewPending
				}
			})
			reportMsg := finalOut
			if len(changedFiles) > 0 {
				reportMsg += fmt.Sprintf("\n[改动文件: %s]", strings.Join(changedFiles, ", "))
			}
			if wt != nil {
				reportMsg += fmt.Sprintf("\n[分支: %s · worktree: %s]", wt.Branch, wt.Path)
				if !c.AutoGate {
					// Direct dispatch (spawn_agent) keeps the old behavior: capture
					// the patch, then release the temporary worktree. The named
					// branch survives for inspection/apply.
					_ = wt.CleanupWorktree(false)
					c.Board.UpdateWorker(item.id, func(w *WorkerState) {
						w.WorktreePath = ""
					})
				}
			}
			c.Board.Post(item.name, "coordinator", "report", reportMsg)

			results[item.idx] = SubagentResult{
				ID:           item.id,
				Name:         item.name,
				Role:         item.spec.Name,
				Model:        item.cfg.Model,
				Output:       finalOut,
				ChangedFiles: changedFiles,
				PatchText:    patchText,
				Branch:       branchOf(wt),
				WorktreePath: worktreePathOf(wt),
				MissionID:    missionIDIf(mission),
				ReviewStatus: ReviewPending,
				worktree:     wt,
			}
		}(p)
	}

	wg.Wait()

	if c.AutoGate {
		c.runReviewGate(ctx, teamID, goal, results)
	}

	if !reuseBoard {
		finalStatus := StatusCompleted
		for _, r := range results {
			if r.Err != nil {
				finalStatus = StatusFailed
				break
			}
		}
		c.Board.FinishRun(finalStatus)
	}
	return results, nil
}

func (c *Coordinator) finishWorkerError(id, name, role, model string, start time.Time, err error, dst *SubagentResult) {
	status := StatusFailed
	if err == context.Canceled || err == context.DeadlineExceeded {
		status = StatusCancelled
	}
	dur := time.Since(start)
	c.Board.UpdateWorker(id, func(w *WorkerState) {
		w.Status = status
		w.FinishedAt = time.Now()
		w.Duration = dur
		w.Error = err.Error()
	})
	c.Board.Post(name, "coordinator", "system", "任务失败："+err.Error())
	*dst = SubagentResult{ID: id, Name: name, Role: role, Model: model, Err: err}
}

// RunTeam executes an end-to-end multi-role agent team workflow:
// 1. Coordinator plans parallel role assignments
// 2. Specialized workers execute concurrently (with worktree isolation for writers)
// 3. Each writer's named branch gets a read-only reviewer + merge gate
// 4. Coordinator synthesizes the final deliverable
func (c *Coordinator) RunTeam(ctx context.Context, goal string) (string, error) {
	goal = strings.TrimSpace(goal)
	if goal == "" {
		return "", fmt.Errorf("缺少团队任务目标")
	}
	// RunTeam is the team workflow: writer branches are reviewed and gated.
	c.AutoGate = true
	teamID := fmt.Sprintf("team-%d", time.Now().UnixMilli()%1000000)
	c.Board.StartRun(teamID, "team", goal)
	c.Board.Post("coordinator", "all", "system", "开始规划 Colony 蚁群分工："+goal)

	// Stage 1: Plan tasks (LLM-driven JSON plan with safe deterministic fallback)
	planned := c.planTeamTasks(ctx, goal)

	// Stage 2: Execute workers (use DAG scheduler when depends_on edges exist)
	hasDeps := false
	for _, t := range planned {
		if len(t.DependsOn) > 0 || t.MaxRetries > 0 {
			hasDeps = true
			break
		}
	}
	var workerResults []SubagentResult
	var err error
	if hasDeps {
		workerResults, err = c.RunDAG(ctx, goal, planned, DAGOptions{MaxConcurrency: 4, ReuseBoard: true})
	} else {
		workerResults, err = c.DispatchSubagents(ctx, goal, planned, true)
	}
	if err != nil {
		c.Board.FinishRun(StatusFailed)
		return "", err
	}

	// Stage 3: Cross-review stage if not already reviewed
	hasReviewer := false
	for _, r := range workerResults {
		if r.Role == "reviewer" {
			hasReviewer = true
			break
		}
	}
	var reviewResults []SubagentResult
	if !hasReviewer && ctx.Err() == nil {
		var reviewCtx strings.Builder
		reviewCtx.WriteString("请作为团队 Reviewer 交叉审查以下成员的产出与代码改动，指出遗漏风险或确认可交付：\n\n目标：" + goal + "\n\n")
		for _, r := range workerResults {
			fmt.Fprintf(&reviewCtx, "### %s (%s)\n", r.Name, r.Role)
			if r.Err != nil {
				fmt.Fprintf(&reviewCtx, "[错误] %v\n\n", r.Err)
				continue
			}
			out := r.Output
			if trunc, ok := textutil.TruncateRunes(out, 1400); ok {
				out = trunc + "…"
			}
			reviewCtx.WriteString(out + "\n")
			if len(r.ChangedFiles) > 0 {
				fmt.Fprintf(&reviewCtx, "改动文件：%s\n", strings.Join(r.ChangedFiles, ", "))
			}
			if r.PatchText != "" {
				diffSnippet := r.PatchText
				if trunc, ok := textutil.TruncateRunes(diffSnippet, 1800); ok {
					diffSnippet = trunc + "\n…(diff truncated)"
				}
				reviewCtx.WriteString("```diff\n" + diffSnippet + "\n```\n")
			}
			reviewCtx.WriteString("\n")
		}
		reviewResults, _ = c.DispatchSubagents(ctx, goal, []SubagentTask{{
			Name: "reviewer-final",
			Role: "reviewer",
			Task: reviewCtx.String(),
		}}, true)
	}

	allResults := append(workerResults, reviewResults...)
	finalStatus := StatusCompleted
	for _, r := range allResults {
		if r.Err != nil {
			finalStatus = StatusFailed
			break
		}
	}
	c.Board.FinishRun(finalStatus)

	// Stage 4: Synthesize final structured team report
	var report strings.Builder
	fmt.Fprintf(&report, "## Colony 蚁群交付报告\n\n**目标**：%s\n\n", goal)
	for _, r := range allResults {
		badge := "✓"
		if r.Err != nil {
			badge = "✗"
		}
		fmt.Fprintf(&report, "### %s %s (`%s` · `%s`)\n", badge, r.Name, r.Role, r.Model)
		if r.Err != nil {
			fmt.Fprintf(&report, "- 执行失败：%v\n\n", r.Err)
			continue
		}
		if len(r.ChangedFiles) > 0 {
			fmt.Fprintf(&report, "- 隔离 Worktree 改动文件：`%s`（执行 `/colony apply %s` 可经快照保护后合回主工作区）\n",
				strings.Join(r.ChangedFiles, "`, `"), r.Name)
		}
		report.WriteString(r.Output + "\n\n")
	}
	report.WriteString("> 提示：输入 `/colony board` 可随时回看成员耗时与共享消息板。")
	return strings.TrimSpace(report.String()), nil
}

func (c *Coordinator) planTeamTasks(ctx context.Context, goal string) []SubagentTask {
	// Fast deterministic plan for offline demo provider or cancelled context
	if c.Cfg.Provider != "demo" && c.Cfg.Provider != "mock" && c.Provider != nil {
		roles := ListRoles(c.Cfg.Cwd, c.Cfg.DataDir)
		var roleNames []string
		for _, r := range roles {
			roleNames = append(roleNames, fmt.Sprintf("%s(%s)", r.Name, r.Description))
		}
		planPrompt := fmt.Sprintf(`You are the Coordinator of a Forge subagent team.
Available roles: %s
Current mode: %s
User goal: %s

Decompose the goal into 2 to 4 concrete subagent tasks (use optional "depends_on" when a downstream task needs an upstream task's findings or edits first).
Return ONLY a JSON array of objects with schema:
[{"name":"short-id","role":"explorer|architect|coder|reviewer|tester","task":"clear actionable brief","depends_on":["optional-upstream-name"],"files_scope":["optional/path"]}]
Do not wrap in prose.`, strings.Join(roleNames, "; "), c.Cfg.Mode, goal)

		pCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		resp, err := c.Provider.Complete(pCtx, &synth.CompletionRequest{
			Model: c.Cfg.Model,
			Messages: []synth.ChatMessage{
				{Role: "system", Content: "Return valid JSON array only."},
				{Role: "user", Content: planPrompt},
			},
		})
		if err == nil && resp != nil {
			if parsed := extractPlanJSON(resp.Content); len(parsed) > 0 {
				return parsed
			}
		}
	}

	// Sensible multi-role default plan
	if c.Cfg.Mode == config.ModePlan {
		return []SubagentTask{
			{Name: "explorer-1", Role: "explorer", Task: "调研与以下目标相关的代码结构、关键入口与依赖：" + goal},
			{Name: "architect-1", Role: "architect", Task: "基于代码现状为以下目标设计分步技术方案、边界与风险控制：" + goal},
		}
	}
	return []SubagentTask{
		{Name: "explorer-1", Role: "explorer", Task: "快速定位与以下目标相关的核心文件、符号及测试现状：" + goal},
		{Name: "architect-1", Role: "architect", Task: "分析以下目标的架构边界、接口设计与关键约束：" + goal},
		{Name: "coder-1", Role: "coder", Task: "评估并提出针对以下目标的具体代码实现方案（如需修改请在隔离工作区完成最小改动）：" + goal},
	}
}

func extractPlanJSON(raw string) []SubagentTask {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, '['); idx >= 0 {
		if end := strings.LastIndexByte(s, ']'); end > idx {
			s = s[idx : end+1]
		}
	}
	var tasks []SubagentTask
	if err := json.Unmarshal([]byte(s), &tasks); err != nil {
		return nil
	}
	var valid []SubagentTask
	for _, t := range tasks {
		if strings.TrimSpace(t.Task) != "" {
			valid = append(valid, t)
		}
	}
	if len(valid) > 4 {
		valid = valid[:4]
	}
	return valid
}

// ---- Synth v8.0 Native Multi-Agent Debate (/debate) ----

type llmDebater struct {
	id       string
	name     string
	stance   string
	provider synth.Provider
	model    string
	board    *Board
}

func (d *llmDebater) ID() string   { return d.id }
func (d *llmDebater) Name() string { return d.name }

func (d *llmDebater) ask(ctx context.Context, prompt string) (string, error) {
	resp, err := d.provider.Complete(ctx, &synth.CompletionRequest{
		Model: d.model,
		Messages: []synth.ChatMessage{
			{Role: "system", Content: d.stance},
			{Role: "user", Content: prompt},
		},
	})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(resp.Content), nil
}

func (d *llmDebater) PresentArgument(ctx context.Context, topic string) (string, error) {
	d.board.UpdateWorker(d.id, func(w *WorkerState) { w.Status = StatusRunning; w.StartedAt = time.Now() })
	out, err := d.ask(ctx, "请就以下技术议题给出你的核心立论（简洁列出要点、权衡与证据）：\n"+topic)
	if err != nil {
		return "", err
	}
	d.board.Post(d.name, "all", "debate", out)
	return out, nil
}

func (d *llmDebater) RespondToArgument(ctx context.Context, opponentArg string) (string, error) {
	out, err := d.ask(ctx, "请针对以下对方观点给出反驳、补充或折中收敛建议（保持客观简洁）：\n"+opponentArg)
	if err != nil {
		return "", err
	}
	d.board.Post(d.name, "all", "debate", out)
	return out, nil
}

// RunDebate runs a structured 2-round multi-agent architecture debate using
// Mirelth-Synth v8.0's native `synth.NewDebate` engine.
func (c *Coordinator) RunDebate(ctx context.Context, topic string) (string, error) {
	topic = strings.TrimSpace(topic)
	if topic == "" {
		return "", fmt.Errorf("缺少辩论议题")
	}
	teamID := fmt.Sprintf("debate-%d", time.Now().UnixMilli()%1000000)
	c.Board.StartRun(teamID, "debate", topic)

	pro := &llmDebater{
		id:       "debater-pro",
		name:     "architect-pro",
		stance:   "You are the Proponent Architect in a technical debate. Argue constructively for clean architecture, developer velocity, and pragmatic adoption. Match the user's language.",
		provider: c.Provider,
		model:    c.Cfg.Model,
		board:    c.Board,
	}
	con := &llmDebater{
		id:       "debater-con",
		name:     "skeptic-reviewer",
		stance:   "You are the Skeptic Reviewer in a technical debate. Challenge assumptions, surface hidden complexity, operational/security risks, and propose safer alternatives. Match the user's language.",
		provider: c.Provider,
		model:    c.Cfg.Model,
		board:    c.Board,
	}

	c.Board.AddWorker(WorkerState{ID: pro.id, Name: pro.name, Role: "architect", Model: c.Cfg.Model, ReadOnly: true, Task: "正方立论与权衡", Status: StatusQueued})
	c.Board.AddWorker(WorkerState{ID: con.id, Name: con.name, Role: "reviewer", Model: c.Cfg.Model, ReadOnly: true, Task: "反方挑战与风控", Status: StatusQueued})

	debate := synth.NewDebate(synth.DebateConfig{
		MaxRounds: 2,
		Timeout:   2 * time.Minute,
	})
	_ = debate.AddDebater(pro)
	_ = debate.AddDebater(con)

	res, err := debate.Execute(ctx, topic)
	if err != nil {
		c.Board.FinishRun(StatusFailed)
		return "", err
	}
	for _, id := range []string{pro.id, con.id} {
		c.Board.UpdateWorker(id, func(w *WorkerState) {
			w.Status = StatusCompleted
			w.FinishedAt = time.Now()
			w.Duration = res.Duration
			w.Summary = fmt.Sprintf("完成 %d 轮辩论", res.Rounds)
		})
	}
	c.Board.FinishRun(StatusCompleted)

	var sb strings.Builder
	fmt.Fprintf(&sb, "## 多代理架构辩论（Synth Debate）\n\n**议题**：%s  \n**轮数**：%d · **共识度**：%.0f%% · **耗时**：%.1fs\n\n",
		topic, res.Rounds, res.Agreement*100, res.Duration.Seconds())
	for _, arg := range res.Arguments {
		tag := "立论"
		if arg.Type == "response" {
			tag = "交锋回应"
		}
		fmt.Fprintf(&sb, "### Round %d · %s（%s）\n%s\n\n", arg.Round, arg.DebaterName, tag, strings.TrimSpace(arg.Content))
	}
	if strings.TrimSpace(res.Consensus) != "" {
		fmt.Fprintf(&sb, "### 综合共识结论\n%s\n", strings.TrimSpace(res.Consensus))
	}
	return strings.TrimSpace(sb.String()), nil
}

func summarizeText(s string, maxRunes int) string {
	line := strings.Join(strings.Fields(s), " ")
	if trunc, ok := textutil.TruncateRunes(line, maxRunes); ok {
		return trunc + "…"
	}
	return line
}
