package runtime

import (
	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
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
