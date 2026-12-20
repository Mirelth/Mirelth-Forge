package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"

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
	if e == nil || !nativeLoopEnabled() {
		return false
	}
	if e.Cfg.Provider == "demo" || e.Cfg.Provider == "mock" {
		return false
	}
	e.metaMu.RLock()
	lp := e.loopProvider
	built := e.builtAgent
	cur := e.Agent
	e.metaMu.RUnlock()
	return lp != nil && built != nil && built == cur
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

// runNativeLoopAttempt drives one coding attempt directly against loopProvider:
//   - scopes advertised tool definitions per request via context (supporting mid-turn tool_search),
//   - runs contiguous read-only tool calls from one model round concurrently (bounded, deterministic order),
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
	e.metaMu.RUnlock()

	if maxTurns <= 0 {
		maxTurns = config.DefaultMaxTurns
	}
	messages := e.buildNativeLoopMessages(sysPrompt, msg.Content)
	sessionID := e.MemorySessionID()

	for round := 0; round < maxTurns; round++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		toolDefs := e.currentToolDefinitions()
		reqCtx := config.WithRequestTools(ctx, toolDefs)

		compReq := &synth.CompletionRequest{
			Model:       model,
			Messages:    messages,
			Temperature: &temp,
			MaxTokens:   maxTokens,
		}
		streamCh, err := provider.Stream(reqCtx, compReq)
		if err != nil {
			return err
		}
		var roundContent strings.Builder
		var streamUsage *synth.Usage
		var roundErr error
		for c := range streamCh {
			if c.Error != "" {
				roundErr = fmt.Errorf("%s", c.Error)
				break
			}
			if c.Content != "" {
				roundContent.WriteString(c.Content)
				answerBuf.WriteString(c.Content)
				finalBuf.WriteString(c.Content)
				if onToken != nil {
					onToken(c.Content)
				}
			}
			if c.Usage != nil && (c.Usage.PromptTokens > 0 || c.Usage.CompletionTokens > 0 || c.Usage.TotalTokens > 0) {
				u := *c.Usage
				streamUsage = &u
			}
		}
		if roundErr != nil {
			return roundErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		var calls []synth.FunctionCall
		var callUsage *synth.Usage
		roundText := roundContent.String()
		if len(toolDefs) > 0 {
			resp, cerr := provider.CallTools(reqCtx, &synth.ToolCallRequest{
				Model:    model,
				Messages: messages,
				Tools:    toolDefs,
			})
			if cerr != nil {
				return cerr
			}
			if resp != nil {
				calls = resp.ToolCalls
				if roundContent.Len() == 0 && resp.Content != "" {
					roundText = resp.Content
					answerBuf.WriteString(resp.Content)
					finalBuf.WriteString(resp.Content)
					if onToken != nil {
						onToken(resp.Content)
					}
				}
				if resp.Usage.PromptTokens > 0 || resp.Usage.CompletionTokens > 0 || resp.Usage.TotalTokens > 0 {
					u := resp.Usage
					callUsage = &u
				}
			}
		}

		if e.Cost != nil {
			if streamUsage != nil {
				_ = e.Cost.Record(model, sessionID, "forge", *streamUsage)
			} else if callUsage != nil {
				_ = e.Cost.Record(model, sessionID, "forge", *callUsage)
			}
		}

		if len(calls) == 0 {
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

		results := e.executeNativeToolRound(ctx, reg, normalizedCalls, onTool)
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
	}
	return fmt.Errorf("max turns exceeded (%d)", maxTurns)
}

func (e *Engine) executeNativeToolRound(ctx context.Context, reg *synth.ToolRegistry, calls []synth.FunctionCall, onTool func(name, detail string)) []*synth.ToolResult {
	results := make([]*synth.ToolResult, len(calls))
	execOne := func(tc synth.FunctionCall) *synth.ToolResult {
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
		res, err := tool.Execute(ctx, raw)
		if err != nil {
			return synth.NewToolErrorResult(err.Error())
		}
		if res == nil {
			return synth.NewToolResult("")
		}
		return res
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
			if onTool != nil {
				onTool("call", calls[i].Name)
			}
			if d := extractToolDetail(calls[i]); d != "" {
				e.emitToolDetail(calls[i].Name, d)
			}
			results[i] = execOne(calls[i])
			if onTool != nil {
				onTool("result", results[i].Content)
			}
			i++
			continue
		}
		j := i + 1
		for j < len(calls) && isParallel(calls[j]) {
			j++
		}
		if j-i == 1 {
			if onTool != nil {
				onTool("call", calls[i].Name)
			}
			if d := extractToolDetail(calls[i]); d != "" {
				e.emitToolDetail(calls[i].Name, d)
			}
			results[i] = execOne(calls[i])
			if onTool != nil {
				onTool("result", results[i].Content)
			}
			i = j
			continue
		}
		sem := make(chan struct{}, maxNativeParallelTools)
		var wg sync.WaitGroup
		for idx := i; idx < j; idx++ {
			idx := idx
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				results[idx] = execOne(calls[idx])
			}()
		}
		wg.Wait()
		if onTool != nil {
			for idx := i; idx < j; idx++ {
				onTool("call", calls[idx].Name)
				if d := extractToolDetail(calls[idx]); d != "" {
					e.emitToolDetail(calls[idx].Name, d)
				}
				onTool("result", results[idx].Content)
			}
		}
		i = j
	}
	return results
}

func extractToolDetail(tc synth.FunctionCall) string {
	raw := strings.TrimSpace(tc.Arguments)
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
	switch strings.ToLower(strings.TrimSpace(tc.Name)) {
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
