package config

// Single-request tool calls.
//
// Synth v8's Provider interface cannot carry tool_call deltas on a stream
// (llm.Chunk has no tool_calls field), so the agent streams the text once and
// then issues a second non-streaming CallTools request — on every tool-enabled
// turn, even when the model never calls a tool.
//
// This wrapper removes that second request without forking Synth: the first
// stream is sent with the tool schemas attached, tool_call deltas are captured,
// and the immediately following CallTools for the same conversation is answered
// from that captured result. Anthropic and OpenAI-compatible providers are
// streamed over native SSE; other protocols fall back to a single non-streaming
// CallTools call whose content is re-emitted as a stream.
//
// Set FORGE_STREAM_TOOLS=0 to restore the legacy two-request behaviour.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// toolCallDelta is one incremental tool-call fragment from a provider stream.
type toolCallDelta struct {
	Index     int
	ID        string
	Name      string
	Arguments string
}

// toolStreamEvent is the protocol-neutral event produced by the streaming
// clients in this package.
type toolStreamEvent struct {
	Content string
	// Reasoning carries reasoning_content/reasoning deltas from thinking models.
	Reasoning string
	Calls     []toolCallDelta
	Usage     *synth.Usage
	// CacheReadTokens, CacheCreationTokens and CacheMissTokens carry provider
	// prompt-cache telemetry from the final usage frame.
	CacheReadTokens     int
	CacheCreationTokens int
	CacheMissTokens     int
	Done                bool
	Error               string
	// Permanent marks an in-stream error that retrying or a non-streaming
	// fallback cannot fix (bad request, auth failure, content policy...).
	Permanent bool
}

// toolStreamEventHasData reports whether one protocol event carries
// user-visible payload. Reasoning deltas count only while reasoning emission is
// enabled so buffered retry classification and the live forwarders agree on
// reasoning-only streams when FORGE_REASONING_STRATEGY=off.
func toolStreamEventHasData(ev toolStreamEvent) bool {
	if ev.Content != "" || len(ev.Calls) > 0 {
		return true
	}
	return ev.Reasoning != "" && reasoningStrategyFromEnv() != ReasoningStrategyOff
}

// toolCallAccumulator merges deltas by index, mirroring the OpenAI streaming
// contract (first fragment carries id/name, later fragments append arguments).
type toolCallAccumulator struct {
	byIndex map[int]*synth.FunctionCall
	calls   []*synth.FunctionCall
}

func newToolCallAccumulator() *toolCallAccumulator {
	return &toolCallAccumulator{byIndex: map[int]*synth.FunctionCall{}}
}

func (a *toolCallAccumulator) add(d toolCallDelta) {
	call, ok := a.byIndex[d.Index]
	if !ok || (d.ID != "" && call.ID != "" && d.ID != call.ID) {
		call = &synth.FunctionCall{}
		a.calls = append(a.calls, call)
		a.byIndex[d.Index] = call
	}
	if d.ID != "" {
		call.ID = d.ID
	}
	if d.Name != "" {
		call.Name = d.Name
	}
	call.Arguments += d.Arguments
}

func (a *toolCallAccumulator) result() []synth.FunctionCall {
	out := make([]synth.FunctionCall, 0, len(a.calls))
	for _, c := range a.calls {
		if c != nil {
			out = append(out, *c)
		}
	}
	return out
}

type cachedToolResult struct {
	key  string
	resp *synth.ToolCallResponse
}

const maxCachedToolResults = 32

type requestToolsCtxKey struct{}

// WithRequestTools binds tool definitions to ctx so concurrent callers sharing
// one toolStreamProvider (main agent, verifier, parallel subagents) never leak
// or clobber each other's tool schemas.
func WithRequestTools(ctx context.Context, defs []synth.ToolDefinition) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	cp := append([]synth.ToolDefinition(nil), defs...)
	return context.WithValue(ctx, requestToolsCtxKey{}, cp)
}

func requestToolsFromContext(ctx context.Context) ([]synth.ToolDefinition, bool) {
	if ctx == nil {
		return nil, false
	}
	defs, ok := ctx.Value(requestToolsCtxKey{}).([]synth.ToolDefinition)
	return defs, ok
}

// ScopedToolProvider decorates base so every Complete/Stream/CallTools call
// carries defs via context, avoiding mutation of shared provider tool state.
func ScopedToolProvider(base synth.Provider, defs []synth.ToolDefinition) synth.Provider {
	if base == nil {
		return nil
	}
	cp := append([]synth.ToolDefinition(nil), defs...)
	return &scopedToolProvider{Provider: base, defs: cp}
}

type scopedToolProvider struct {
	synth.Provider
	defs []synth.ToolDefinition
}

func (s *scopedToolProvider) Complete(ctx context.Context, req *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return s.Provider.Complete(WithRequestTools(ctx, s.defs), req)
}

func (s *scopedToolProvider) Stream(ctx context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	return s.Provider.Stream(WithRequestTools(ctx, s.defs), req)
}

func (s *scopedToolProvider) CallTools(ctx context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	sctx := WithRequestTools(ctx, s.defs)
	if req != nil && len(req.Tools) == 0 && len(s.defs) > 0 {
		cp := *req
		cp.Tools = append([]synth.ToolDefinition(nil), s.defs...)
		req = &cp
	}
	return s.Provider.CallTools(sctx, req)
}

func (s *scopedToolProvider) CacheStats() CacheStats {
	if csp, ok := s.Provider.(CacheStatsProvider); ok {
		return csp.CacheStats()
	}
	return CacheStats{}
}

func (s *scopedToolProvider) CacheMissTokens() int {
	if pmp, ok := s.Provider.(PromptCacheMissProvider); ok {
		return pmp.CacheMissTokens()
	}
	return 0
}

func (s *scopedToolProvider) SetReasoningHandler(fn func(string)) {
	if rsp, ok := s.Provider.(ReasoningStreamProvider); ok {
		rsp.SetReasoningHandler(fn)
	}
}

// StreamTurn forwards the single-stream turn to the wrapped provider (or its
// legacy adapter) with the scoped tool definitions attached.
func (s *scopedToolProvider) StreamTurn(ctx context.Context, req *TurnStreamRequest) (<-chan TurnStreamEvent, error) {
	if req == nil {
		return nil, fmt.Errorf("config: nil TurnStreamRequest")
	}
	cp := *req
	if len(cp.Tools) == 0 && len(s.defs) > 0 {
		cp.Tools = append([]synth.ToolDefinition(nil), s.defs...)
	}
	streamer := AsNativeToolStreamer(s.Provider)
	if streamer == nil {
		return nil, fmt.Errorf("config: nil provider")
	}
	return streamer.StreamTurn(WithRequestTools(ctx, cp.Tools), &cp)
}

// toolStreamProvider decorates any Synth provider with the single-request
// behaviour described above.
type toolStreamProvider struct {
	synth.Provider
	cfg Config
	// streamSource is the unwrapped provider used for delegated Stream calls
	// when available. ResilientProvider.Stream has its own fixed stream retry
	// loop; calling the raw provider lets Forge's retrySynthStream own the
	// single FORGE_STREAM_RETRIES budget.
	streamSource synth.Provider

	mu         sync.Mutex
	tools      []synth.ToolDefinition
	cached     map[string]*cachedToolResult
	cacheOrder []string

	cacheMu     sync.Mutex
	cacheRead   int
	cacheCreate int
	cacheMiss   int

	p15Reasoning reasoningBridge
	p15Thinking  anthropicThinkingBridge
}

func newToolStreamProvider(base synth.Provider, cfg Config) synth.Provider {
	return &toolStreamProvider{
		Provider: base,
		cfg:      cfg,
		cached:   make(map[string]*cachedToolResult),
	}
}

// SetToolDefinitions publishes the tool schemas the agent is about to use. The
// engine refreshes this whenever it rebuilds the agent (mode/agent/toolkit
// changes).
func (p *toolStreamProvider) SetToolDefinitions(defs []synth.ToolDefinition) {
	p.mu.Lock()
	p.tools = append([]synth.ToolDefinition(nil), defs...)
	p.mu.Unlock()
}

func (p *toolStreamProvider) currentTools() []synth.ToolDefinition {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tools
}

// requestModel resolves the model for one request, falling back to the
// provider configuration when the request carries none.
func (p *toolStreamProvider) requestModel(req *synth.CompletionRequest) string {
	if req != nil && strings.TrimSpace(req.Model) != "" {
		return req.Model
	}
	return p.cfg.Model
}

// requestMaxTokens resolves the per-request max_tokens override.
func (p *toolStreamProvider) requestMaxTokens(req *synth.CompletionRequest) int {
	if req != nil && req.MaxTokens > 0 {
		return req.MaxTokens
	}
	return p.cfg.MaxTokens
}

// requestTemperature resolves the per-request sampling temperature override.
func (p *toolStreamProvider) requestTemperature(req *synth.CompletionRequest) float64 {
	if req != nil && req.Temperature != nil {
		return *req.Temperature
	}
	return p.cfg.Temperature
}

// modelRejectsTemperature reports whether the model is a reasoning model that
// rejects an explicit temperature parameter (OpenAI o1/o3/o4 family).
func modelRejectsTemperature(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	for _, prefix := range []string{"o1", "o3", "o4"} {
		if m == prefix || strings.HasPrefix(m, prefix+"-") {
			return true
		}
	}
	return false
}

// effectiveReasoningEffort resolves reasoning_effort for a request. Legacy
// Stream calls keep using the configured effort; TurnStreamRequest explicitly
// disables it when ThinkingEnabled is false.
func (p *toolStreamProvider) effectiveReasoningEffort(ctx context.Context) string {
	if req := turnStreamRequestFromContext(ctx); req != nil && !req.ThinkingEnabled {
		return ""
	}
	return string(p.cfg.ThinkingEffort)
}

func (p *toolStreamProvider) storeCached(key string, resp *synth.ToolCallResponse) {
	if resp == nil || key == "" {
		return
	}
	cp := *resp
	// The stream already reported usage; reporting it again from the synthetic
	// CallTools would double-count it in the agent's accounting.
	cp.Usage = synth.Usage{}
	p.mu.Lock()
	if p.cached == nil {
		p.cached = make(map[string]*cachedToolResult)
	}
	if _, exists := p.cached[key]; !exists {
		p.cacheOrder = append(p.cacheOrder, key)
	}
	p.cached[key] = &cachedToolResult{key: key, resp: &cp}
	for len(p.cacheOrder) > maxCachedToolResults {
		oldest := p.cacheOrder[0]
		p.cacheOrder = p.cacheOrder[1:]
		delete(p.cached, oldest)
	}
	p.mu.Unlock()
}

func (p *toolStreamProvider) takeCached(key string) *synth.ToolCallResponse {
	if key == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if entry, ok := p.cached[key]; ok && entry != nil {
		delete(p.cached, key)
		for i, k := range p.cacheOrder {
			if k == key {
				p.cacheOrder = append(p.cacheOrder[:i], p.cacheOrder[i+1:]...)
				break
			}
		}
		return entry.resp
	}
	return nil
}

// Stream streams a turn with tools attached and caches the resulting tool calls
// for the CallTools call that follows.
func (p *toolStreamProvider) Stream(ctx context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	if req != nil {
		if err := p.cfg.checkOutboundBlock(req.Messages); err != nil {
			return nil, err
		}
	}
	req = p.redactCompletionRequest(req)
	var tools []synth.ToolDefinition
	if scoped, ok := requestToolsFromContext(ctx); ok {
		tools = scoped
	} else {
		tools = p.currentTools()
	}
	if len(tools) == 0 || !p.streamToolsEnabled() {
		return p.streamDelegated(ctx, req, tools)
	}

	key := requestFingerprint(req.Messages, tools)
	switch streamToolsProtocol(p.cfg) {
	case "anthropic":
		return p.streamAnthropicTools(ctx, req, tools, key)
	case "vertex":
		return p.streamVertexTools(ctx, req, tools, key)
	case "openai", "azure":
		return p.streamOpenAITools(ctx, req, tools, key)
	default:
		if strings.EqualFold(strings.TrimSpace(p.cfg.Provider), "gemini") && MessagesHaveToolImages(req.Messages) {
			return p.streamGeminiNativeTools(ctx, req, tools, key)
		}
		return p.streamSyntheticTools(ctx, req, tools, key)
	}
}

// streamDelegated wraps the provider-level Stream path (no tools or tool
// streaming disabled) with the same mid-stream retry and non-streaming
// fallback used by the native tool streams. OpenAI/Anthropic compatible
// providers are streamed through Forge's own SSE parsers so a truncated
// response (missing [DONE]/message_stop or a read error) is detected even when
// the wrapped provider would report it as a successful short answer. Protocols
// without a Forge-native parser use a non-streaming Complete request replayed
// as chunks, since Synth's streaming providers collapse scanner errors into a
// Done chunk.
func (p *toolStreamProvider) streamDelegated(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition) (<-chan synth.Chunk, error) {
	key := ""
	if len(tools) > 0 {
		key = requestFingerprint(req.Messages, tools)
	}
	if p.delegatedSSEProtocol() != "" {
		open := func(budget *streamBudget) (<-chan toolStreamEvent, error) {
			return p.openDelegatedSSE(ctx, req, budget)
		}
		if useLiveStream(ctx) {
			return p.liveEventStream(ctx, req, tools, key, false, open), nil
		}
		events, err := streamWithRetry(ctx, open)
		if err == nil {
			return p.forwardDelegatedEvents(ctx, events), nil
		}
		if ctx.Err() != nil || !streamErrorFallbackAllowed(err) {
			return errorChunkStream(err), nil
		}
		return p.fallbackStream(ctx, req, tools, key, err), nil
	}
	if p.cfg.Provider == "demo" || p.cfg.Provider == "mock" {
		streamProvider := p.Provider
		if p.streamSource != nil {
			streamProvider = p.streamSource
		}
		chunks, err := retrySynthStream(ctx, func() (<-chan synth.Chunk, error) {
			return streamProvider.Stream(ctx, req)
		})
		if err == nil {
			return bufferedSynthChunks(chunks), nil
		}
		if ctx.Err() != nil || !streamErrorFallbackAllowed(err) {
			return errorChunkStream(err), nil
		}
		return p.fallbackStream(ctx, req, tools, key, err), nil
	}
	return p.streamDelegatedComplete(ctx, req, tools, key), nil
}

// streamDelegatedComplete serves a delegated turn with one non-streaming
// Complete request (retried within FORGE_STREAM_RETRIES) and replays the
// response as Synth chunks. A complete HTTP response cannot end in a silent
// truncation, and transient failures are retried before surfacing an error.
func (p *toolStreamProvider) streamDelegatedComplete(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, key string) <-chan synth.Chunk {
	completeProvider := p.Provider
	if p.streamSource != nil {
		completeProvider = p.streamSource
	}
	if strings.EqualFold(strings.TrimSpace(p.cfg.Provider), "gemini") && MessagesHaveToolImages(req.Messages) {
		resp, err := retrySynthComplete(ctx, func() (*synth.CompletionResponse, error) {
			out, gerr := p.geminiNativeCallBudget(ctx, req.Messages, nil, req.MaxTokens, newStreamBudget(1))
			if gerr != nil {
				return nil, gerr
			}
			return &synth.CompletionResponse{Content: out.Content, Usage: out.Usage}, nil
		})
		if err == nil {
			return streamToolResponse(ctx, &synth.ToolCallResponse{Content: resp.Content, Usage: resp.Usage})
		}
		if ctx.Err() != nil || !streamErrorFallbackAllowed(err) {
			return errorChunkStream(err)
		}
		if len(tools) > 0 {
			return p.fallbackStream(ctx, req, tools, key, err)
		}
		return errorChunkStream(err)
	}
	resp, err := retrySynthComplete(ctx, func() (*synth.CompletionResponse, error) {
		return completeProvider.Complete(ctx, req)
	})
	if err == nil {
		return streamToolResponse(ctx, &synth.ToolCallResponse{Content: resp.Content, Usage: resp.Usage})
	}
	if ctx.Err() != nil || !streamErrorFallbackAllowed(err) {
		return errorChunkStream(err)
	}
	if len(tools) > 0 {
		// With FORGE_STREAM_TOOLS=0 and tools advertised, the legacy flow still
		// needs the tool-enabled non-streaming request as a last resort.
		return p.fallbackStream(ctx, req, tools, key, err)
	}
	return errorChunkStream(err)
}

// delegatedSSEProtocol reports whether delegated streams for this endpoint can
// use Forge's native SSE clients. Protocols without a Forge SSE implementation
// use a non-streaming Complete replay (or the Synth provider stream for local
// demo/mock providers).
func (p *toolStreamProvider) delegatedSSEProtocol() string {
	if p.cfg.Provider == "demo" || p.cfg.Provider == "mock" {
		return ""
	}
	switch proto := streamToolsProtocol(p.cfg); proto {
	case "openai", "azure", "anthropic":
		return proto
	}
	return ""
}

func (p *toolStreamProvider) openDelegatedSSE(ctx context.Context, req *synth.CompletionRequest, budget *streamBudget) (<-chan toolStreamEvent, error) {
	if p.delegatedSSEProtocol() == "anthropic" {
		return p.openAnthropicTools(ctx, req, nil, budget)
	}
	return p.openOpenAITools(ctx, req, nil, budget)
}

// forwardDelegatedEvents converts delegated SSE events into Synth chunks.
// Delegated calls carry no tool schemas, so nothing is cached for CallTools.
func (p *toolStreamProvider) forwardDelegatedEvents(ctx context.Context, events []toolStreamEvent) <-chan synth.Chunk {
	ch := make(chan synth.Chunk, 64)
	go func() {
		defer close(ch)
		var usage synth.Usage
		gotUsage := false
		send := func(c synth.Chunk) bool {
			select {
			case ch <- c:
				return true
			case <-ctx.Done():
				return false
			}
		}
		for _, ev := range events {
			if ev.Content != "" {
				if !send(synth.Chunk{Content: ev.Content}) {
					return
				}
			}
			if ev.Reasoning != "" && p.reasoningEnabled() {
				p.p15Reasoning.emit(ev.Reasoning)
			}
			if ev.Usage != nil {
				usage = *ev.Usage
				gotUsage = true
			}
			if ev.Error != "" {
				_ = send(synth.Chunk{Error: ev.Error})
				return
			}
			if ev.Done {
				var usagePtr *synth.Usage
				if gotUsage {
					usagePtr = &usage
				}
				_ = send(synth.Chunk{Done: true, Usage: usagePtr})
				return
			}
		}
	}()
	return ch
}

func bufferedSynthChunks(chunks []synth.Chunk) <-chan synth.Chunk {
	ch := make(chan synth.Chunk, len(chunks))
	for _, c := range chunks {
		ch <- c
	}
	close(ch)
	return ch
}

// resilientToolStream runs a native SSE tool stream with mid-stream retries
// and falls back to a single non-streaming Complete/CallTools request when the
// streaming turn still fails transiently.
func (p *toolStreamProvider) resilientToolStream(
	ctx context.Context,
	req *synth.CompletionRequest,
	tools []synth.ToolDefinition,
	key string,
	open func(*streamBudget) (<-chan toolStreamEvent, error),
) <-chan synth.Chunk {
	if useLiveStream(ctx) {
		return p.liveEventStream(ctx, req, tools, key, true, open)
	}
	events, err := streamWithRetry(ctx, open)
	if err == nil {
		return p.forwardEvents(ctx, events, key)
	}
	if ctx.Err() != nil || !streamErrorFallbackAllowed(err) {
		return errorChunkStream(err)
	}
	return p.fallbackStream(ctx, req, tools, key, err)
}

// liveEventStream forwards content and reasoning deltas immediately as SSE
// frames arrive. Transparent retries and non-streaming fallbacks only occur
// before any visible token has been emitted, preserving real-time TTFT while
// preventing duplicated partial output.
func (p *toolStreamProvider) liveEventStream(
	ctx context.Context,
	req *synth.CompletionRequest,
	tools []synth.ToolDefinition,
	key string,
	cacheCalls bool,
	open func(*streamBudget) (<-chan toolStreamEvent, error),
) <-chan synth.Chunk {
	ch := make(chan synth.Chunk, 64)
	go func() {
		defer close(ch)
		send := func(c synth.Chunk) bool {
			select {
			case ch <- c:
				return true
			case <-ctx.Done():
				return false
			}
		}
		budget := newStreamBudget(streamRetryAttempts())
		var lastErr error
		backoff := 0
		emittedVisible := false

		for budget.remaining() {
			if err := ctx.Err(); err != nil {
				_ = send(synth.Chunk{Error: err.Error()})
				return
			}
			events, err := open(budget)
			if err != nil {
				if ctx.Err() != nil {
					_ = send(synth.Chunk{Error: ctx.Err().Error()})
					return
				}
				lastErr = err
				break
			}

			acc := newToolCallAccumulator()
			var content strings.Builder
			var reasoning strings.Builder
			var usage synth.Usage
			gotUsage := false
			hasData := false
			var attemptErr error
			retryable := false
			permanent := false
			finished := false

			for {
				select {
				case <-ctx.Done():
					_ = send(synth.Chunk{Error: ctx.Err().Error()})
					return
				case ev, ok := <-events:
					if !ok {
						if hasData {
							attemptErr = fmt.Errorf("%w: missing completion marker", errStreamTruncated)
							retryable = !emittedVisible
						} else {
							attemptErr = errEmptyStream
							retryable = true
						}
						finished = true
						break
					}
					if toolStreamEventHasData(ev) {
						hasData = true
					}
					if ev.Content != "" {
						emittedVisible = true
						content.WriteString(ev.Content)
						if !send(synth.Chunk{Content: ev.Content}) {
							return
						}
					}
					if ev.Reasoning != "" && p.reasoningEnabled() {
						emittedVisible = true
						reasoning.WriteString(ev.Reasoning)
						p.p15Reasoning.emit(ev.Reasoning)
					}
					if cacheCalls {
						for _, d := range ev.Calls {
							acc.add(d)
						}
					}
					if ev.Usage != nil {
						usage = *ev.Usage
						gotUsage = true
					}
					if ev.Error != "" {
						attemptErr = fmt.Errorf("%s", ev.Error)
						permanent = ev.Permanent || permanentStreamErrorText(ev.Error)
						retryable = !permanent && !isIdleStreamError(attemptErr) && !emittedVisible
						finished = true
						break
					}
					if ev.Done {
						if !hasData {
							attemptErr = errEmptyStream
							retryable = true
							finished = true
							break
						}
						if cacheCalls {
							calls := acc.result()
							if p.reasoningReplayEnabled() && reasoning.Len() > 0 {
								p.p15Reasoning.store(assistantReasoningFingerprint(content.String(), calls), reasoning.String())
							}
							p.storeCached(key, &synth.ToolCallResponse{
								Content:   content.String(),
								ToolCalls: calls,
							})
						}
						var usagePtr *synth.Usage
						if gotUsage {
							usagePtr = &usage
						}
						_ = send(synth.Chunk{Done: true, Usage: usagePtr})
						return
					}
				}
				if finished {
					break
				}
			}

			if attemptErr == nil {
				continue
			}
			lastErr = attemptErr
			if emittedVisible || !retryable {
				if emittedVisible {
					_ = send(synth.Chunk{Error: attemptErr.Error()})
					return
				}
				if permanent {
					lastErr = &permanentStreamError{err: attemptErr}
				}
				break
			}
			if !budget.remaining() {
				break
			}
			if !sleepCtx(ctx, streamBackoff(backoff)) {
				if cerr := ctx.Err(); cerr != nil {
					_ = send(synth.Chunk{Error: cerr.Error()})
				}
				return
			}
			backoff++
		}

		if lastErr == nil {
			lastErr = errEmptyStream
		}
		if ctx.Err() != nil {
			_ = send(synth.Chunk{Error: ctx.Err().Error()})
			return
		}
		if !emittedVisible && streamErrorFallbackAllowed(lastErr) {
			fb := p.fallbackStream(ctx, req, tools, key, lastErr)
			for c := range fb {
				if !send(c) {
					return
				}
			}
			return
		}
		_ = send(synth.Chunk{Error: lastErr.Error()})
	}()
	return ch
}

// fallbackStream completes the current turn with one non-streaming request.
// It caches the result under the same conversation fingerprint so the Agent's
// subsequent CallTools call is served from cache instead of issuing a second
// request, and emits clean full content so partial stream output is never
// duplicated.
func (p *toolStreamProvider) fallbackStream(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, key string, cause error) <-chan synth.Chunk {
	resp, err := p.callNonStreaming(ctx, req, tools)
	if err != nil {
		if ctx.Err() != nil {
			return errorChunkStream(ctx.Err())
		}
		return errorChunkStream(fmt.Errorf("%w; non-streaming fallback failed: %v", cause, err))
	}
	if resp == nil || (resp.Content == "" && len(resp.ToolCalls) == 0) {
		return errorChunkStream(fmt.Errorf("%w; non-streaming fallback ended without content or tool calls", cause))
	}
	if len(tools) > 0 {
		p.storeCached(key, resp)
	}
	return streamToolResponse(ctx, resp)
}

func (p *toolStreamProvider) callNonStreaming(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition) (*synth.ToolCallResponse, error) {
	if MessagesHaveToolImages(req.Messages) {
		if strings.EqualFold(strings.TrimSpace(p.cfg.Provider), "gemini") {
			// Preserve native inlineData serialization on the fallback path too;
			// the wrapped Synth GeminiProvider only reads ChatMessage.Content.
			return p.geminiNativeCall(ctx, req.Messages, tools, req.MaxTokens)
		}
		if streamToolsProtocol(p.cfg) == "openai" {
			// OpenAI-compatible Synth providers only read ChatMessage.Content;
			// use the Forge-native image-aware request for image turns.
			return p.openAINativeCall(ctx, req, tools)
		}
	}
	if len(tools) > 0 {
		return p.Provider.CallTools(ctx, &synth.ToolCallRequest{
			Model:    req.Model,
			Messages: req.Messages,
			Tools:    tools,
		})
	}
	out, err := p.Provider.Complete(ctx, req)
	if err != nil {
		return nil, err
	}
	if out == nil {
		return nil, nil
	}
	return &synth.ToolCallResponse{Content: out.Content, Usage: out.Usage}, nil
}

// streamToolResponse replays a non-streaming response as Synth chunks. The
// final chunk carries Usage (when reported); the cached CallTools copy has its
// usage zeroed by storeCached to avoid double counting.
func streamToolResponse(ctx context.Context, resp *synth.ToolCallResponse) <-chan synth.Chunk {
	ch := make(chan synth.Chunk, 16)
	go func() {
		defer close(ch)
		send := func(c synth.Chunk) bool {
			select {
			case ch <- c:
				return true
			case <-ctx.Done():
				return false
			}
		}
		runes := []rune(resp.Content)
		for len(runes) > 0 {
			n := 120
			if len(runes) < n {
				n = len(runes)
			}
			if !send(synth.Chunk{Content: string(runes[:n])}) {
				return
			}
			runes = runes[n:]
		}
		var usagePtr *synth.Usage
		if resp.Usage != (synth.Usage{}) {
			usage := resp.Usage
			usagePtr = &usage
		}
		send(synth.Chunk{Done: true, Usage: usagePtr})
	}()
	return ch
}

// CallTools answers from the captured stream when the conversation matches,
// otherwise it delegates to the wrapped provider.
func (p *toolStreamProvider) CallTools(ctx context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	if req != nil {
		if err := p.cfg.checkOutboundBlock(req.Messages); err != nil {
			return nil, err
		}
	}
	req = p.redactToolCallRequest(req)
	if len(req.Tools) > 0 {
		if resp := p.takeCached(requestFingerprint(req.Messages, req.Tools)); resp != nil {
			return resp, nil
		}
	}
	if MessagesHaveToolImages(req.Messages) {
		if strings.EqualFold(strings.TrimSpace(p.cfg.Provider), "gemini") {
			return p.geminiNativeCall(ctx, req.Messages, req.Tools, 0)
		}
		if streamToolsProtocol(p.cfg) == "openai" {
			return p.openAINativeCall(ctx, &synth.CompletionRequest{Model: req.Model, Messages: req.Messages}, req.Tools)
		}
	}
	return p.Provider.CallTools(ctx, req)
}

// CacheStats forwards prompt-cache telemetry to the wrapped provider.
func (p *toolStreamProvider) CacheStats() CacheStats {
	out := CacheStats{}
	if csp, ok := p.Provider.(CacheStatsProvider); ok {
		out = csp.CacheStats()
	}
	p.cacheMu.Lock()
	out.CacheReadTokens += p.cacheRead
	out.CacheCreationTokens += p.cacheCreate
	p.cacheMu.Unlock()
	return out
}

func (p *toolStreamProvider) addCacheStats(creation, read int) {
	if creation <= 0 && read <= 0 {
		return
	}
	p.cacheMu.Lock()
	p.cacheCreate += creation
	p.cacheRead += read
	p.cacheMu.Unlock()
}

func (p *toolStreamProvider) addCacheMiss(miss int) {
	if miss <= 0 {
		return
	}
	p.cacheMu.Lock()
	p.cacheMiss += miss
	p.cacheMu.Unlock()
}

// CacheMissTokens reports cumulative prompt-cache misses (DeepSeek
// prompt_cache_miss_tokens or the OpenAI prompt remainder).
func (p *toolStreamProvider) CacheMissTokens() int {
	p.cacheMu.Lock()
	defer p.cacheMu.Unlock()
	return p.cacheMiss
}

func (p *toolStreamProvider) streamToolsEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(envString("FORGE_STREAM_TOOLS"))) {
	case "0", "off", "false", "no":
		return false
	}
	if p.cfg.Provider == "demo" || p.cfg.Provider == "mock" {
		return false
	}
	// Protocols we do not know how to stream with tools fall back to a single
	// non-streaming CallTools call, which still removes the duplicate request.
	return true
}

// streamToolsProtocol classifies the endpoint. Unknown provider names are
// treated as OpenAI-compatible, matching BuildProvider's behaviour.
func streamToolsProtocol(cfg Config) string {
	switch cfg.Provider {
	case "anthropic":
		return "anthropic"
	case "vertex":
		return "vertex"
	case "azure", "azure-openai":
		return "azure"
	case "bedrock":
		return "synthetic"
	case "gemini", "cohere", "ollama":
		// Gemini/Cohere use different wire formats; the synthetic path is
		// always correct and still single-request. Ollama is OpenAI-compatible
		// but often runs without auth, so keep it on the simple path.
		return "synthetic"
	}
	return "openai"
}

// streamSyntheticTools issues one non-streaming CallTools request and replays
// its content as chunks. Used for protocols without a native SSE implementation
// here (Gemini, Cohere) and keeps the one-request guarantee.
func (p *toolStreamProvider) streamSyntheticTools(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, key string) (<-chan synth.Chunk, error) {
	resp, err := p.Provider.CallTools(ctx, &synth.ToolCallRequest{Messages: req.Messages, Tools: tools})
	if err != nil {
		return nil, err
	}
	p.storeCached(key, resp)
	ch := make(chan synth.Chunk, 16)
	go func() {
		defer close(ch)
		send := func(c synth.Chunk) bool {
			select {
			case ch <- c:
				return true
			case <-ctx.Done():
				return false
			}
		}
		runes := []rune(resp.Content)
		for len(runes) > 0 {
			n := 120
			if len(runes) < n {
				n = len(runes)
			}
			if !send(synth.Chunk{Content: string(runes[:n])}) {
				return
			}
			runes = runes[n:]
		}
		usage := resp.Usage
		send(synth.Chunk{Done: true, Usage: &usage})
	}()
	return ch, nil
}

// forwardEvents converts protocol events into Synth chunks, caching the final
// result so the following CallTools is free.
func (p *toolStreamProvider) forwardEvents(ctx context.Context, events []toolStreamEvent, key string) <-chan synth.Chunk {
	ch := make(chan synth.Chunk, 64)
	go func() {
		defer close(ch)
		acc := newToolCallAccumulator()
		var content strings.Builder
		var reasoning strings.Builder
		var usage synth.Usage
		gotUsage := false
		send := func(c synth.Chunk) bool {
			select {
			case ch <- c:
				return true
			case <-ctx.Done():
				return false
			}
		}
		for _, ev := range events {
			if ev.Content != "" {
				content.WriteString(ev.Content)
				if !send(synth.Chunk{Content: ev.Content}) {
					return
				}
			}
			if ev.Reasoning != "" && p.reasoningEnabled() {
				reasoning.WriteString(ev.Reasoning)
				p.p15Reasoning.emit(ev.Reasoning)
			}
			for _, d := range ev.Calls {
				acc.add(d)
			}
			if ev.Usage != nil {
				usage = *ev.Usage
				gotUsage = true
			}
			if ev.Error != "" {
				_ = send(synth.Chunk{Error: ev.Error})
				return
			}
			if ev.Done {
				calls := acc.result()
				if p.reasoningReplayEnabled() && reasoning.Len() > 0 {
					p.p15Reasoning.store(assistantReasoningFingerprint(content.String(), calls), reasoning.String())
				}
				p.storeCached(key, &synth.ToolCallResponse{
					Content:   content.String(),
					ToolCalls: calls,
				})
				var usagePtr *synth.Usage
				if gotUsage {
					usagePtr = &usage
				}
				_ = send(synth.Chunk{Done: true, Usage: usagePtr})
				return
			}
		}
	}()
	return ch
}

// requestFingerprint identifies a conversation + tool set. Only names are
// included for tools: their schemas are static for the lifetime of an agent.
func requestFingerprint(msgs []synth.ChatMessage, tools []synth.ToolDefinition) string {
	h := sha256.New()
	for _, m := range msgs {
		h.Write([]byte(m.Role))
		h.Write([]byte{0})
		h.Write([]byte(m.Content))
		h.Write([]byte{0})
		h.Write([]byte(m.ToolCallID))
		h.Write([]byte{0})
		for _, tc := range m.ToolCalls {
			h.Write([]byte(tc.ID))
			h.Write([]byte{0})
			h.Write([]byte(tc.Name))
			h.Write([]byte{0})
			h.Write([]byte(tc.Arguments))
			h.Write([]byte{0})
		}
		h.Write([]byte{1})
	}
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Function.Name)
	}
	sort.Strings(names)
	h.Write([]byte(strings.Join(names, ",")))
	return hex.EncodeToString(h.Sum(nil))
}

// ToolDefinitionsFromRegistry converts the toolkit's map-based definitions into
// the typed form the provider wrapper and StreamToolCalls need.
func ToolDefinitionsFromRegistry(defs []map[string]any) []synth.ToolDefinition {
	out := make([]synth.ToolDefinition, 0, len(defs))
	for _, def := range defs {
		typ, _ := def["type"].(string)
		fn, _ := def["function"].(map[string]any)
		if fn == nil {
			continue
		}
		td := synth.ToolDefinition{
			Type: typ,
			Function: synth.FunctionDefinition{
				Name:        stringField(fn, "name"),
				Description: stringField(fn, "description"),
			},
		}
		if params, ok := fn["parameters"].(map[string]any); ok {
			td.Function.Parameters = params
		}
		if td.Type == "" {
			td.Type = "function"
		}
		if td.Function.Name != "" {
			out = append(out, td)
		}
	}
	// Deterministic tool order keeps the request prefix byte-stable so
	// provider prompt caches hit across turns and retries.
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Function.Name < out[j].Function.Name
	})
	return out
}

func stringField(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

// openAIToolPayload renders tools in the OpenAI function-calling shape.
// Definitions are emitted in name order so the tools block stays byte-stable
// for provider prompt caching regardless of caller ordering.
func openAIToolPayload(tools []synth.ToolDefinition) []map[string]any {
	ordered := append([]synth.ToolDefinition(nil), tools...)
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].Function.Name < ordered[j].Function.Name
	})
	out := make([]map[string]any, 0, len(ordered))
	for _, t := range ordered {
		fn := map[string]any{"name": t.Function.Name}
		if t.Function.Description != "" {
			fn["description"] = t.Function.Description
		}
		if t.Function.Parameters != nil {
			fn["parameters"] = t.Function.Parameters
		}
		out = append(out, map[string]any{"type": "function", "function": fn})
	}
	return out
}

// openAIMessages converts Synth messages into the OpenAI wire format.
func openAIMessages(msgs []synth.ChatMessage) []map[string]any {
	return openAIMessagesWithToolImages(msgs, nil)
}

func marshalJSON(v any) ([]byte, error) { return json.Marshal(v) }
