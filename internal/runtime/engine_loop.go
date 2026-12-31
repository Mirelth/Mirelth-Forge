package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	fctx "github.com/Mirelth/Mirelth-Forge/internal/context"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/telemetry"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// advertisedRegistry returns the tools published to the model. With deferred
// tool loading only core tools plus discovered ones are advertised; the full
// registry stays available for slash commands and subagents.
func (e *Engine) advertisedRegistry(reg *synth.ToolRegistry) *synth.ToolRegistry {
	if !e.Cfg.DeferTools || reg == nil {
		return reg
	}
	adv := synth.NewToolRegistry()
	revealed := map[string]bool{}
	for _, name := range e.Guard.RevealedTools() {
		revealed[name] = true
	}
	for _, name := range reg.List() {
		// exit_plan_mode is the Plan-mode approval gate, so it must stay
		// advertised in deferred mode even though it is not a core tool.
		planGate := e.Cfg.Mode == config.ModePlan && name == tools.ExitPlanModeToolName
		if !tools.CoreToolName(name) && !revealed[name] && !planGate {
			continue
		}
		if t, ok := reg.Get(name); ok {
			_ = adv.Register(t)
		}
	}
	return adv
}

// currentToolDefinitions returns the tool schemas for the next model request.
// In deferred mode it re-derives the advertised registry from the guard's
// revealed set. Revealed tools are registered into the existing registry
// (instead of replacing it) so the running agent's toolkit and executor see
// them as well.
func (e *Engine) currentToolDefinitions() []synth.ToolDefinition {
	if e == nil || e.Registry == nil || !config.ModelSupports(e.Cfg.Model, "tools") {
		return nil
	}
	e.advertisedMu.Lock()
	defer e.advertisedMu.Unlock()
	if !e.Cfg.DeferTools {
		return config.ToolDefinitionsFromRegistry(e.Registry.Definitions())
	}
	adv := e.advertised
	if adv == nil {
		adv = e.advertisedRegistry(e.Registry)
		e.advertised = adv
	}
	if e.Guard != nil {
		for _, name := range e.Guard.RevealedTools() {
			if _, ok := adv.Get(name); ok {
				continue
			}
			if t, ok := e.Registry.Get(name); ok {
				_ = adv.Register(t)
			}
		}
	}
	return config.ToolDefinitionsFromRegistry(adv.Definitions())
}

// publishToolDefinitions hands the current schemas to providers that can
// attach tools to a streaming request.
func (e *Engine) publishToolDefinitions() {
	sp, ok := e.Provider.(interface {
		SetToolDefinitions([]synth.ToolDefinition)
	})
	if !ok {
		return
	}
	sp.SetToolDefinitions(e.currentToolDefinitions())
}

// dynamicToolProvider republishes the advertised tool schemas before every
// model request. Synth snapshots the run's toolkit definitions up front, so
// without this a tool revealed by tool_search mid-turn would only appear on
// the next RunTurn.
type dynamicToolProvider struct {
	synth.Provider
	refresh func() []synth.ToolDefinition
}

func (p *dynamicToolProvider) publish() []synth.ToolDefinition {
	if p.refresh == nil {
		return nil
	}
	defs := p.refresh()
	if sp, ok := p.Provider.(interface {
		SetToolDefinitions([]synth.ToolDefinition)
	}); ok {
		sp.SetToolDefinitions(defs)
	}
	return defs
}

func (p *dynamicToolProvider) Stream(ctx context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	p.publish()
	return p.Provider.Stream(ctx, req)
}

func (p *dynamicToolProvider) CallTools(ctx context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	defs := p.publish()
	if req != nil && defs != nil {
		// Synth snapshots tool definitions at Run start; send the refreshed set so
		// this call and the preceding stream share the same tools fingerprint
		// (and providers that answer CallTools directly see mid-turn reveals).
		cp := *req
		cp.Tools = defs
		req = &cp
	}
	return p.Provider.CallTools(ctx, req)
}

func (e *Engine) promptGuardState(maxTurns int) *promptGuardState {
	e.metaMu.Lock()
	defer e.metaMu.Unlock()
	if e.promptGuard == nil {
		e.promptGuard = newPromptGuardState(maxTurns)
	} else {
		e.promptGuard.setMaxTurns(maxTurns)
	}
	e.promptGuard.setOutputStore(e.Outputs)
	e.promptGuard.setCwd(e.Cfg.Cwd)
	return e.promptGuard
}

func (e *Engine) RebuildAgent() error {
	reg, err := tools.RegisterAll(&e.Cfg, e.Guard, e.MCP, e.WASM.Tools)
	if err != nil {
		return err
	}
	advertised := e.advertisedRegistry(reg)
	e.advertisedMu.Lock()
	e.Registry = reg
	e.advertised = advertised
	e.advertisedMu.Unlock()

	hooks := synth.NewHookManager()
	sysPrompt := BuildSystemPrompt(e.Cfg)
	opts := []synth.AgentOption{
		synth.WithMaxTurns(e.Cfg.MaxTurns),
		synth.WithTemperature(e.Cfg.Temperature),
		synth.WithMemory(e.agentMemory()),
		synth.WithSessionID(e.MemorySessionID()),
		synth.WithContextWindow(synth.NewTokenBudgetStrategy(4)),
		synth.WithHooks(hooks),
		synth.WithCostTracker(e.Cost),
	}
	// Only advertise tools to models that declare tool-calling support. The
	// registry stays available to slash commands and subagents regardless.
	if config.ModelSupports(e.Cfg.Model, "tools") {
		opts = append(opts, synth.WithToolkit(advertised))
	}
	// Publish the tool schemas to the provider so one streaming request can
	// carry tools; the following CallTools is then answered from that stream.
	e.publishToolDefinitions()
	agentProvider := e.Provider
	if e.Cfg.DeferTools {
		// Refresh before every request so tools discovered by tool_search during
		// this turn are advertised on the very next model request.
		agentProvider = &dynamicToolProvider{Provider: e.Provider, refresh: e.currentToolDefinitions}
	}
	// P2-4: reject a request that would cross the context-window redline after
	// tools already ran so RunTurn can hand off instead of losing the turn to a
	// provider 413 mid-turn. It sits inside promptGuardProvider so its estimate
	// includes guard-injected reminders as well as the advertised tool schemas.
	// User image sidecars are injected below this middleware so they never
	// distort guard progress tracking or redline estimates.
	agentProvider = &multimodalLoopProvider{Provider: agentProvider}
	agentProvider = &handoffRedlineProvider{
		Provider:        agentProvider,
		contextLength:   e.Cfg.ContextLength,
		toolDefinitions: e.currentToolDefinitions,
	}
	// Budget-awareness, phase convergence, observation masking and doom-loop
	// reminders are applied at request time so the static system prompt prefix
	// stays byte-stable for prompt caching.
	agentProvider = &promptGuardProvider{Provider: agentProvider, state: e.promptGuardState(e.Cfg.MaxTurns)}
	agent, err := synth.NewAgent("forge", sysPrompt, agentProvider, opts...)
	if err != nil {
		return err
	}
	e.metaMu.Lock()
	e.Agent = agent
	e.builtAgent = agent
	e.loopProvider = agentProvider
	e.loopSysPrompt = sysPrompt
	e.sysPromptTokens = session.EstimateTokens(sysPrompt)
	e.metaMu.Unlock()
	if e.Tree != nil {
		e.agentBranch = e.Tree.CurrentBranch
	}
	return nil
}

func sanitizeTurnError(err error) error {
	if err == nil {
		return nil
	}
	msg := textutil.SanitizeFmtArtifacts(err.Error())
	if msg == err.Error() {
		return err
	}
	return errors.New(msg)
}

// runSynthAgentAttempt is the Synth ReActAgent fallback used only when the
// native loop is disabled (FORGE_NATIVE_LOOP=0). Provider reasoning arrives
// out of band through the engine-wide thought handler on this path, so the
// swap lives here; the Forge-native loop consumes first-class ReasoningDelta
// events instead.
func (e *Engine) runSynthAgentAttempt(
	ctx context.Context,
	msg synth.Message,
	handoff *turnHandoffState,
	thoughts *thoughtStream,
	answerBuf *strings.Builder,
	finalBuf *strings.Builder,
	completeText *string,
	toolCalls *int,
	onThought func(string),
	onToken func(string),
	onTool func(name, detail string),
) error {
	var prevThoughtHandler func(string)
	prevThoughtHandler = e.swapThoughtHandler(func(delta string) {
		if delta == "" {
			return
		}
		if onThought != nil {
			thoughts.emit(delta)
			return
		}
		thoughts.record(delta)
		if prevThoughtHandler != nil {
			prevThoughtHandler(delta)
		}
	})
	defer e.swapThoughtHandler(prevThoughtHandler)

	var streamErr error
	for ev, evErr := range e.Agent.EventsSeq(ctx, msg) {
		if evErr != nil {
			return evErr
		}
		switch ev.Type {
		case synth.StreamEventThought:
			thoughts.emit(ev.Content)
		case synth.StreamEventToken:
			if ev.Content != "" {
				answerBuf.WriteString(ev.Content)
				finalBuf.WriteString(ev.Content)
				if onToken != nil {
					onToken(ev.Content)
				}
			}
		case synth.StreamEventToolCall:
			(*toolCalls)++
			handoff.observeToolCall(ev)
			// Reset final-turn buffer so pre-tool-call narration or intermediate
			// chatter is not concatenated onto the final assistant answer.
			finalBuf.Reset()
			if onTool != nil {
				onTool("call", ev.Content)
			}
			e.emitToolEvent(acpToolCallEventFromStream(ev))
		case synth.StreamEventToolResult:
			handoff.observeToolResult(ev)
			if onTool != nil {
				onTool("result", ev.Content)
			}
			e.emitToolEvent(acpToolResultEventFromStream(ev))
		case synth.StreamEventComplete:
			if c := strings.TrimSpace(ev.Content); c != "" {
				*completeText = c
				if answerBuf.Len() == 0 && onToken != nil {
					onToken(ev.Content)
				}
			}
		case synth.StreamEventError:
			streamErr = fmt.Errorf("%s", ev.Content)
		}
	}
	return streamErr
}

// RunTurn executes a single user turn through Synth's EventsSeq iterator while
// expanding @refs/multimodal images and recording results in the nonlinear session Tree.

func (e *Engine) RunTurn(
	ctx context.Context,
	userInput string,
	imagePaths []string,
	onToken func(string),
	onThought func(string),
	onTool func(name, detail string),
) (*TurnOutput, error) {
	turnStart := time.Now()
	ctx, turnSpan := e.startTraceSpan(ctx, "turn.run", map[string]any{
		"provider":      e.Cfg.Provider,
		"model":         e.Cfg.Model,
		"promptVersion": PromptVersion,
	})
	// Attachment context belongs to the outer turn that created it; nested
	// RunTurn calls inherit ctx but must not re-inject stale sidecar images.
	ctx = withoutUserImageAttachments(ctx)
	e.ResetProviderReasoning()
	thoughts := newThoughtStream(onThought)
	st := verifyStateFromContext(ctx)
	if st == nil {
		st = &verifyLoopState{}
		ctx = withVerifyState(ctx, st)
	}
	handoff := newTurnHandoffState()
	ctx = withTurnHandoffState(ctx, handoff)
	defer e.syncProgressGoalFromGuard()
	// Snapshot workspace mutations at the start of a top-level turn so the
	// non-git Modified fallback uses this turn's delta rather than the
	// session-cumulative counter (rework turns reuse the same baseline).
	if !st.mutationBaselineSet && e.goalDepth == 0 && st.reworkDepth == 0 {
		if e.Guard != nil {
			st.mutationBaseline = e.Guard.WorkspaceMutations()
		}
		st.mutationBaselineSet = true
	}
	e.promptGuardState(e.Cfg.MaxTurns).reset(e.Cfg.MaxTurns)
	turnMode := e.Cfg.Mode
	if e.goalDepth == 0 {
		e.goalTurnSig = ""
		if e.Cfg.GoalContinuations > 0 && e.Guard != nil && strings.TrimSpace(e.Guard.Goal()) != "" {
			e.goalTurnSig = e.goalProgressSignature(ctx)
		}
	}
	if e.Cfg.DeferTools && e.Guard.TakeRevealPending() {
		if err := e.RebuildAgent(); err != nil {
			return nil, err
		}
	}
	e.Guard.ResetLastSnapshot()
	if pre := tools.RunLifecycleHooks(ctx, e.Cfg, tools.HookUserPromptSubmit, map[string]any{
		"prompt": userInput,
		"branch": e.Tree.CurrentBranch,
	}); pre.Blocked {
		return nil, fmt.Errorf(i18n.T("UserPromptSubmit hook 拦截：%s"), pre.Message)
	}
	if e.Tree != nil {
		branchChanged := e.agentBranch != e.Tree.CurrentBranch
		headDiverged := e.syncedHeadID != e.Tree.HeadID
		if branchChanged {
			if err := e.RebuildAgent(); err != nil {
				return nil, err
			}
		}
		if branchChanged || headDiverged {
			_ = e.SyncMemoryFromTree(ctx)
		}
	}

	// Auto-compact when estimated context reaches the configured trigger ratio
	// (default 0.85) or breaks the reserved-headroom margin, whichever is lower.
	active := e.Tree.ActiveContextPath()
	if e.Cfg.ContextLength > 0 && len(active) >= 2 {
		est := e.Tree.EstimatedContextTokens() + session.EstimateTokens(BuildSystemPrompt(e.Cfg))
		opts := e.compactionOptions()
		limit := int(float64(e.Cfg.ContextLength) * opts.TriggerRatio)
		if headroom := e.Cfg.ContextLength - opts.EffectiveReservedTokens(e.Cfg.ContextLength); headroom > 0 && headroom < limit {
			limit = headroom
		}
		if est >= limit {
			if _, compacted, saved, cerr := e.Compact(ctx, ""); cerr == nil && compacted > 0 {
				if onThought != nil {
					onThought(fmt.Sprintf(i18n.T("[自动上下文压缩] 已归档 %d 条早期消息，释放约 %d tokens\n"), compacted, saved))
				}
				active = e.Tree.ActiveContextPath()
			}
		}
	}

	msg, refs, warnings, err := fctx.BuildUserMessage(e.Cfg.Cwd, userInput, imagePaths)
	if err != nil {
		turnSpan.Finish("error", err, nil)
		return nil, err
	}
	// Record @file pre-injected files in the read-before-write tracker so
	// immediate edits to referenced files are not falsely rejected as unread.
	if e.Guard != nil && e.Guard.Files != nil {
		for _, r := range refs {
			if r.Kind != "file" || strings.TrimSpace(r.Path) == "" {
				continue
			}
			if abs, rerr := security.ResolveWithin(e.Cfg.Cwd, r.Path); rerr == nil {
				if raw, readErr := os.ReadFile(abs); readErr == nil {
					e.Guard.Files.Record(abs, raw)
				}
			}
		}
	}
	// Sensitive/tainted context auto-routing runs AFTER @file expansion so
	// secrets pulled in via @.env / @sa.json trigger routing on this turn.
	if rerr := e.maybeRouteSensitiveContext(msg.Content, onThought); rerr != nil {
		turnSpan.Finish("error", rerr, map[string]any{"stage": "sensitive_route"})
		return nil, fmt.Errorf("隐私路由切换失败（fail-closed 已阻断发往原云端端点）：%w", rerr)
	}
	if resume := e.takeProgressResumeHint(); resume != "" {
		msg.Content = resume + "\n\n" + msg.Content
		if onThought != nil {
			onThought(i18n.T("[进度续接] 检测到工作区活跃进度账本，已注入轻量续接提示\n"))
		}
	}
	if reminder := e.planModeReminder(); reminder != "" {
		injectPlanReminder(&msg, reminder)
	}
	if goal := e.Guard.Goal(); goal != "" {
		msg.Content = "<session-goal>\n" + goal + "\n</session-goal>\n完成前请调用 goal(action=\"check\") 做独立达成判定。\n\n" + msg.Content
	}
	if e.Cfg.MemoryExtractionMode() != config.MemoryExtractionOff {
		_, memSpan := e.startTraceSpan(ctx, "memory.recall", map[string]any{
			"queryLen": len([]rune(userInput)),
		})
		block := e.recallMemoryBlock(userInput)
		memAttrs := map[string]any{
			"injected": block != "",
			"bytes":    len(block),
		}
		if block != "" {
			if snippet, _ := textutil.TruncateRunes(strings.TrimSpace(block), 240); snippet != "" {
				memAttrs["recalledSnippet"] = snippet
			}
		}
		memSpan.Finish("ok", nil, memAttrs)
		if block != "" {
			msg.Content = block + "\n\n" + msg.Content
			if onThought != nil {
				onThought(i18n.T("[记忆召回] 已注入相关长期记忆\n"))
			}
		}
	}
	// Background tasks that finished since the last turn and cron prompts whose
	// slot arrived are delivered to the model here, at the turn boundary.
	if notices := e.TakeIdleNotifications(); notices != "" {
		msg.Content = notices + "\n\n" + msg.Content
		if onThought != nil {
			onThought(i18n.T("[后台/定时通知] 已注入后台任务完成与定时任务提醒\n"))
		}
	}
	if msg.HasMultimodal() && !config.ModelSupports(e.Cfg.Model, "vision") {
		warnings = append(warnings, i18n.T("当前模型未声明视觉输入能力，已忽略图片附件，仅使用文本上下文。"))
		msg.ContentParts = nil
	}
	if msg.HasMultimodal() && e.Multimodal != nil {
		// If the turn also references code files/directories, bridge vision into
		// the full tool-capable Agent loop instead of bypassing coding tools.
		hasCodeRef := false
		for _, r := range refs {
			if r.Kind == "file" || r.Kind == "dir" {
				hasCodeRef = true
				break
			}
		}
		if !hasCodeRef {
			// Vision+tools models stay in the native loop with the attached image
			// carried by the tool image sidecar (direct image + tools + budgeted
			// history folding). Models without tool calling keep the legacy
			// standalone multimodal turn.
			preparedCtx, useNative := e.prepareNativeMultimodalTurn(ctx, &msg, imagePaths, refs)
			if !useNative {
				return e.runMultimodalTurn(ctx, msg, userInput, imagePaths, active, refs, warnings, onToken)
			}
			ctx = preparedCtx
		} else if visionObs, verr := e.describeMultimodalParts(ctx, msg, userInput); verr == nil && strings.TrimSpace(visionObs) != "" {
			if onThought != nil {
				onThought(i18n.T("[视觉分析]\n") + visionObs + "\n")
			}
			msg.Content = "<attached-image-analysis>\n" + visionObs + "\n</attached-image-analysis>\n\n" + msg.Content
			msg.ContentParts = nil
		}
	}

	e.Tree.Append("user", userInput, "", 0, imagePaths...)

	var answerBuf strings.Builder
	var finalBuf strings.Builder
	var completeText string
	toolCalls := 0
	var streamErr error

	// Reactive compaction: when the model rejects a turn for exceeding the
	// context window (HTTP 413 / ContextLengthExceeded), compact once in place
	// and retry the same turn instead of failing it outright.
	//
	// P2-4: once tools have already executed, the attempt cannot be replayed from
	// scratch (tool results are not part of the retried history, so the model
	// could repeat non-idempotent writes/shell commands). On a 413 / context
	// overflow or 90% context-window redline, write a structured checkpoint
	// handoff and continue the remaining turns in a clean context instead
	// (bounded to maxTurnHandoffs per turn).
	reactiveCompactUsed := false
	totalToolCalls := 0
	for {
		answerBuf.Reset()
		finalBuf.Reset()
		thoughts.reset()
		completeText = ""
		toolCalls = 0
		streamErr = nil
		handoff.resetAttempt()

		if e.Cost != nil && e.Cost.CheckBudget() {
			streamErr = e.budgetExceededError(0, totalToolCalls)
			break
		}
		if e.shouldUseNativeLoop() {
			streamErr = e.runNativeLoopAttempt(ctx, msg, handoff, &answerBuf, &finalBuf, &completeText, &toolCalls, thoughts, onToken, onTool)
		} else {
			streamErr = e.runSynthAgentAttempt(ctx, msg, handoff, thoughts, &answerBuf, &finalBuf, &completeText, &toolCalls, onThought, onToken, onTool)
		}
		totalToolCalls += toolCalls

		if streamErr == nil || ctx.Err() != nil {
			break
		}
		if errors.Is(streamErr, errEscalatedRetry) {
			if onThought != nil {
				onThought(e.escalationNotice(e.lastEscalationReason) + "\n")
			}
			if toolCalls > 0 {
				if handoff.handoffsUsed() >= maxTurnHandoffs {
					break
				}
				if narr := strings.TrimSpace(answerBuf.String()); narr != "" {
					handoff.noteNarration(narr)
				}
				handoffIndex := handoff.noteHandoff()
				summary := e.buildTurnHandoffSummary(userInput, handoff, handoffIndex)
				cont, herr := e.applyTurnHandoff(ctx, summary, handoffIndex)
				if herr != nil {
					streamErr = herr
					break
				}
				msg = synth.Message{Role: synth.RoleUser, Content: cont}
			}
			continue
		}
		// Automatic model escalation: context overflow (before any tool ran),
		// retryable 429/5xx storms, and verifier-driven rework all advance the
		// configured escalation/fallback chain before giving up.
		{
			reason := ""
			switch {
			case isContextOverflowError(streamErr) && toolCalls == 0:
				reason = "context-overflow"
			case isRetryableProviderError(streamErr):
				reason = "retryable-provider-error"
			}
			if reason != "" && e.escalateModel(reason) {
				if onThought != nil {
					onThought(e.escalationNotice(reason) + "\n")
				}
				if toolCalls > 0 {
					if handoff.handoffsUsed() >= maxTurnHandoffs {
						break
					}
					if narr := strings.TrimSpace(answerBuf.String()); narr != "" {
						handoff.noteNarration(narr)
					}
					handoffIndex := handoff.noteHandoff()
					summary := e.buildTurnHandoffSummary(userInput, handoff, handoffIndex)
					cont, herr := e.applyTurnHandoff(ctx, summary, handoffIndex)
					if herr != nil {
						streamErr = herr
						break
					}
					msg = synth.Message{Role: synth.RoleUser, Content: cont}
				}
				continue
			}
		}
		if toolCalls > 0 {
			if !isContextOverflowError(streamErr) || handoff.handoffsUsed() >= maxTurnHandoffs {
				break
			}
			if narr := strings.TrimSpace(answerBuf.String()); narr != "" {
				handoff.noteNarration(narr)
			}
			handoffIndex := handoff.noteHandoff()
			summary := e.buildTurnHandoffSummary(userInput, handoff, handoffIndex)
			cont, herr := e.applyTurnHandoff(ctx, summary, handoffIndex)
			if herr != nil {
				streamErr = herr
				break
			}
			msg = synth.Message{Role: synth.RoleUser, Content: cont}
			if onThought != nil {
				onThought(fmt.Sprintf(i18n.T("[上下文交接] 第 %d/%d 次无损检查点交接：已归档旧上下文并在干净上下文中继续剩余步骤\n"), handoffIndex, maxTurnHandoffs))
			}
			continue
		}
		if reactiveCompactUsed || !isContextOverflowError(streamErr) {
			break
		}
		reactiveCompactUsed = true
		// skipTailFromMemory=1 keeps the current user node out of the rebuilt
		// Memory: the retried agent loads history and appends this turn's input
		// again, so including it would duplicate the final user message.
		if _, compacted, saved, cerr := e.compact(ctx, "", 1); cerr == nil && compacted > 0 {
			if onThought != nil {
				onThought(fmt.Sprintf(i18n.T("[应急上下文压缩] 已归档 %d 条早期消息，释放约 %d tokens，正在原位重试当前回合\n"), compacted, saved))
			}
			if rerr := e.RebuildAgent(); rerr != nil {
				streamErr = rerr
				break
			}
			continue
		}
		break
	}
	// Report cumulative tool calls across reactive retries and handoffs.
	toolCalls = totalToolCalls

	// exit_plan_mode approves inside the tool call and flips Cfg.Mode mid-turn;
	// rebuild after the agent iterator finishes so the next request carries the
	// Build-mode prompt. Writes in this same turn are already unblocked because
	// the guard reads Cfg.Mode live.
	if e.Cfg.Mode != turnMode {
		if rerr := e.RebuildAgent(); rerr != nil {
			warnings = append(warnings, fmt.Sprintf("模式已切换但重建 Agent 失败：%v", rerr))
		}
	}

	rawAnswer := strings.TrimSpace(finalBuf.String())
	if toolCalls > 0 && completeText != "" {
		rawAnswer = completeText
	} else if rawAnswer == "" {
		if completeText != "" {
			rawAnswer = completeText
		} else {
			rawAnswer = strings.TrimSpace(answerBuf.String())
		}
	}
	ans := dedupRepeatedAnswer(rawAnswer)

	snapID := e.Guard.LastSnapshotID()
	traj := e.Guard.TrajectorySnapshot()
	nodeCalls, nodeResults, nodeUsage := handoff.snapshotTrajectory()
	attachNodeTrajectory := func(node *session.Node) {
		if node == nil {
			return
		}
		if len(nodeCalls) > 0 {
			node.ToolCalls = nodeCalls
		}
		if len(nodeResults) > 0 {
			node.ToolResults = nodeResults
		}
		if nodeUsage != nil {
			node.Usage = nodeUsage
		}
		if e.Cfg.Model != "" {
			node.Model = e.Cfg.Model
		}
		node.ModelParams = map[string]any{
			"provider":       e.Cfg.Provider,
			"thinkingEffort": string(e.Cfg.ThinkingEffort),
			"mode":           string(e.Cfg.Mode),
		}
		if e.Cfg.Temperature > 0 {
			node.ModelParams["temperature"] = e.Cfg.Temperature
		}
	}
	if streamErr != nil || ctx.Err() != nil {
		if streamErr == nil {
			streamErr = ctx.Err()
		}
		// Persist partial work and its usage. Without this an aborted turn
		// (max turns, network failure, cancellation) leaves the session with
		// only the user message, so the effort is lost on restart and /cost
		// reports nothing for the tokens already spent.
		if ans != "" || len(nodeCalls) > 0 {
			node := e.Tree.Append("assistant", ans, thoughts.String(), snapID)
			attachNodeTrajectory(node)
			e.syncedHeadID = e.Tree.HeadID
		}
		turnCost := e.recordTurnUsage(msg.Content, ans)
		if serr := e.saveSession(); serr != nil {
			warnings = append(warnings, fmt.Sprintf("保存会话失败：%v", serr))
		}
		turnSpan.Finish("error", streamErr, map[string]any{
			"toolCalls": toolCalls,
			"truncated": true,
		})
		_ = telemetry.Record(e.Cfg.DataDir, "turn", map[string]any{
			"status":        "error",
			"durationMs":    time.Since(turnStart).Milliseconds(),
			"toolCalls":     toolCalls,
			"promptVersion": PromptVersion,
			"provider":      e.Cfg.Provider,
			"model":         e.Cfg.Model,
		})
		return &TurnOutput{
			Answer:     answerBuf.String(),
			Reasoning:  thoughts.String(),
			SnapshotID: snapID,
			ToolCalls:  toolCalls,
			CostUSD:    turnCost,
			Trajectory: traj,
			Warnings:   warnings,
			Refs:       refs,
			Truncated:  true,
			Reason:     textutil.SanitizeFmtArtifacts(streamErr.Error()),
			Mode:       e.Cfg.Mode,
		}, sanitizeTurnError(streamErr)
	}

	_ = telemetry.Record(e.Cfg.DataDir, "turn", map[string]any{
		"status":        "ok",
		"durationMs":    time.Since(turnStart).Milliseconds(),
		"toolCalls":     toolCalls,
		"toolErrors":    traj.ToolErrors,
		"promptVersion": PromptVersion,
		"provider":      e.Cfg.Provider,
		"model":         e.Cfg.Model,
	})

	node := e.Tree.Append("assistant", ans, thoughts.String(), snapID)
	attachNodeTrajectory(node)
	e.syncedHeadID = e.Tree.HeadID
	turnCost := e.recordTurnUsage(msg.Content, ans)
	if serr := e.saveSession(); serr != nil {
		warnings = append(warnings, fmt.Sprintf("保存会话失败：%v", serr))
	}
	var cacheRead, cacheCreate int
	if csp, ok := e.Provider.(config.CacheStatsProvider); ok {
		cs := csp.CacheStats()
		cacheRead, cacheCreate = cs.CacheReadTokens, cs.CacheCreationTokens
	}
	turnSpan.Finish("ok", nil, map[string]any{
		"toolCalls":           toolCalls,
		"toolErrors":          traj.ToolErrors,
		"duplicateReads":      traj.DuplicateReads,
		"taintedEscalations":  traj.TaintedEscalations,
		"redactedSecrets":     traj.RedactedSecrets,
		"cacheReadTokens":     cacheRead,
		"cacheCreationTokens": cacheCreate,
	})
	_ = tools.RunLifecycleHooks(ctx, e.Cfg, tools.HookStop, map[string]any{
		"sessionId":  e.Tree.ID,
		"branch":     e.Tree.CurrentBranch,
		"toolCalls":  toolCalls,
		"snapshotId": snapID,
	})
	// Extract durable preferences/facts off the critical path. The write is
	// best-effort: a failed extraction never affects the turn result.
	if e.Cfg.MemoryExtractionMode() != config.MemoryExtractionOff {
		e.rememberTurnAsync(userInput, ans)
	}

	out := &TurnOutput{
		Answer:     ans,
		Reasoning:  thoughts.String(),
		SnapshotID: snapID,
		ToolCalls:  toolCalls,
		CostUSD:    turnCost,
		Trajectory: traj,
		Warnings:   warnings,
		Refs:       refs,
		Mode:       e.Cfg.Mode,
	}
	if cont := e.autoContinueGoal(ctx, onToken, onThought, onTool); cont != nil {
		out.Answer = strings.TrimSpace(out.Answer + "\n\n" + cont.Answer)
		out.ToolCalls += cont.ToolCalls
		out.SnapshotID = cont.SnapshotID
		out.Truncated = cont.Truncated
		out.Reason = cont.Reason
	}
	if st := verifyStateFromContext(ctx); st != nil && e.goalDepth == 0 && st.reworkDepth == 0 {
		out = e.maybeRunIndependentVerifier(ctx, userInput, out, onToken, onThought, onTool)
	}
	return out, nil
}

// injectPlanReminder prepends the Plan-mode reminder to both the plain content
// and the first text part. Legacy image-only turns are executed from
// ContentParts by runMultimodalTurn, so updating Content alone would silently
// drop the persisted <current-plan> context.
func injectPlanReminder(msg *synth.Message, reminder string) {
	if msg == nil || reminder == "" {
		return
	}
	msg.Content = reminder + "\n\n" + msg.Content
	for i := range msg.ContentParts {
		if msg.ContentParts[i].Type == string(synth.ContentTypeText) {
			msg.ContentParts[i].Text = reminder + "\n\n" + msg.ContentParts[i].Text
			return
		}
	}
	if len(msg.ContentParts) > 0 {
		msg.ContentParts = append([]synth.ContentPart{{
			Type: string(synth.ContentTypeText),
			Text: reminder,
		}}, msg.ContentParts...)
	}
}

// planModeReminder re-injects the Plan workflow on every Plan-mode turn. It
// points at the persisted session plan so the model can resume after a
// compaction or a restart without losing the approved/rejected draft.
func (e *Engine) planModeReminder() string {
	if e == nil || e.Cfg.Mode != config.ModePlan {
		return ""
	}
	sessionID := ""
	if e.Tree != nil {
		sessionID = e.Tree.ID
	}
	store := tools.NewPlanStore(e.Cfg.DataDir, sessionID)

	var b strings.Builder
	b.WriteString("<plan-mode-reminder>\n")
	b.WriteString("Plan (read-only) mode active: write_file, edit_file, apply_patch, and non-read-only bash are blocked by the tool guard.\n")
	b.WriteString("Workflow: read-only exploration -> concrete step-by-step plan -> call exit_plan_mode (summary + optional plan/options) for user approval -> auto-switch to Build mode once approved.\n")
	b.WriteString("- Make the plan specific: files, symbols, steps, risks, and verification commands.\n")
	b.WriteString("- Do not ask the user to type /build; use exit_plan_mode for approval.\n")
	b.WriteString("- If not approved, stay in Plan mode, revise per feedback, and call exit_plan_mode again.\n")
	b.WriteString("- If exit_plan_mode reports no interactive approval channel, output the full plan and note that interactive approval is required before execution.\n")
	if path := store.Path(); path != "" {
		b.WriteString("Plan file: ")
		b.WriteString(path)
		b.WriteString("\n")
		if plan, err := store.Load(); err == nil && strings.TrimSpace(plan) != "" {
			trimmed, _ := textutil.TruncateRunes(strings.TrimSpace(plan), 6000)
			b.WriteString("<current-plan>\n")
			b.WriteString(trimmed)
			b.WriteString("\n</current-plan>\n")
		}
	}
	b.WriteString("</plan-mode-reminder>")
	return b.String()
}

// dedupRepeatedAnswer collapses exact duplicated completions (e.g. A+"\n"+A or A+A)
// that can occur when streaming relays echo a final assistant message twice.
func dedupRepeatedAnswer(s string) string {
	s = strings.TrimSpace(s)
	if len(s) < 16 {
		return s
	}
	if len(s)%2 == 0 {
		half := len(s) / 2
		if s[:half] == s[half:] {
			return strings.TrimSpace(s[:half])
		}
	}
	// Check repeated halves separated by whitespace/newlines
	mid := len(s) / 2
	for delta := -4; delta <= 4; delta++ {
		idx := mid + delta
		if idx <= 8 || idx >= len(s)-8 {
			continue
		}
		left := strings.TrimSpace(s[:idx])
		right := strings.TrimSpace(s[idx:])
		if len(left) >= 8 && left == right {
			return left
		}
	}
	return s
}

func (e *Engine) recordTurnUsage(promptText, answerText string) float64 {
	if e.Tree == nil {
		return 0
	}
	var inTok, outTok int
	var costUSD float64
	if e.Cost != nil {
		recs := e.Cost.Records()
		if len(recs) > e.costRecSeen {
			for _, r := range recs[e.costRecSeen:] {
				if r.AgentName == memoryExtractionAgent {
					// Already booked directly by recordMemoryExtractionUsage.
					continue
				}
				inTok += r.PromptTokens
				outTok += r.CompletionTokens
				costUSD += r.CostUSD
			}
			e.costRecSeen = len(recs)
		}
	}
	if inTok == 0 && outTok == 0 {
		inTok = session.EstimateTokens(promptText)
		outTok = session.EstimateTokens(answerText)
	}
	if costUSD == 0 && (inTok > 0 || outTok > 0) {
		costUSD, _ = config.EstimateCostUSDDetailed(e.Cfg.Model, inTok, outTok, 0, 0)
	}
	e.Tree.RecordUsage(inTok, outTok, costUSD)
	return costUSD
}

// acpToolCallEventFromStream converts a synth tool-call stream event into a
// structured ToolEvent, pulling the provider call id and raw JSON arguments
// out of the event payload when the agent attached them.
func acpToolCallEventFromStream(ev synth.StreamEvent) ToolEvent {
	out := ToolEvent{Phase: "call", Name: ev.Content}
	switch tc := ev.Data.(type) {
	case synth.ToolCall:
		out.Name, out.ToolCallID = tc.Name, tc.ID
		out.RawInput = parseToolArgs(tc.Args)
		out.Detail = toolDetailFromArgs(out.Name, tc.Args)
	case *synth.ToolCall:
		if tc != nil {
			out.Name, out.ToolCallID = tc.Name, tc.ID
			out.RawInput = parseToolArgs(tc.Args)
			out.Detail = toolDetailFromArgs(out.Name, tc.Args)
		}
	}
	return out
}

// acpToolResultEventFromStream converts a synth tool-result stream event into
// a structured ToolEvent. The event payload carries the provider result
// (call id, content, error flag); reading it back through JSON keeps the
// conversion working across the agent's internal result types.
func acpToolResultEventFromStream(ev synth.StreamEvent) ToolEvent {
	out := ToolEvent{Phase: "result", RawOutput: ev.Content}
	if ev.Data != nil {
		var payload struct {
			ToolCallID string `json:"tool_call_id"`
			Content    string `json:"content"`
			IsError    bool   `json:"is_error"`
		}
		if b, err := json.Marshal(ev.Data); err == nil && json.Unmarshal(b, &payload) == nil {
			out.ToolCallID = payload.ToolCallID
			if payload.Content != "" {
				out.RawOutput = payload.Content
			}
			out.IsError = payload.IsError
		}
	}
	return out
}
