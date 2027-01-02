package runtime

import (
	"strings"
	"sync"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// bindReasoningBridge subscribes to out-of-band reasoning deltas from an
// OpenAI-compatible provider. Synth v8's llm.Chunk has no reasoning slot, so
// providers surface reasoning_content/reasoning through the Forge-side
// ReasoningStreamProvider hook instead.
func (e *Engine) bindReasoningBridge(p synth.Provider) {
	if e == nil || p == nil {
		return
	}
	rp, ok := p.(config.ReasoningStreamProvider)
	if !ok {
		return
	}
	rp.SetReasoningHandler(e.recordProviderReasoning)
}

func (e *Engine) recordProviderReasoning(delta string) {
	if e == nil || delta == "" {
		return
	}
	e.thoughtMu.Lock()
	e.providerReasoning.WriteString(delta)
	handler := e.thoughtHandler
	e.thoughtMu.Unlock()
	if handler != nil {
		handler(delta)
	}
}

// SetThoughtHandler registers the callback that receives streamed provider
// reasoning deltas (thought events) as they arrive.
func (e *Engine) SetThoughtHandler(fn func(string)) {
	if e == nil {
		return
	}
	e.thoughtMu.Lock()
	e.thoughtHandler = fn
	e.thoughtMu.Unlock()
}

// ResetProviderReasoning clears the buffered provider reasoning for the turn
// about to run.
func (e *Engine) ResetProviderReasoning() {
	if e == nil {
		return
	}
	e.thoughtMu.Lock()
	e.providerReasoning.Reset()
	e.thoughtMu.Unlock()
}

// ProviderReasoning returns the reasoning_content/reasoning accumulated for the
// current turn.
func (e *Engine) ProviderReasoning() string {
	if e == nil {
		return ""
	}
	e.thoughtMu.Lock()
	defer e.thoughtMu.Unlock()
	return e.providerReasoning.String()
}

// TakeProviderReasoning returns and clears the buffered provider reasoning.
func (e *Engine) TakeProviderReasoning() string {
	if e == nil {
		return ""
	}
	e.thoughtMu.Lock()
	defer e.thoughtMu.Unlock()
	s := e.providerReasoning.String()
	e.providerReasoning.Reset()
	return s
}

// CacheMissTokens reports the provider's cumulative prompt-cache misses when
// the active provider exposes the hit/miss split (DeepSeek and OpenAI-derived).
func (e *Engine) CacheMissTokens() int {
	if e == nil {
		return 0
	}
	e.metaMu.RLock()
	provider := e.Provider
	e.metaMu.RUnlock()
	if pmp, ok := provider.(config.PromptCacheMissProvider); ok {
		return pmp.CacheMissTokens()
	}
	return 0
}

// thoughtStream serializes thought deltas for one RunTurn. Both Synth thought
// events and out-of-band provider reasoning_content deltas arrive while the
// turn is streaming, so the buffer and callback path are shared.
type thoughtStream struct {
	mu        sync.Mutex
	buf       strings.Builder
	onThought func(string)
}

func newThoughtStream(onThought func(string)) *thoughtStream {
	return &thoughtStream{onThought: onThought}
}

func (s *thoughtStream) emit(delta string) {
	if s == nil || delta == "" {
		return
	}
	s.mu.Lock()
	s.buf.WriteString(delta)
	cb := s.onThought
	s.mu.Unlock()
	if cb != nil {
		cb(delta)
	}
}

func (s *thoughtStream) record(delta string) {
	if s == nil || delta == "" {
		return
	}
	s.mu.Lock()
	s.buf.WriteString(delta)
	s.mu.Unlock()
}

func (s *thoughtStream) reset() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.buf.Reset()
	s.mu.Unlock()
}

func (s *thoughtStream) String() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// swapThoughtHandler replaces the engine-wide provider reasoning callback and
// returns the previous one so RunTurn can restore it when the turn ends.
func (e *Engine) swapThoughtHandler(fn func(string)) func(string) {
	if e == nil {
		return nil
	}
	e.thoughtMu.Lock()
	prev := e.thoughtHandler
	e.thoughtHandler = fn
	e.thoughtMu.Unlock()
	return prev
}
