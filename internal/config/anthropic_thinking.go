package config

import (
	"strings"
	"sync"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// anthropicThinking carries one assistant thinking block as returned by the
// Anthropic Messages API. Interleaved thinking requires the exact thinking text
// plus its opaque signature to be replayed on the next tool-use round, else the
// API rejects the request. Synth's ChatMessage has no slot for either value, so
// the streaming layer stores them in a bridge keyed by the assistant message
// fingerprint and re-injects them while converting wire messages.
type anthropicThinking struct {
	Thinking  string
	Signature string
}

const maxStoredAnthropicThinking = 64

type anthropicThinkingBridge struct {
	mu    sync.Mutex
	byKey map[string]anthropicThinking
	order []string
}

func (b *anthropicThinkingBridge) store(key string, th anthropicThinking) {
	if key == "" || (th.Thinking == "" && th.Signature == "") {
		return
	}
	if len(th.Thinking) > maxStoredReasoningBytes {
		th.Thinking = th.Thinking[:maxStoredReasoningBytes]
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.byKey == nil {
		b.byKey = make(map[string]anthropicThinking)
	}
	if _, exists := b.byKey[key]; !exists {
		b.order = append(b.order, key)
	}
	b.byKey[key] = th
	for len(b.order) > maxStoredAnthropicThinking {
		oldest := b.order[0]
		b.order = b.order[1:]
		delete(b.byKey, oldest)
	}
}

func (b *anthropicThinkingBridge) lookup(key string) (anthropicThinking, bool) {
	if b == nil || key == "" {
		return anthropicThinking{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	th, ok := b.byKey[key]
	return th, ok
}

func (p *toolStreamProvider) storeAnthropicThinking(content string, calls []synth.FunctionCall, th anthropicThinking) {
	// A signature is mandatory for Anthropic to accept a replayed thinking
	// block; storing unsigned partials would only produce rejected requests.
	if strings.TrimSpace(th.Signature) == "" {
		return
	}
	p.p15Thinking.store(assistantReasoningFingerprint(content, calls), th)
}

func (p *nativeAnthropicProvider) storeAnthropicThinking(content string, calls []synth.FunctionCall, th anthropicThinking) {
	if strings.TrimSpace(th.Signature) == "" {
		return
	}
	p.thinking.store(assistantReasoningFingerprint(content, calls), th)
}

func (p *toolStreamProvider) anthropicThinkingLookup() func(string) (anthropicThinking, bool) {
	return p.p15Thinking.lookup
}

func (p *nativeAnthropicProvider) anthropicThinkingReplayEnabled() bool {
	// synth.Config carries the effort switches through Extra; only replay
	// thinking blocks when extended thinking is turned on for this provider.
	for _, key := range []string{"thinking_effort", "reasoning_effort"} {
		raw, ok := p.cfg.Extra[key].(string)
		if !ok || strings.TrimSpace(raw) == "" {
			continue
		}
		effort := strings.ToLower(strings.TrimSpace(raw))
		return effort != string(ThinkingOff)
	}
	return false
}
