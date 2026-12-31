package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

var (
	maxNativeParallelTools = 8
	nativeParallelAllowed  = tools.ToolParallelReadOnlyAllowed
)

// nativeLoopEnabled reports whether the Forge-native agent loop drives the main
// coding turn (default on; set FORGE_NATIVE_LOOP=0 to fall back to Synth's ReActAgent).
func nativeLoopEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_NATIVE_LOOP"))) {
	case "0", "false", "no", "off":
		return false
	}
	return true
}

func (e *Engine) shouldUseNativeLoop() bool {
	syncSteerOwnership := func(enabled bool) bool {
		if e != nil && e.Guard != nil {
			e.Guard.SetLoopSteerOwned(enabled)
		}
		return enabled
	}
	if e == nil || !nativeLoopEnabled() {
		return syncSteerOwnership(false)
	}
	e.metaMu.RLock()
	lp := e.loopProvider
	built := e.builtAgent
	cur := e.Agent
	provider := e.Provider
	configured := e.Cfg.Provider
	e.metaMu.RUnlock()
	if configured == "demo" || configured == "mock" {
		// The built-in offline demo/mock provider runs through the native loop
		// via legacyProviderStreamer. Tests that inject a custom scripted provider
		// under a demo config keep the Synth ReActAgent fallback (and its
		// WithMemory session-history readback).
		if !config.IsDemoProvider(provider) {
			return syncSteerOwnership(false)
		}
	}
	return syncSteerOwnership(lp != nil && built != nil && built == cur)
}

// anthropicDeferredToolsForRequest returns non-core, unrevealed tool names
// when Anthropic native defer_loading is explicitly enabled via
// FORGE_ANTHROPIC_DEFER_LOADING=1.
func (e *Engine) anthropicDeferredToolsForRequest() map[string]bool {
	if e == nil || !e.Cfg.DeferTools {
		return nil
	}
	if !strings.EqualFold(strings.TrimSpace(e.Cfg.Provider), "anthropic") {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_ANTHROPIC_DEFER_LOADING"))) {
	case "1", "true", "yes", "on":
	default:
		return nil
	}
	if e.Registry == nil {
		return nil
	}
	revealed := map[string]bool{}
	if e.Guard != nil {
		for _, name := range e.Guard.RevealedTools() {
			revealed[name] = true
		}
	}
	out := map[string]bool{}
	for _, name := range e.Registry.List() {
		if tools.CoreToolName(name) || revealed[name] {
			continue
		}
		out[name] = true
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// buildNativeLoopMessages builds the initial conversation slice matching
// syncMemoryFromTree(ctx, 1): system prompt, active history (excluding the
// trailing user node just appended by RunTurn), and the current user message.
func (e *Engine) buildNativeLoopMessages(sysPrompt, currentUserContent string) []synth.ChatMessage {
	msgs := []synth.ChatMessage{{Role: "system", Content: sysPrompt}}
	if e.Tree != nil {
		nodes := e.Tree.ActiveContextPath()
		if len(nodes) > 0 {
			nodes = nodes[:len(nodes)-1]
		}
		opts := e.compactionOptions()
		verbatimTokens := e.compactionKeepBudget(opts)
		verbatimFrom := len(nodes)
		used := 0
		for i := len(nodes) - 1; i >= 0; i-- {
			cost := session.EstimateTokens(nodes[i].Content) + 8
			if verbatimFrom < len(nodes) && used+cost > verbatimTokens {
				break
			}
			used += cost
			verbatimFrom = i
		}
		for i, n := range nodes {
			role := n.Role
			content := n.Content
			switch role {
			case "user", "assistant":
				if i < verbatimFrom {
					content = foldAgedContent(content, 1200)
				}
			case "summary":
				role = "user"
				content = "<compacted-conversation-summary>\n" + content + "\n</compacted-conversation-summary>"
			default:
				continue
			}
			if strings.TrimSpace(content) == "" {
				continue
			}
			msgs = append(msgs, synth.ChatMessage{Role: role, Content: content})
		}
	}
	msgs = append(msgs, synth.ChatMessage{Role: "user", Content: currentUserContent})
	return msgs
}

// runNativeLoopAttempt drives one coding attempt directly against loopProvider
// through the single NativeToolStreamer contract:
//   - one StreamTurn call per model round carries text, reasoning, tool calls,
//     usage and cache telemetry (no Stream() + CallTools() fingerprint cache),
//   - ReasoningDelta events are forwarded to the turn's thought stream,
//   - runs contiguous read-only tool calls from one model round concurrently
//     (bounded, deterministic order, live call/progress events),
//   - keeps mutating, exec, interactive, and ApprovalAll calls strictly serial,
//   - records tool observations directly into handoff without reflection.
func (e *Engine) runNativeLoopAttempt(
	ctx context.Context,
	msg synth.Message,
	handoff *turnHandoffState,
	answerBuf *strings.Builder,
	finalBuf *strings.Builder,
	completeText *string,
	toolCalls *int,
	thoughts *thoughtStream,
	onToken func(string),
	onTool func(name, detail string),
) error {
	e.metaMu.RLock()
	provider := e.loopProvider
	sysPrompt := e.loopSysPrompt
	reg := e.Registry
	maxTurns := e.Cfg.MaxTurns
	model := e.Cfg.Model
	temp := e.Cfg.Temperature
	maxTokens := e.Cfg.MaxTokens
	thinking := e.Cfg.ThinkingEffort
	e.metaMu.RUnlock()

	if maxTurns <= 0 {
		maxTurns = config.DefaultMaxTurns
	}
	streamer := config.AsNativeToolStreamer(provider)
	if streamer == nil {
		return fmt.Errorf("native loop: provider does not support streaming")
	}
	messages := e.buildNativeLoopMessages(sysPrompt, msg.Content)
	sessionID := e.MemorySessionID()

	for round := 0; round < maxTurns; round++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if e.Cost != nil && e.Cost.CheckBudget() {
			return e.budgetExceededError(round, *toolCalls)
		}
		if round > 0 {
			if frame := e.takeSteeringFrame(); frame != "" {
				messages = append(messages, synth.ChatMessage{Role: "user", Content: frame})
			}
		}
		toolDefs := e.currentToolDefinitions()
		roundStart := time.Now()
		promptHash := sha256.Sum256([]byte(sysPrompt))
		roundBaseCtx, llmSpan := e.startTraceSpan(ctx, "llm.round", map[string]any{
			"model":              model,
			"temperature":        temp,
			"maxTokens":          maxTokens,
			"thinking":           string(thinking),
			"promptTemplateHash": hex.EncodeToString(promptHash[:16]),
			"toolCount":          len(toolDefs),
		})
		roundCtx, roundTel := config.WithStreamTelemetry(roundBaseCtx)
		toolRoundCtx := roundBaseCtx
		streamCtx, streamCancel := e.beginSteerableStream(roundCtx)
		streamCh, err := streamer.StreamTurn(config.WithToolCallDeltas(config.WithRequestTools(streamCtx, toolDefs), true), &config.TurnStreamRequest{
			Model:           model,
			Messages:        messages,
			Tools:           toolDefs,
			Temperature:     &temp,
			MaxTokens:       maxTokens,
			ThinkingEnabled: thinking != "" && thinking != config.ThinkingOff,
			DeferredTools:   e.anthropicDeferredToolsForRequest(),
		})
		if err != nil {
			llmSpan.Finish("error", err, map[string]any{"retries": roundTel.Snapshot().Retries})
			streamCanceled := streamCtx.Err() != nil
			e.endSteerableStream()
			streamCancel()
			if err := ctx.Err(); err != nil {
				return err
			}
			if e.consumeSteerInterrupt() || streamCanceled {
				messages = append(messages, synth.ChatMessage{
					Role:    "assistant",
					Content: interruptedAssistantContent(""),
				})
				finalBuf.Reset()
				if frame := e.takeSteeringFrame(); frame != "" {
					messages = append(messages, synth.ChatMessage{Role: "user", Content: frame})
				}
				continue
			}
			return err
		}
		var roundContent strings.Builder
		var roundUsage *synth.Usage
		var roundCache config.CacheStats
		var calls []synth.FunctionCall
		var roundErr error
		ttftMs := int64(-1)
		for ev := range streamCh {
			if ttftMs < 0 && (ev.ReasoningDelta != "" || ev.TextDelta != "" || ev.ToolCallDelta != nil) {
				ttftMs = time.Since(roundStart).Milliseconds()
			}
			if ev.ReasoningDelta != "" {
				e.emitNativeReasoning(thoughts, ev.ReasoningDelta)
			}
			if ev.ToolCallDelta != nil {
				e.emitToolEvent(ToolEvent{
					Phase:      "delta",
					ToolCallID: ev.ToolCallDelta.ID,
					Name:       ev.ToolCallDelta.Name,
					Detail:     ev.ToolCallDelta.ArgumentsDelta,
				})
			}
			if ev.TextDelta != "" {
				roundContent.WriteString(ev.TextDelta)
				answerBuf.WriteString(ev.TextDelta)
				finalBuf.WriteString(ev.TextDelta)
				if onToken != nil {
					onToken(ev.TextDelta)
				}
			}
			if ev.Usage != nil && (ev.Usage.PromptTokens > 0 || ev.Usage.CompletionTokens > 0 || ev.Usage.TotalTokens > 0) {
				u := *ev.Usage
				roundUsage = &u
			}
			if ev.Done {
				calls = ev.ToolCalls
				roundCache = ev.Cache
			}
			if ev.Error != "" && roundErr == nil {
				roundErr = fmt.Errorf("%s", ev.Error)
			}
		}
		streamCanceled := streamCtx.Err() != nil
		e.endSteerableStream()
		streamCancel()
		{
			snap := roundTel.Snapshot()
			spanErr := roundErr
			if spanErr == nil && streamCanceled {
				spanErr = context.Canceled
			}
			attrs := map[string]any{
				"ttftMs":              ttftMs,
				"attempts":            snap.Attempts,
				"retries":             snap.Retries,
				"retry429":            snap.Retry429,
				"retry5xx":            snap.Retry5xx,
				"backoffMs":           snap.BackoffMs,
				"requestId":           snap.RequestID,
				"responseModel":       snap.ResponseModel,
				"finishReason":        snap.FinishReason,
				"cacheReadTokens":     snap.CacheRead,
				"cacheCreationTokens": snap.CacheCreate,
				"cacheMissTokens":     snap.CacheMiss,
			}
			if roundUsage != nil {
				attrs["promptTokens"] = roundUsage.PromptTokens
				attrs["completionTokens"] = roundUsage.CompletionTokens
			}
			llmSpan.Finish("", spanErr, attrs)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if e.consumeSteerInterrupt() || streamCanceled {
			if e.Cost != nil && roundUsage != nil {
				_ = e.Cost.Record(model, sessionID, "forge", *roundUsage)
				e.recordBilling(roundBaseCtx, "forge", "", model, "", roundUsage, roundCache.CacheReadTokens, roundCache.CacheCreationTokens, false)
				if e.Cost.CheckBudget() {
					return e.budgetExceededError(round+1, *toolCalls)
				}
			}
			messages = append(messages, synth.ChatMessage{
				Role:    "assistant",
				Content: interruptedAssistantContent(roundContent.String()),
			})
			finalBuf.Reset()
			if frame := e.takeSteeringFrame(); frame != "" {
				messages = append(messages, synth.ChatMessage{Role: "user", Content: frame})
			}
			continue
		}
		if roundErr != nil {
			return roundErr
		}
		if e.Cost != nil && roundUsage != nil {
			_ = e.Cost.Record(model, sessionID, "forge", *roundUsage)
			e.recordBilling(roundBaseCtx, "forge", "", model, "", roundUsage, roundCache.CacheReadTokens, roundCache.CacheCreationTokens, false)
			if e.Cost.CheckBudget() {
				return e.budgetExceededError(round+1, *toolCalls)
			}
		}

		roundText := roundContent.String()
		if len(calls) == 0 {
			// A steering instruction queued before/during round 0 must not be
			// dropped when the model happens to answer without a tool call.
			if frame := e.takeSteeringFrame(); frame != "" {
				messages = append(messages,
					synth.ChatMessage{Role: "assistant", Content: roundText},
					synth.ChatMessage{Role: "user", Content: frame},
				)
				finalBuf.Reset()
				answerBuf.Reset()
				continue
			}
			e.checkpointProgressFromTurnHandoff(handoff)
			*completeText = strings.TrimSpace(roundText)
			return nil
		}

		normalizedCalls := make([]synth.FunctionCall, len(calls))
		for i, tc := range calls {
			if strings.TrimSpace(tc.ID) == "" {
				tc.ID = fmt.Sprintf("tc-%d-%d", round, i)
			}
			normalizedCalls[i] = tc
		}

		messages = append(messages, synth.ChatMessage{
			Role:      "assistant",
			Content:   roundText,
			ToolCalls: normalizedCalls,
		})
		finalBuf.Reset()

		results := e.executeNativeToolRound(toolRoundCtx, reg, normalizedCalls, onTool)
		for i, tc := range normalizedCalls {
			res := results[i]
			*toolCalls++
			handoff.recordToolExecution(tc.ID, tc.Name, tc.Arguments, res.Content, res.IsError)
			messages = append(messages, synth.ChatMessage{
				Role:        "tool",
				ToolCallID:  tc.ID,
				Content:     res.Content,
				IsToolError: res.IsError,
			})
		}
		// Drain only after the whole tool batch finishes so concurrent read-only
		// tools never race to consume the same steering instruction, and deliver
		// it as an independent user frame after every tool result.
		if frame := e.takeSteeringFrame(); frame != "" {
			messages = append(messages, synth.ChatMessage{Role: "user", Content: frame})
		}
		// Doom-loop escalation: repeated identical errors or repeated targets
		// advance the escalation/fallback chain and retry in a fresh attempt.
		if sig, detail := detectDoomLoop(messages); sig != "" {
			if e.escalateModel("doom-loop: " + detail) {
				return errEscalatedRetry
			}
		}
	}
	return fmt.Errorf("max turns exceeded (%d)", maxTurns)
}

func (e *Engine) executeNativeToolRound(ctx context.Context, reg *synth.ToolRegistry, calls []synth.FunctionCall, onTool func(name, detail string)) []*synth.ToolResult {
	results := make([]*synth.ToolResult, len(calls))
	execInner := func(execCtx context.Context, tc synth.FunctionCall) *synth.ToolResult {
		if reg == nil {
			return synth.NewToolErrorResult("unknown tool: " + tc.Name)
		}
		tool, ok := reg.Get(tc.Name)
		if !ok || tool == nil {
			return synth.NewToolErrorResult("unknown tool: " + tc.Name)
		}
		raw := json.RawMessage(tc.Arguments)
		if len(strings.TrimSpace(tc.Arguments)) == 0 {
			raw = json.RawMessage(`{}`)
		}
		res, err := tool.Execute(execCtx, raw)
		if err != nil {
			return synth.NewToolErrorResult(err.Error())
		}
		if res == nil {
			return synth.NewToolResult("")
		}
		return res
	}
	execOneWithCtx := func(execCtx context.Context, tc synth.FunctionCall) *synth.ToolResult {
		argsValid := json.Valid([]byte(strings.TrimSpace(tc.Arguments))) && strings.TrimSpace(tc.Arguments) != ""
		spanCtx, span := e.startTraceSpan(execCtx, "tool.exec", map[string]any{
			"tool":         tc.Name,
			"toolCallId":   tc.ID,
			"argsValid":    argsValid,
			"approvalMode": string(e.Cfg.Approval),
		})
		res := execInner(spanCtx, tc)
		status := ""
		var spanErr error
		if res != nil && res.IsError {
			status = "error"
			spanErr = fmt.Errorf("%s", res.Content)
		}
		if toolTimeoutIsUnknown(execCtx, tc.Name, res) {
			status = "unknown"
			if execCtx.Err() != nil {
				spanErr = execCtx.Err()
			} else if spanErr == nil {
				spanErr = fmt.Errorf("tool timed out; write outcome unknown")
			}
		}
		span.Finish(status, spanErr, map[string]any{
			"isError": res != nil && res.IsError,
		})
		return res
	}
	execOne := func(tc synth.FunctionCall) *synth.ToolResult {
		return execOneWithCtx(ctx, tc)
	}

	isParallel := func(tc synth.FunctionCall) bool {
		if reg == nil {
			return false
		}
		tool, ok := reg.Get(tc.Name)
		if !ok || tool == nil {
			return false
		}
		raw := json.RawMessage(tc.Arguments)
		if len(strings.TrimSpace(tc.Arguments)) == 0 {
			raw = json.RawMessage(`{}`)
		}
		return nativeParallelAllowed(tool, raw)
	}

	for i := 0; i < len(calls); {
		if !isParallel(calls[i]) {
			e.emitNativeCallStart(calls[i], onTool)
			if interruptibleTool(calls[i].Name) {
				toolCtx, cancel := e.beginCancellableTool(ctx)
				res := execOneWithCtx(toolCtx, calls[i])
				interrupted := e.consumeToolSteerInterrupt()
				e.endCancellableTool()
				cancel()
				if interrupted {
					prefix := steeringInterruptedLabel + "\n"
					if !strings.HasPrefix(res.Content, steeringInterruptedLabel) {
						res.Content = prefix + res.Content
					}
					res.IsError = true
				}
				results[i] = res
			} else {
				results[i] = execOne(calls[i])
			}
			e.emitNativeToolResult(calls[i], results[i], onTool)
			i++
			continue
		}
		j := i + 1
		for j < len(calls) && isParallel(calls[j]) {
			j++
		}
		if j-i == 1 {
			e.emitNativeCallStart(calls[i], onTool)
			results[i] = execOne(calls[i])
			e.emitNativeToolResult(calls[i], results[i], onTool)
			i = j
			continue
		}
		// Emit every call event before any goroutine starts so the UI shows
		// the whole parallel batch immediately instead of after wg.Wait().
		for idx := i; idx < j; idx++ {
			e.emitNativeCallStart(calls[idx], onTool)
		}
		sem := make(chan struct{}, maxNativeParallelTools)
		var wg sync.WaitGroup
		var progressMu sync.Mutex
		for idx := i; idx < j; idx++ {
			idx := idx
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				results[idx] = execOne(calls[idx])
				e.emitNativeProgress(calls[idx], results[idx], onTool, &progressMu)
			}()
		}
		wg.Wait()
		for idx := i; idx < j; idx++ {
			e.emitNativeToolResult(calls[idx], results[idx], onTool)
		}
		i = j
	}
	return results
}

// emitNativeCallStart publishes the "call" phase for one tool invocation:
// concise onTool callback, human-readable detail, then structured call event.
func (e *Engine) emitNativeCallStart(tc synth.FunctionCall, onTool func(name, detail string)) {
	if onTool != nil {
		onTool("call", tc.Name)
	}
	d := extractToolDetail(tc)
	if d != "" {
		e.emitToolDetail(tc.Name, d)
	}
	e.emitNativeCallEvent(tc, d)
}

// emitNativeToolResult publishes the "result" phase for one finished tool call.
func (e *Engine) emitNativeToolResult(tc synth.FunctionCall, res *synth.ToolResult, onTool func(name, detail string)) {
	if res == nil {
		res = synth.NewToolResult("")
	}
	if onTool != nil {
		onTool("result", res.Content)
	}
	e.emitNativeResultEvent(tc, res)
}

// emitNativeProgress notifies the UI as soon as one goroutine in a concurrent
// read-only batch finishes, serialized by mu so callbacks stay thread-safe.
func (e *Engine) emitNativeProgress(tc synth.FunctionCall, res *synth.ToolResult, onTool func(name, detail string), mu *sync.Mutex) {
	if res == nil {
		res = synth.NewToolResult("")
	}
	if mu != nil {
		mu.Lock()
		defer mu.Unlock()
	}
	if onTool != nil {
		onTool("progress", tc.Name)
	}
	e.emitToolEvent(ToolEvent{
		Phase:      "progress",
		ToolCallID: tc.ID,
		Name:       tc.Name,
		RawOutput:  res.Content,
		IsError:    res.IsError,
	})
}

// emitNativeReasoning forwards a first-class ReasoningDelta event to the turn's
// thought stream and mirrors it into the provider reasoning buffer for callers
// that still read ProviderReasoning(). Main-path native turns never install the
// engine-wide swapThoughtHandler hook.
func (e *Engine) emitNativeReasoning(thoughts *thoughtStream, delta string) {
	if delta == "" {
		return
	}
	if e != nil {
		e.thoughtMu.Lock()
		e.providerReasoning.WriteString(delta)
		e.thoughtMu.Unlock()
	}
	if thoughts != nil && thoughts.onThought != nil {
		thoughts.emit(delta)
		return
	}
	if thoughts != nil {
		thoughts.record(delta)
	}
	if e == nil {
		return
	}
	e.thoughtMu.Lock()
	handler := e.thoughtHandler
	e.thoughtMu.Unlock()
	if handler != nil {
		handler(delta)
	}
}

// emitNativeCallEvent emits the structured tool-call event for a native-loop
// call (parsed raw arguments, concise detail).
func (e *Engine) emitNativeCallEvent(tc synth.FunctionCall, detail string) {
	e.emitToolEvent(ToolEvent{
		Phase:      "call",
		ToolCallID: tc.ID,
		Name:       tc.Name,
		RawInput:   parseToolArgs(tc.Arguments),
		Detail:     detail,
	})
}

// emitNativeResultEvent emits the structured tool-result event for a
// native-loop call (raw result text, error flag).
func (e *Engine) emitNativeResultEvent(tc synth.FunctionCall, res *synth.ToolResult) {
	if res == nil {
		return
	}
	e.emitToolEvent(ToolEvent{
		Phase:      "result",
		ToolCallID: tc.ID,
		Name:       tc.Name,
		RawOutput:  res.Content,
		IsError:    res.IsError,
	})
}

func extractToolDetail(tc synth.FunctionCall) string {
	return toolDetailFromArgs(tc.Name, tc.Arguments)
}

// toolDetailFromArgs builds a concise one-line summary of a tool call
// (bash command or file path) from its raw JSON arguments.
func toolDetailFromArgs(name, arguments string) string {
	raw := strings.TrimSpace(arguments)
	if raw == "" {
		return ""
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return ""
	}
	getStr := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := args[k]; ok {
				if s, ok := v.(string); ok {
					if t := strings.TrimSpace(s); t != "" {
						return t
					}
				}
			}
		}
		return ""
	}
	clampRunes := func(s string, maxLen int) string {
		rs := []rune(s)
		if len(rs) <= maxLen {
			return s
		}
		return string(rs[:maxLen-1]) + "…"
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "bash", "shell", "run_command":
		cmd := getStr("command", "cmd")
		if cmd == "" {
			return ""
		}
		cmd = strings.ReplaceAll(cmd, "\r\n", "\n")
		cmd = strings.ReplaceAll(cmd, "\r", "\n")
		cmd = strings.Join(strings.Split(cmd, "\n"), " ; ")
		return clampRunes(cmd, 160)
	case "read_file", "edit_file", "write_file", "apply_patch", "multi_edit", "delete_file", "list_dir", "glob", "grep", "search_files":
		val := getStr("path", "file_path", "pattern", "dir")
		if val == "" {
			return ""
		}
		val = strings.ReplaceAll(val, "\r\n", " ")
		val = strings.ReplaceAll(val, "\n", " ")
		return clampRunes(val, 120)
	default:
		return ""
	}
}

// parseToolArgs decodes a tool call's raw JSON arguments into a map.
func parseToolArgs(raw string) map[string]any {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return nil
	}
	return args
}

// budgetExceededError renders the graceful-stop bill summary surfaced when the
// configured --max-cost-usd fuse trips.
func (e *Engine) budgetExceededError(rounds, toolCalls int) error {
	limit := 0.0
	if e != nil {
		limit = e.Cfg.MaxCostUSD
	}
	spent := 0.0
	calls := 0
	tokens := int64(0)
	if e != nil && e.Cost != nil {
		if sum := e.Cost.Summary(); sum != nil {
			spent = sum.TotalCostUSD
			calls = sum.CallCount
			tokens = sum.TotalTokens
		}
	}
	return fmt.Errorf("成本预算已熔断：已花费 $%.4f USD（上限 $%.4f USD），模型调用 %d 次 / %d tokens，已执行 %d 轮 / %d 次工具，已优雅停机",
		spent, limit, calls, tokens, rounds, toolCalls)
}

// toolTimeoutIsUnknown reports a mutating tool call whose deadline/cancel fired
// or whose error text says timeout: its side effect may or may not have landed,
// so the tool.exec span must be marked status "unknown" rather than ok/error.
func toolTimeoutIsUnknown(ctx context.Context, name string, res *synth.ToolResult) bool {
	switch name {
	case "write_file", "edit_file", "multi_edit", "apply_patch", "bash", "run_code", "lsp_rename", "lsp_code_action":
	default:
		return false
	}
	if ctx != nil && (ctx.Err() == context.DeadlineExceeded || ctx.Err() == context.Canceled) {
		return true
	}
	if res != nil {
		text := strings.ToLower(res.Content)
		if strings.Contains(text, "timed out") || strings.Contains(text, "timeout") || strings.Contains(text, "deadline exceeded") {
			return true
		}
	}
	return false
}
