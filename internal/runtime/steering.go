package runtime

import (
	"context"
	"strings"
)

const (
	userSteeringTag          = "user-steering"
	userSteeringInstruction  = "请立即根据用户最新纠偏指令调整后续步骤。"
	steeringInterruptedLabel = "[interrupted by user steering]"
)

// formatUserSteeringFrame wraps pending steering instructions as an
// independent user-role message frame for the next model round.
func formatUserSteeringFrame(steers []string) string {
	clean := make([]string, 0, len(steers))
	for _, s := range steers {
		if t := strings.TrimSpace(s); t != "" {
			clean = append(clean, t)
		}
	}
	if len(clean) == 0 {
		return ""
	}
	return "<" + userSteeringTag + ">\n" +
		strings.Join(clean, "\n---\n") +
		"\n</" + userSteeringTag + ">\n" +
		userSteeringInstruction
}

// takeSteeringFrame drains queued steering instructions and returns the
// independent user frame to append to the conversation, or "" when idle.
func (e *Engine) takeSteeringFrame() string {
	if e == nil {
		return ""
	}
	return formatUserSteeringFrame(e.DrainPendingSteer())
}

// beginSteerableStream derives a cancellable context for one model stream and
// exposes its cancel func so Engine.Steer can soft-preempt pure-text or
// long-reasoning generation. It is cleared before any tool batch executes.
func (e *Engine) beginSteerableStream(parent context.Context) (context.Context, context.CancelFunc) {
	streamCtx, cancel := context.WithCancel(parent)
	if e == nil {
		return streamCtx, cancel
	}
	e.steerMu.Lock()
	e.steerPending.Store(false)
	e.steerCancel = cancel
	e.steerMu.Unlock()
	return streamCtx, cancel
}

// endSteerableStream detaches the active stream cancel func so Steer calls
// during tool execution only queue messages instead of cancelling a stream.
func (e *Engine) endSteerableStream() {
	if e == nil {
		return
	}
	e.steerMu.Lock()
	e.steerCancel = nil
	e.steerMu.Unlock()
}

// consumeSteerInterrupt reports whether the current stream was soft-preempted
// by Steer and resets the pending flag for the next round.
func (e *Engine) consumeSteerInterrupt() bool {
	if e == nil {
		return false
	}
	return e.steerPending.Swap(false)
}

// interruptedAssistantContent keeps the already-emitted prefix and marks it as
// interrupted by user steering.
func interruptedAssistantContent(prefix string) string {
	if strings.TrimSpace(prefix) == "" {
		return steeringInterruptedLabel
	}
	if strings.HasSuffix(prefix, "\n") {
		return prefix + steeringInterruptedLabel
	}
	return prefix + "\n" + steeringInterruptedLabel
}

// InterruptToolAndSteer queues a user steering instruction and cancels an
// actively running serial bash tool so long commands yield promptly to mid-turn
// redirection. Engine.Steer keeps its non-preemptive tool-batch behavior.
func (e *Engine) InterruptToolAndSteer(msg string) {
	if e == nil || strings.TrimSpace(msg) == "" {
		return
	}
	if e.Guard != nil {
		e.Guard.PushSteer(msg)
	}
	e.toolCancelMu.Lock()
	cancel := e.toolCancel
	if cancel != nil {
		e.toolSteerInterrupted.Store(true)
	}
	e.toolCancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// interruptibleTool reports whether a long-running serial tool should be
// wrapped so InterruptToolAndSteer can cancel it immediately (bash, run_code,
// spawn_agent, web_fetch, browser_* and all MCP tools).
func interruptibleTool(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "bash" || n == "run_code" || n == "spawn_agent" || n == "web_fetch" {
		return true
	}
	return strings.HasPrefix(n, "browser_") || strings.HasPrefix(n, "mcp__")
}

// HasCancellableTool reports whether a long-running serial tool is currently
// running and can be canceled immediately by InterruptToolAndSteer.
func (e *Engine) HasCancellableTool() bool {
	if e == nil {
		return false
	}
	e.toolCancelMu.Lock()
	active := e.toolCancel != nil
	e.toolCancelMu.Unlock()
	return active
}

func (e *Engine) beginCancellableTool(parent context.Context) (context.Context, context.CancelFunc) {
	toolCtx, cancel := context.WithCancel(parent)
	if e == nil {
		return toolCtx, cancel
	}
	e.toolCancelMu.Lock()
	e.toolSteerInterrupted.Store(false)
	e.toolCancel = cancel
	e.toolCancelMu.Unlock()
	return toolCtx, cancel
}

func (e *Engine) endCancellableTool() {
	if e == nil {
		return
	}
	e.toolCancelMu.Lock()
	e.toolCancel = nil
	e.toolCancelMu.Unlock()
}

func (e *Engine) consumeToolSteerInterrupt() bool {
	if e == nil {
		return false
	}
	return e.toolSteerInterrupted.Swap(false)
}
