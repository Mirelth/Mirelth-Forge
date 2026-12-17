package config

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"sync"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// ReasoningStrategy controls how provider reasoning_content / reasoning fields
// are surfaced as thought deltas and replayed on assistant tool-call messages.
//
//	off          ignore reasoning_content / reasoning completely
//	auto         parse and emit thoughts; replay reasoning_content only for
//	             DeepSeek-style thinking targets (interleaved thinking)
//	interleaved  parse, emit, and replay reasoning_content for every
//	             OpenAI-compatible provider within the active tool-call loop
type ReasoningStrategy string

const (
	ReasoningStrategyAuto        ReasoningStrategy = "auto"
	ReasoningStrategyInterleaved ReasoningStrategy = "interleaved"
	ReasoningStrategyOff         ReasoningStrategy = "off"
)

// ReasoningStreamProvider is implemented by OpenAI-compatible providers that
// surface streamed reasoning_content/reasoning deltas out of band. Synth v8's
// llm.Chunk has no reasoning slot, so the runtime subscribes through this hook.
type ReasoningStreamProvider interface {
	SetReasoningHandler(func(string))
}

func reasoningStrategyFromEnv() ReasoningStrategy {
	raw := strings.TrimSpace(os.Getenv("FORGE_REASONING_STRATEGY"))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("FORGE_REASONING_REPLAY"))
	}
	return parseReasoningStrategy(raw)
}

func parseReasoningStrategy(raw string) ReasoningStrategy {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return ReasoningStrategyAuto
	case "off", "0", "false", "no", "none", "disabled":
		return ReasoningStrategyOff
	case "interleaved", "on", "1", "true", "yes", "replay", "deepseek":
		return ReasoningStrategyInterleaved
	default:
		return ReasoningStrategyAuto
	}
}

const (
	maxStoredReasoningEntries = 64
	maxStoredReasoningBytes   = 256 << 10
)

// reasoningBridge holds the reasoning captured from provider streams keyed by
// the assistant message fingerprint that subsequent requests will carry. It
// also fans streamed deltas out to the runtime callback.
type reasoningBridge struct {
	mu            sync.Mutex
	byFingerprint map[string]string
	order         []string
	handler       func(string)
}

func (b *reasoningBridge) setHandler(fn func(string)) {
	b.mu.Lock()
	b.handler = fn
	b.mu.Unlock()
}

func (b *reasoningBridge) emit(delta string) {
	if delta == "" {
		return
	}
	b.mu.Lock()
	h := b.handler
	b.mu.Unlock()
	if h != nil {
		h(delta)
	}
}

func (b *reasoningBridge) store(fingerprint, reasoning string) {
	if fingerprint == "" || reasoning == "" {
		return
	}
	if len(reasoning) > maxStoredReasoningBytes {
		reasoning = reasoning[:maxStoredReasoningBytes]
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.byFingerprint == nil {
		b.byFingerprint = make(map[string]string)
	}
	if _, exists := b.byFingerprint[fingerprint]; !exists {
		b.order = append(b.order, fingerprint)
	}
	b.byFingerprint[fingerprint] = reasoning
	for len(b.order) > maxStoredReasoningEntries {
		oldest := b.order[0]
		b.order = b.order[1:]
		delete(b.byFingerprint, oldest)
	}
}

func (b *reasoningBridge) lookup(fingerprint string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.byFingerprint == nil {
		return ""
	}
	return b.byFingerprint[fingerprint]
}

// reasoningEnabled reports whether reasoning_content/reasoning should be
// parsed and emitted as thought deltas.
func (p *toolStreamProvider) reasoningEnabled() bool {
	return reasoningStrategyFromEnv() != ReasoningStrategyOff
}

// reasoningReplayEnabled reports whether reasoning_content should be sent back
// on assistant tool-call messages for the active provider/model.
func (p *toolStreamProvider) reasoningReplayEnabled() bool {
	switch reasoningStrategyFromEnv() {
	case ReasoningStrategyOff:
		return false
	case ReasoningStrategyInterleaved:
		return true
	}
	if strings.EqualFold(strings.TrimSpace(p.cfg.Provider), "deepseek") {
		return true
	}
	model := strings.ToLower(strings.TrimSpace(p.cfg.Model))
	return strings.Contains(model, "deepseek") ||
		strings.Contains(model, "reasoner") ||
		strings.Contains(model, "thinking")
}

// SetReasoningHandler registers the callback that receives streamed reasoning
// deltas from OpenAI-compatible providers.
func (p *toolStreamProvider) SetReasoningHandler(fn func(string)) {
	p.p15Reasoning.setHandler(fn)
}

// assistantReasoningFingerprint identifies an assistant message so replayed
// reasoning_content lines up with the exact message Synth sends on the next
// interleaved-thinking tool-call step.
func assistantReasoningFingerprint(content string, calls []synth.FunctionCall) string {
	h := sha256.New()
	h.Write([]byte(strings.TrimSpace(content)))
	h.Write([]byte{0})
	for _, tc := range calls {
		h.Write([]byte(tc.ID))
		h.Write([]byte{0})
		h.Write([]byte(tc.Name))
		h.Write([]byte{0})
		h.Write([]byte(tc.Arguments))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// openAIWireMessages renders the wire messages for a request, attaching
// reasoning_content to in-turn assistant tool-call messages when the replay
// strategy allows it.
func (p *toolStreamProvider) openAIWireMessages(msgs []synth.ChatMessage) []map[string]any {
	if !p.reasoningReplayEnabled() {
		return openAIMessages(msgs)
	}
	return openAIMessagesWithReasoning(msgs, func(content string, calls []synth.FunctionCall) string {
		return p.p15Reasoning.lookup(assistantReasoningFingerprint(content, calls))
	})
}

// openAIMessagesWithReasoning converts Synth messages into the OpenAI wire
// format and, when lookup is non-nil, replays reasoning_content onto assistant
// tool-call messages that belong to the current user turn. DeepSeek rejects
// reasoning_content on a new user turn, so messages at or before the last user
// message never carry it.
func openAIMessagesWithReasoning(msgs []synth.ChatMessage, lookup func(string, []synth.FunctionCall) string) []map[string]any {
	lastUser := -1
	for i, m := range msgs {
		if m.Role == "user" {
			lastUser = i
		}
	}
	out := make([]map[string]any, 0, len(msgs))
	for i, m := range msgs {
		switch m.Role {
		case "tool":
			out = append(out, map[string]any{
				"role":         "tool",
				"tool_call_id": m.ToolCallID,
				"content":      m.Content,
			})
		case "assistant":
			msg := map[string]any{"role": "assistant", "content": m.Content}
			if len(m.ToolCalls) > 0 {
				calls := make([]map[string]any, 0, len(m.ToolCalls))
				for _, tc := range m.ToolCalls {
					args := tc.Arguments
					if strings.TrimSpace(args) == "" {
						args = "{}"
					}
					calls = append(calls, map[string]any{
						"id":   tc.ID,
						"type": "function",
						"function": map[string]any{
							"name":      tc.Name,
							"arguments": args,
						},
					})
				}
				msg["tool_calls"] = calls
				if lookup != nil && i > lastUser {
					if r := lookup(m.Content, m.ToolCalls); r != "" {
						msg["reasoning_content"] = r
					}
				}
			}
			out = append(out, msg)
		case "system":
			out = append(out, map[string]any{"role": "system", "content": m.Content})
		default:
			out = append(out, map[string]any{"role": "user", "content": m.Content})
		}
	}
	return out
}

func (d openAIStreamDelta) reasoningText() string {
	if d.ReasoningContent != "" {
		return d.ReasoningContent
	}
	return d.Reasoning
}

func (r *openAINonStreamResponse) messageReasoning() string {
	if r == nil || len(r.Choices) == 0 {
		return ""
	}
	m := r.Choices[0].Message
	if m.ReasoningContent != "" {
		return m.ReasoningContent
	}
	return m.Reasoning
}
