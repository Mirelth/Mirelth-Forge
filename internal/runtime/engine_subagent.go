package runtime

import (
	"context"
	"crypto/subtle"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	fctx "github.com/Mirelth/Mirelth-Forge/internal/context"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func historyBudgetForContext(ctxLen int) (maxNodes int, maxRunesPerNode int) {
	switch {
	case ctxLen >= 200000:
		return 24, 2400
	case ctxLen >= 128000:
		return 16, 1600
	case ctxLen >= 64000:
		return 12, 1200
	default:
		return 8, 800
	}
}

// supportsVisionToolLoop reports whether the active provider/model pair can
// carry native sidecar image payloads and call tools in the native loop.
func (e *Engine) supportsVisionToolLoop() bool {
	if e == nil {
		return false
	}
	return config.ModelSupports(e.Cfg.Model, "vision") &&
		config.ModelSupports(e.Cfg.Model, "tools") &&
		config.MainModelSupportsVision(e.Cfg)
}

// runMultimodalTurn is the legacy standalone multimodal path. It is used only
// for vision models that lack tool calling (or when the native loop is
// unavailable); vision+tools turns stay in the native loop via the tool image
// sidecar so tool calling and token-budget history folding are preserved.
func (e *Engine) runMultimodalTurn(
	ctx context.Context,
	msg synth.Message,
	userInput string,
	imagePaths []string,
	active []*session.Node,
	refs []fctx.ResolvedRef,
	warnings []string,
	onToken func(string),
) (*TurnOutput, error) {
	msgs := make([]*synth.ChatMessageExt, 0, 2+len(active))
	msgs = append(msgs, &synth.ChatMessageExt{
		Role:     "system",
		Contents: []*synth.MultimodalContent{synth.NewTextContent(BuildSystemPrompt(e.Cfg))},
	})
	maxNodes, maxRunes := historyBudgetForContext(e.Cfg.ContextLength)
	start := 0
	if len(active) > maxNodes {
		start = len(active) - maxNodes
	}
	for _, n := range active[start:] {
		content := n.Content
		if trunc, ok := textutil.TruncateRunes(content, maxRunes); ok {
			content = trunc + "…"
		}
		msgs = append(msgs, &synth.ChatMessageExt{
			Role:     n.Role,
			Contents: []*synth.MultimodalContent{synth.NewTextContent(content)},
		})
	}

	contents := make([]*synth.MultimodalContent, 0, len(msg.ContentParts))
	for _, p := range msg.ContentParts {
		switch p.Type {
		case string(synth.ContentTypeText):
			contents = append(contents, synth.NewTextContent(p.Text))
		case string(synth.ContentTypeImageB64):
			contents = append(contents, synth.NewImageB64Content(p.Data, p.MIME, p.Detail))
		}
	}
	if len(contents) == 0 {
		contents = append(contents, synth.NewTextContent(msg.Content))
	}
	msgs = append(msgs, synth.NewUserMultimodalMessage(contents...))

	temp := e.Cfg.Temperature
	req := &synth.CompletionRequestExt{
		Messages:    msgs,
		Model:       e.Cfg.Model,
		Temperature: &temp,
		MaxTokens:   e.Cfg.MaxTokens,
		Stream:      true,
	}

	e.Tree.Append("user", userInput, "", 0, imagePaths...)

	ch, err := e.Multimodal.StreamMultimodal(ctx, req)
	if err != nil {
		_ = e.Tree.Save(e.Cfg.DataDir)
		// Synth v8.0 wraps a nil ctx error with %w on HITL timeouts, which leaks
		// "%!w(<nil>)" into user-facing messages; sanitize at the boundary.
		return &TurnOutput{Warnings: warnings, Refs: refs}, sanitizeTurnError(err)
	}

	var answerBuf strings.Builder
	var streamErr error
	for chunk := range ch {
		if chunk.Error != "" {
			streamErr = fmt.Errorf("%s", chunk.Error)
			break
		}
		if chunk.Content != "" {
			answerBuf.WriteString(chunk.Content)
			if onToken != nil {
				onToken(chunk.Content)
			}
		}
	}

	if streamErr != nil || ctx.Err() != nil {
		if streamErr == nil {
			streamErr = ctx.Err()
		}
		_ = e.Tree.Save(e.Cfg.DataDir)
		return &TurnOutput{
			Answer:   answerBuf.String(),
			Warnings: warnings,
			Refs:     refs,
		}, streamErr
	}

	ans := strings.TrimSpace(answerBuf.String())
	e.Tree.Append("assistant", ans, "", 0)
	e.syncedHeadID = e.Tree.HeadID
	e.recordTurnUsage(msg.Content, ans)
	_ = e.Tree.Save(e.Cfg.DataDir)
	if e.Cfg.MemoryExtractionMode() != config.MemoryExtractionOff {
		e.rememberTurnAsync(userInput, ans)
	}
	_ = tools.RunLifecycleHooks(ctx, e.Cfg, tools.HookStop, map[string]any{
		"sessionId":  e.Tree.ID,
		"branch":     e.Tree.CurrentBranch,
		"toolCalls":  0,
		"snapshotId": 0,
	})

	return &TurnOutput{
		Answer:   ans,
		Warnings: warnings,
		Refs:     refs,
	}, nil
}

// AnalyzeImage inspects a single workspace image via the active Synth MultimodalProvider
// so the tool-calling Agent can examine screenshots mid-turn.
func (e *Engine) AnalyzeImage(ctx context.Context, imgPath, question string) (string, error) {
	if e.Multimodal == nil {
		return "", fmt.Errorf(i18n.T("当前服务商（%s）未启用多模态视觉模型"), e.Cfg.Provider)
	}
	part, _, err := fctx.LoadImagePart(e.Cfg.Cwd, imgPath, true)
	if err != nil {
		return "", err
	}
	q := strings.TrimSpace(question)
	if q == "" {
		q = "详细描述这张图片中的界面结构、文字内容、报错信息以及与软件工程/布局相关的关键技术细节。"
	}
	msg := synth.Message{
		Role:    "user",
		Content: q,
	}
	synth.SetMessageContentParts(&msg, []synth.ContentPart{
		{Type: string(synth.ContentTypeText), Text: q},
		part,
	})
	return e.describeMultimodalParts(ctx, msg, q)
}

func (e *Engine) describeMultimodalParts(ctx context.Context, msg synth.Message, userQuestion string) (string, error) {
	if e.Multimodal == nil {
		return "", fmt.Errorf("multimodal provider unavailable")
	}
	contents := make([]*synth.MultimodalContent, 0, len(msg.ContentParts)+1)
	contents = append(contents, synth.NewTextContent("请精准提取附加图片中的所有文字、报错堆栈、UI 布局与视觉细节，供后续代码工具定位修改使用。用户问题："+userQuestion))
	for _, p := range msg.ContentParts {
		if p.Type == string(synth.ContentTypeImageB64) {
			contents = append(contents, synth.NewImageB64Content(p.Data, p.MIME, p.Detail))
		}
	}
	temp := e.Cfg.Temperature
	req := &synth.CompletionRequestExt{
		Messages: []*synth.ChatMessageExt{
			synth.NewUserMultimodalMessage(contents...),
		},
		Model:       e.Cfg.Model,
		Temperature: &temp,
		MaxTokens:   e.Cfg.MaxTokens,
		Stream:      true,
	}
	ch, err := e.Multimodal.StreamMultimodal(ctx, req)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	for chunk := range ch {
		if chunk.Error != "" {
			return sb.String(), fmt.Errorf("%s", chunk.Error)
		}
		sb.WriteString(chunk.Content)
	}
	return strings.TrimSpace(sb.String()), nil
}

// subagentBasePrompt builds the isolated base prompt for subagents from the
// dedicated explore/worker agent prompt packs. Subagents must not inherit the
// main TUI/base prompt (nor main-session persistent memory).
func subagentBasePrompt() string {
	parts := []string{}
	if p := promptFragment("agents", "explore", ""); p != "" {
		parts = append(parts, p)
	}
	if p := promptFragment("agents", "worker", ""); p != "" {
		parts = append(parts, p)
	}
	if len(parts) == 0 {
		parts = append(parts, "Agent: explore.\nAgent: worker.")
	}
	if c := tools.SubagentConciseSummaryContract; c != "" {
		parts = append(parts, c)
	}
	return strings.Join(parts, "\n\n")
}

// TeamCoordinator returns a live multi-role team coordinator bound to this engine.
func (e *Engine) TeamCoordinator() *team.Coordinator {
	subBase := subagentBasePrompt()
	return &team.Coordinator{
		Cfg:                e.Cfg,
		Provider:           e.Provider,
		Cost:               e.Cost,
		Board:              e.TeamBoard,
		AgentModels:        e.Cfg.AgentModels,
		OnBilling: func(agent, worker, model string, usage *synth.Usage) {
			e.recordBilling(context.Background(), agent, worker, model, "", usage, 0, 0, false)
		},
		BaseSysPrompt:      BuildSystemPrompt(e.Cfg) + "\n\n" + tools.SubagentConciseSummaryContract,
		SubagentBasePrompt: subBase,
		BuildTools: func(targetCwd string, readOnly bool) []synth.Tool {
			return tools.ScopedSubagentTools(&e.Cfg, e.Guard, targetCwd, readOnly)
		},
	}
}

// applyRoleRoutesToTasks fills provider/model on subagent tasks from the
// configured AgentModels role routes when the task itself did not pin one.
func (e *Engine) applyRoleRoutesToTasks(tasks []team.SubagentTask) []team.SubagentTask {
	if e == nil || len(e.Cfg.AgentModels) == 0 {
		return tasks
	}
	out := make([]team.SubagentTask, len(tasks))
	copy(out, tasks)
	for i := range out {
		if strings.TrimSpace(out[i].Provider) != "" || strings.TrimSpace(out[i].Model) != "" {
			continue
		}
		role := strings.TrimSpace(out[i].Role)
		if role == "" {
			role = "explorer"
		}
		if route, ok := e.Cfg.RoleRoute(role); ok {
			if route.Provider != "" {
				out[i].Provider = route.Provider
			}
			if route.Model != "" {
				out[i].Model = route.Model
			}
			if route.BaseURL != "" {
				out[i].BaseURL = route.BaseURL
			}
		}
	}
	return out
}

// DispatchSubagents dispatches specialized role-based subagents with live Board tracking.
func (e *Engine) DispatchSubagents(ctx context.Context, tasks []team.SubagentTask) ([]team.SubagentResult, error) {
	spanCtx, span := e.startTraceSpan(ctx, "subagent.run", map[string]any{
		"taskCount": len(tasks),
	})
	res, err := e.TeamCoordinator().DispatchSubagents(spanCtx, "", withExplorerSummaryContracts(e.applyRoleRoutesToTasks(tasks)), false)
	status := "ok"
	if err != nil {
		status = "error"
	}
	span.Finish(status, err, map[string]any{"resultCount": len(res)})
	return res, err
}

// withExplorerSummaryContracts appends the concise read-only summary contract to
// explorer tasks (including large-repo exploration agents) without mutating the
// caller's slice. Writable roles keep their task text unchanged.
func withExplorerSummaryContracts(tasks []team.SubagentTask) []team.SubagentTask {
	out := make([]team.SubagentTask, len(tasks))
	copy(out, tasks)
	for i := range out {
		role := strings.ToLower(strings.TrimSpace(out[i].Role))
		if role == "" {
			role = "explorer"
		}
		if role != "explorer" {
			continue
		}
		if strings.Contains(out[i].Task, "只读探索子代理精简摘要规范") {
			continue
		}
		out[i].Task = strings.TrimSpace(out[i].Task) + "\n\n" + tools.ExplorerSummaryContract
	}
	return out
}

// RunTeam launches a full multi-role agent team (plan -> parallel workers -> reviewer -> report).
func (e *Engine) RunTeam(ctx context.Context, goal string) (string, error) {
	e.Tree.Append("user", "/team "+goal, "", 0)
	report, err := e.TeamCoordinator().RunTeam(ctx, goal)
	if err != nil {
		_ = e.Tree.Save(e.Cfg.DataDir)
		return "", err
	}
	e.Tree.Append("assistant", report, "", 0)
	_ = e.Tree.Save(e.Cfg.DataDir)
	return report, nil
}

// RunDebate launches a Synth v8.0 multi-agent architecture debate on topic.
func (e *Engine) RunDebate(ctx context.Context, topic string) (string, error) {
	e.Tree.Append("user", "/debate "+topic, "", 0)
	report, err := e.TeamCoordinator().RunDebate(ctx, topic)
	if err != nil {
		_ = e.Tree.Save(e.Cfg.DataDir)
		return "", err
	}
	e.Tree.Append("assistant", report, "", 0)
	_ = e.Tree.Save(e.Cfg.DataDir)
	return report, nil
}

// ApplyTeamWorkerPatch creates a safety snapshot and applies the captured diff
// from an isolated coder/tester worktree back into the main working directory.
func (e *Engine) ApplyTeamWorkerPatch(ctx context.Context, workerQuery string) (string, int, error) {
	if e.Cfg.Mode.IsReadOnly() {
		if e.Cfg.Mode == config.ModeAsk {
			return "", 0, fmt.Errorf("%s", i18n.T("当前处于 Ask 只读模式，请先执行 /build 再合回子代理改动"))
		}
		return "", 0, fmt.Errorf("%s", i18n.T("当前处于 Plan 只读模式，请先执行 /build 再合回子代理改动"))
	}
	w, ok := e.TeamBoard.WorkerByNameOrID(workerQuery)
	if !ok {
		return "", 0, fmt.Errorf(i18n.T("未在团队看板中找到成员：%s"), workerQuery)
	}
	if w.PatchApplied {
		return fmt.Sprintf(i18n.T("成员 %s 的改动已合回主工作区，无需重复应用。"), w.Name), 0, nil
	}
	if strings.TrimSpace(w.PatchText) == "" {
		return "", 0, fmt.Errorf(i18n.T("成员 %s 没有可合并的隔离 Worktree 改动"), w.Name)
	}
	snapID := 0
	if e.Snapshots != nil {
		if snap, err := e.Snapshots.Create("team apply " + w.Name); err == nil && snap != nil {
			snapID = snap.ID
		}
	}
	if err := team.ApplyPatchToMain(e.Cfg.Cwd, w.PatchText); err != nil {
		// If 3-way merge still conflicts and a real LLM provider is active, attempt
		// an automated conflict-resolver coder subagent in main workspace (snapshot-protected).
		if e.Provider != nil && e.Cfg.Provider != "demo" && e.Cfg.Provider != "mock" {
			noWT := false
			resolveTask := team.SubagentTask{
				Name:     "merger-" + w.Name,
				Role:     "coder",
				Worktree: &noWT,
				Task: fmt.Sprintf(
					"成员 %s 的隔离 Worktree 补丁在合回主工作区时出现冲突（%v）。请检查涉及的文件（%s）并用最小改动把以下补丁的语义干净合并进主工作区，不要留冲突标记：\n\n```diff\n%s\n```",
					w.Name, err, strings.Join(w.ChangedFiles, ", "), w.PatchText,
				),
			}
			rctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			if res, rerr := e.TeamCoordinator().DispatchSubagents(rctx, i18n.T("自动解决 Worktree 合并冲突"), []team.SubagentTask{resolveTask}, true); rerr == nil && len(res) == 1 && res[0].Err == nil {
				// Conflict fallback must never mark success without re-running the
				// deterministic verification gate on the merged workspace.
				verifyOut, verr := team.RunVerification(rctx, e.Cfg.Cwd, team.GateOptions{Timeout: 2 * time.Minute})
				if verr != nil {
					return "", snapID, fmt.Errorf("冲突已由子代理合并，但强制验证失败（未标记成功）：%v\n%s", verr, verifyOut)
				}
				e.TeamBoard.UpdateWorker(w.ID, func(ws *team.WorkerState) { ws.PatchApplied = true })
				e.TeamBoard.Post("coordinator", "all", "system", fmt.Sprintf(i18n.T("已通过冲突解决子代理自动合回并验证 %s 的改动（快照 #%d）"), w.Name, snapID))
				return fmt.Sprintf(i18n.T("✓ 检测到补丁冲突并已由冲突解决子代理自动合回并验证 %s 的改动（快照 #%d，/undo %d 可一键回滚）。"), w.Name, snapID, snapID), snapID, nil
			}
		}
		return "", snapID, err
	}
	e.TeamBoard.UpdateWorker(w.ID, func(ws *team.WorkerState) {
		ws.PatchApplied = true
	})
	e.TeamBoard.Post("coordinator", "all", "system", fmt.Sprintf(i18n.T("已将 %s 的改动合回主工作区（快照 #%d）"), w.Name, snapID))
	return fmt.Sprintf(i18n.T("✓ 已将 %s 的 %d 个文件改动合回主工作区（快照 #%d，/undo %d 可一键回滚）：%s"),
		w.Name, len(w.ChangedFiles), snapID, snapID, strings.Join(w.ChangedFiles, ", ")), snapID, nil
}

// SpawnSubagents dispatches bounded concurrent read-only research tasks via the role coordinator.
func (e *Engine) SpawnSubagents(ctx context.Context, prompts []string) ([]string, error) {
	if len(prompts) == 0 {
		return nil, nil
	}
	tasks := make([]team.SubagentTask, 0, len(prompts))
	for i, pr := range prompts {
		tasks = append(tasks, team.SubagentTask{
			Name: fmt.Sprintf("explorer-%d", i+1),
			Role: "explorer",
			Task: pr,
		})
	}
	results, err := e.DispatchSubagents(ctx, tasks)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(results))
	for _, r := range results {
		if r.Err != nil {
			out = append(out, fmt.Sprintf("[%s error] %v", r.Name, r.Err))
		} else {
			out = append(out, r.Output)
		}
	}
	return out, nil
}

// Steer injects a live mid-turn user steering instruction. During an active
// native-loop model stream it also soft-preempts the current stream so pure
// text or long reasoning turns can react before finishing; during tool
// execution it queues the correction for delivery after the whole tool batch.
func (e *Engine) Steer(msg string) {
	if e == nil || strings.TrimSpace(msg) == "" {
		return
	}
	if e.Guard != nil {
		e.Guard.PushSteer(msg)
	}
	e.steerMu.Lock()
	cancel := e.steerCancel
	if cancel != nil {
		e.steerPending.Store(true)
	}
	e.steerMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// DrainPendingSteer removes and returns any unconsumed steering instructions.
func (e *Engine) DrainPendingSteer() []string {
	if e != nil && e.Guard != nil {
		return e.Guard.DrainSteer()
	}
	return nil
}

// NewAGUIMux exposes standard AG-UI SSE and /healthz endpoints.
func (e *Engine) NewAGUIMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		e.metaMu.RLock()
		mode := e.Cfg.Mode
		e.metaMu.RUnlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, fmt.Sprintf(`{"status":"ok","service":"forge","synth_version":%q,"mode":%q}`, synth.Version, mode))
	})
	mux.HandleFunc("/agui", e.serveAGUI)
	e.registerA2ARoutes(mux)
	return mux
}

func isLoopbackOrigin(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// NewAGUIMuxWithAuth wraps /agui and the A2A routes with optional Bearer token
// verification and Origin/CORS enforcement while keeping /healthz open.
func (e *Engine) NewAGUIMuxWithAuth(token string) http.Handler {
	base := e.NewAGUIMux()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			base.ServeHTTP(w, r)
			return
		}
		origin := r.Header.Get("Origin")
		if !aguiOriginAllowed(origin) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		if origin != "" {
			// CORS preflight and allowed cross-origin deployments echo the
			// validated origin instead of rejecting every non-loopback site.
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if token != "" {
			const prefix = "Bearer "
			auth := r.Header.Get("Authorization")
			if !strings.HasPrefix(auth, prefix) || subtle.ConstantTimeCompare([]byte(auth[len(prefix):]), []byte(token)) != 1 {
				w.Header().Set("WWW-Authenticate", `Bearer realm="forge-agui"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		base.ServeHTTP(w, r)
	})
}
