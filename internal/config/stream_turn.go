package config

// Native single-stream turn interface (roadmap S2-1).
//
// NativeToolStreamer replaces the two-step Stream() + CallTools() contract that
// forced the runtime to rely on a request-fingerprint cache between the two
// calls. One StreamTurn call carries the full round context (model, messages,
// tools, sampling parameters) and yields text, reasoning, tool calls, usage and
// cache telemetry on one ordered event stream.

import (
	"context"
	"fmt"
	"strings"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// TurnStreamRequest carries the full single-request context for one model round.
type TurnStreamRequest struct {
	Model           string
	Messages        []synth.ChatMessage
	Tools           []synth.ToolDefinition
	Temperature     *float64
	MaxTokens       int
	ThinkingEnabled bool
	// DeferredTools marks tools that should be serialized with Anthropic's
	// native defer_loading flag when supported by the endpoint.
	DeferredTools map[string]bool
}

// ToolCallDeltaEvent carries one incremental tool-call chunk during a live
// stream so the UI can preview large arguments/patches before Done.
type ToolCallDeltaEvent struct {
	Index          int
	ID             string
	Name           string
	ArgumentsDelta string
}

// TurnStreamEvent unifies text, reasoning, tool calls, usage, and cache
// telemetry on one stream. ToolCalls, Usage, Cache and Done are populated on
// the final event of a successful round; reasoning and text deltas precede it
// in stream order.
type TurnStreamEvent struct {
	TextDelta      string
	ReasoningDelta string
	ToolCallDelta  *ToolCallDeltaEvent
	ToolCalls      []synth.FunctionCall
	Usage          *synth.Usage
	Cache          CacheStats
	Done           bool
	Error          string
}

// NativeToolStreamer eliminates the Stream() + CallTools() two-step fingerprint
// cache contract.
type NativeToolStreamer interface {
	StreamTurn(ctx context.Context, req *TurnStreamRequest) (<-chan TurnStreamEvent, error)
}

var (
	_ NativeToolStreamer = (*toolStreamProvider)(nil)
	_ NativeToolStreamer = (*legacyProviderStreamer)(nil)
	_ NativeToolStreamer = (*scopedToolProvider)(nil)
)

type turnStreamCtxKey struct{}
type toolCallDeltasCtxKey struct{}

// WithToolCallDeltas opts a live TurnStream into incremental ToolCallDelta
// events before Done. Buffered streams and callers that do not opt in keep
// their existing event sequence unchanged.
func WithToolCallDeltas(ctx context.Context, enabled bool) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, toolCallDeltasCtxKey{}, enabled)
}

func useToolCallDeltas(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(toolCallDeltasCtxKey{}).(bool)
	return v
}

func withTurnStreamRequest(ctx context.Context, req *TurnStreamRequest) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, turnStreamCtxKey{}, req)
}

func turnStreamRequestFromContext(ctx context.Context) *TurnStreamRequest {
	if ctx == nil {
		return nil
	}
	req, _ := ctx.Value(turnStreamCtxKey{}).(*TurnStreamRequest)
	return req
}

// AsNativeToolStreamer returns provider unchanged when it already implements
// NativeToolStreamer, or wraps it in legacyProviderStreamer otherwise (including
// demo/mock providers).
func AsNativeToolStreamer(provider synth.Provider) NativeToolStreamer {
	if provider == nil {
		return nil
	}
	if streamer, ok := provider.(NativeToolStreamer); ok {
		return streamer
	}
	return &legacyProviderStreamer{provider: provider}
}

// legacyProviderStreamer adapts a Synth provider that cannot carry tool calls on
// its stream into the NativeToolStreamer contract using the legacy two-step
// Stream() + CallTools() flow.
type legacyProviderStreamer struct {
	provider synth.Provider
}

func (l *legacyProviderStreamer) StreamTurn(ctx context.Context, req *TurnStreamRequest) (<-chan TurnStreamEvent, error) {
	if req == nil {
		return nil, fmt.Errorf("config: nil TurnStreamRequest")
	}
	if l == nil || l.provider == nil {
		return nil, fmt.Errorf("config: nil legacy provider")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ch := make(chan TurnStreamEvent, 64)
	go func() {
		defer close(ch)
		send := func(ev TurnStreamEvent) bool {
			select {
			case ch <- ev:
				return true
			case <-ctx.Done():
				return false
			}
		}
		tools := req.Tools
		compReq := &synth.CompletionRequest{
			Model:       req.Model,
			Messages:    req.Messages,
			Temperature: req.Temperature,
			MaxTokens:   req.MaxTokens,
		}
		sctx := WithRequestTools(ctx, tools)
		chunks, err := l.provider.Stream(sctx, compReq)
		if err != nil {
			if ctx.Err() == nil {
				_ = send(TurnStreamEvent{Error: err.Error()})
			}
			return
		}
		var streamedText strings.Builder
		var streamUsage *synth.Usage
		for c := range chunks {
			if c.Error != "" {
				_ = send(TurnStreamEvent{Error: c.Error})
				return
			}
			if c.Content != "" {
				streamedText.WriteString(c.Content)
				if !send(TurnStreamEvent{TextDelta: c.Content}) {
					return
				}
			}
			if c.Usage != nil && usageHasTokens(*c.Usage) {
				u := *c.Usage
				streamUsage = &u
			}
		}
		if ctx.Err() != nil {
			return
		}
		var calls []synth.FunctionCall
		usage := streamUsage
		if len(tools) > 0 {
			resp, cerr := l.provider.CallTools(sctx, &synth.ToolCallRequest{
				Model:    req.Model,
				Messages: req.Messages,
				Tools:    tools,
			})
			if cerr != nil {
				if ctx.Err() == nil {
					_ = send(TurnStreamEvent{Error: cerr.Error()})
				}
				return
			}
			if resp != nil {
				calls = resp.ToolCalls
				if streamedText.Len() == 0 && resp.Content != "" {
					if !send(TurnStreamEvent{TextDelta: resp.Content}) {
						return
					}
				}
				// The stream's usage wins when present so the round is never
				// double-counted; CallTools usage is only a fallback.
				if usage == nil && usageHasTokens(resp.Usage) {
					u := resp.Usage
					usage = &u
				}
			}
		}
		_ = send(TurnStreamEvent{ToolCalls: calls, Usage: usage, Done: true})
	}()
	return ch, nil
}

// StreamTurn performs one model round through the Forge-native SSE parsers and
// never touches the request-fingerprint cache (storeCached/takeCached).
func (p *toolStreamProvider) StreamTurn(ctx context.Context, req *TurnStreamRequest) (<-chan TurnStreamEvent, error) {
	if req == nil {
		return nil, fmt.Errorf("config: nil TurnStreamRequest")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := p.cfg.checkOutboundBlock(req.Messages); err != nil {
		return nil, err
	}
	req = p.redactTurnRequest(req)
	ctx = withTurnStreamRequest(ctx, req)

	tools := req.Tools
	if tools == nil {
		if scoped, ok := requestToolsFromContext(ctx); ok {
			tools = scoped
		} else {
			tools = p.currentTools()
		}
	}
	if p.cfg.Provider == "demo" || p.cfg.Provider == "mock" {
		return (&legacyProviderStreamer{provider: p.Provider}).StreamTurn(ctx, req)
	}
	compReq := &synth.CompletionRequest{
		Model:       req.Model,
		Messages:    req.Messages,
		Temperature: req.Temperature,
		MaxTokens:   req.MaxTokens,
	}
	// Gemini's tool-stream protocol is synthetic, but tool images need the
	// native inlineData payload that Synth's GeminiProvider drops. Route both
	// tool and no-tool rounds through the native Gemini events builder.
	if p.isGeminiToolImageTurn(compReq) {
		open := func(budget *streamBudget) (<-chan toolStreamEvent, error) {
			return p.openGeminiTurnEvents(ctx, compReq, tools, budget)
		}
		if useLiveStream(ctx) {
			return p.liveTurnStream(ctx, compReq, tools, open), nil
		}
		return p.bufferedTurnStream(ctx, compReq, tools, open), nil
	}
	switch streamToolsProtocol(p.cfg) {
	case "anthropic", "vertex", "openai", "azure":
		proto := streamToolsProtocol(p.cfg)
		open := func(budget *streamBudget) (<-chan toolStreamEvent, error) {
			switch proto {
			case "anthropic":
				return p.openAnthropicTools(ctx, compReq, tools, budget)
			case "vertex":
				return p.openVertexTools(ctx, compReq, tools, budget)
			default:
				return p.openOpenAITools(ctx, compReq, tools, budget)
			}
		}
		if useLiveStream(ctx) {
			return p.liveTurnStream(ctx, compReq, tools, open), nil
		}
		return p.bufferedTurnStream(ctx, compReq, tools, open), nil
	}
	return p.syntheticTurnStream(ctx, compReq, tools)
}

func (p *toolStreamProvider) isGeminiToolImageTurn(req *synth.CompletionRequest) bool {
	return strings.EqualFold(strings.TrimSpace(p.cfg.Provider), "gemini") &&
		req != nil && MessagesHaveToolImages(req.Messages)
}

// geminiTurnProvider returns a minimal provider carrying the per-request Gemini
// config overrides so the existing native inlineData call honors them.
func (p *toolStreamProvider) geminiTurnProvider(req *synth.CompletionRequest) *toolStreamProvider {
	cfg := p.cfg
	if model := p.requestModel(req); strings.TrimSpace(model) != "" {
		cfg.Model = model
	}
	if req != nil {
		if req.Temperature != nil {
			cfg.Temperature = *req.Temperature
		}
		if req.MaxTokens > 0 {
			cfg.MaxTokens = req.MaxTokens
		}
	}
	return &toolStreamProvider{cfg: cfg}
}

func (p *toolStreamProvider) openGeminiTurnEvents(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, budget *streamBudget) (<-chan toolStreamEvent, error) {
	return p.geminiTurnProvider(req).openGeminiNativeEvents(ctx, req, tools, budget)
}

// syntheticTurnStream serves protocols without a native SSE parser (Gemini,
// Cohere, Bedrock, Ollama...) with one non-streaming request replayed as events.
func (p *toolStreamProvider) syntheticTurnStream(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition) (<-chan TurnStreamEvent, error) {
	var resp *synth.ToolCallResponse
	if len(tools) > 0 {
		out, err := p.Provider.CallTools(ctx, &synth.ToolCallRequest{
			Model:    req.Model,
			Messages: req.Messages,
			Tools:    tools,
		})
		if err != nil {
			return nil, err
		}
		resp = out
	} else {
		out, err := p.Provider.Complete(ctx, req)
		if err != nil {
			return nil, err
		}
		if out != nil {
			resp = &synth.ToolCallResponse{Content: out.Content, Usage: out.Usage}
		}
	}
	if resp == nil {
		resp = &synth.ToolCallResponse{}
	}
	events := turnEventsFromResponse(resp)
	ch := make(chan TurnStreamEvent, len(events))
	for _, ev := range events {
		ch <- ev
	}
	close(ch)
	return ch, nil
}

func (p *toolStreamProvider) bufferedTurnStream(
	ctx context.Context,
	req *synth.CompletionRequest,
	tools []synth.ToolDefinition,
	open func(*streamBudget) (<-chan toolStreamEvent, error),
) <-chan TurnStreamEvent {
	ch := make(chan TurnStreamEvent, 64)
	go func() {
		defer close(ch)
		send := func(ev TurnStreamEvent) bool {
			select {
			case ch <- ev:
				return true
			case <-ctx.Done():
				return false
			}
		}
		events, err := streamWithRetry(ctx, open)
		if err == nil {
			for _, ev := range p.turnEventsFromStreamEvents(events, tools) {
				if !send(ev) {
					return
				}
			}
			return
		}
		if ctx.Err() != nil {
			_ = send(TurnStreamEvent{Error: ctx.Err().Error()})
			return
		}
		if streamErrorFallbackAllowed(err) {
			fb, ferr := p.fallbackTurnEvents(ctx, req, tools, err)
			if ferr == nil {
				for _, ev := range fb {
					if !send(ev) {
						return
					}
				}
				return
			}
			_ = send(TurnStreamEvent{Error: ferr.Error()})
			return
		}
		_ = send(TurnStreamEvent{Error: err.Error()})
	}()
	return ch
}

// liveTurnStream mirrors liveEventStream for TurnStreamEvent: deltas reach the
// caller immediately, while retries/fallback only happen before any visible
// token has been emitted.
func (p *toolStreamProvider) liveTurnStream(
	ctx context.Context,
	req *synth.CompletionRequest,
	tools []synth.ToolDefinition,
	open func(*streamBudget) (<-chan toolStreamEvent, error),
) <-chan TurnStreamEvent {
	ch := make(chan TurnStreamEvent, 64)
	go func() {
		defer close(ch)
		send := func(ev TurnStreamEvent) bool {
			select {
			case ch <- ev:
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
				_ = send(TurnStreamEvent{Error: err.Error()})
				return
			}
			events, err := open(budget)
			if err != nil {
				if ctx.Err() != nil {
					_ = send(TurnStreamEvent{Error: ctx.Err().Error()})
					return
				}
				lastErr = err
				break
			}

			acc := newToolCallAccumulator()
			var content, reasoning strings.Builder
			var usage synth.Usage
			gotUsage := false
			var cacheRead, cacheCreate int
			hasData := false
			var attemptErr error
			retryable := false
			permanent := false
			finished := false

			for {
				select {
				case <-ctx.Done():
					_ = send(TurnStreamEvent{Error: ctx.Err().Error()})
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
					if ev.Reasoning != "" && p.reasoningEnabled() {
						emittedVisible = true
						reasoning.WriteString(ev.Reasoning)
						if !send(TurnStreamEvent{ReasoningDelta: ev.Reasoning}) {
							return
						}
					}
					if ev.Content != "" {
						emittedVisible = true
						content.WriteString(ev.Content)
						if !send(TurnStreamEvent{TextDelta: ev.Content}) {
							return
						}
					}
					emitDeltas := useToolCallDeltas(ctx)
					for _, d := range ev.Calls {
						acc.add(d)
						if emitDeltas {
							emittedVisible = true
							if !send(TurnStreamEvent{ToolCallDelta: &ToolCallDeltaEvent{
								Index:          d.Index,
								ID:             d.ID,
								Name:           d.Name,
								ArgumentsDelta: d.Arguments,
							}}) {
								return
							}
						}
					}
					if ev.Usage != nil {
						usage = *ev.Usage
						gotUsage = true
					}
					if ev.CacheReadTokens > 0 {
						cacheRead = ev.CacheReadTokens
					}
					if ev.CacheCreationTokens > 0 {
						cacheCreate = ev.CacheCreationTokens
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
						calls := acc.result()
						if len(tools) > 0 && p.reasoningReplayEnabled() && reasoning.Len() > 0 {
							p.p15Reasoning.store(assistantReasoningFingerprint(content.String(), calls), reasoning.String())
						}
						final := TurnStreamEvent{
							ToolCalls: calls,
							Cache: CacheStats{
								CacheReadTokens:     cacheRead,
								CacheCreationTokens: cacheCreate,
							},
							Done: true,
						}
						if gotUsage {
							u := usage
							final.Usage = &u
						}
						_ = send(final)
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
					_ = send(TurnStreamEvent{Error: attemptErr.Error()})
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
					_ = send(TurnStreamEvent{Error: cerr.Error()})
				}
				return
			}
			backoff++
		}

		if lastErr == nil {
			lastErr = errEmptyStream
		}
		if ctx.Err() != nil {
			_ = send(TurnStreamEvent{Error: ctx.Err().Error()})
			return
		}
		if !emittedVisible && streamErrorFallbackAllowed(lastErr) {
			fb, ferr := p.fallbackTurnEvents(ctx, req, tools, lastErr)
			if ferr != nil {
				_ = send(TurnStreamEvent{Error: ferr.Error()})
				return
			}
			for _, ev := range fb {
				if !send(ev) {
					return
				}
			}
			return
		}
		_ = send(TurnStreamEvent{Error: lastErr.Error()})
	}()
	return ch
}

// turnEventsFromStreamEvents converts one buffered stream attempt into the
// ordered TurnStreamEvent sequence: reasoning deltas, text deltas, then a single
// terminal event carrying tool calls, usage and cache telemetry.
func (p *toolStreamProvider) turnEventsFromStreamEvents(events []toolStreamEvent, tools []synth.ToolDefinition) []TurnStreamEvent {
	acc := newToolCallAccumulator()
	var content, reasoning strings.Builder
	var usage synth.Usage
	gotUsage := false
	var cacheRead, cacheCreate int
	out := make([]TurnStreamEvent, 0, len(events)+1)
	for _, ev := range events {
		if ev.Reasoning != "" && p.reasoningEnabled() {
			reasoning.WriteString(ev.Reasoning)
			out = append(out, TurnStreamEvent{ReasoningDelta: ev.Reasoning})
		}
		if ev.Content != "" {
			content.WriteString(ev.Content)
			out = append(out, TurnStreamEvent{TextDelta: ev.Content})
		}
		for _, d := range ev.Calls {
			acc.add(d)
		}
		if ev.Usage != nil {
			usage = *ev.Usage
			gotUsage = true
		}
		if ev.CacheReadTokens > 0 {
			cacheRead = ev.CacheReadTokens
		}
		if ev.CacheCreationTokens > 0 {
			cacheCreate = ev.CacheCreationTokens
		}
		if ev.Error != "" {
			out = append(out, TurnStreamEvent{Error: ev.Error})
			return out
		}
		if ev.Done {
			calls := acc.result()
			if len(tools) > 0 && p.reasoningReplayEnabled() && reasoning.Len() > 0 {
				p.p15Reasoning.store(assistantReasoningFingerprint(content.String(), calls), reasoning.String())
			}
			final := TurnStreamEvent{
				ToolCalls: calls,
				Cache: CacheStats{
					CacheReadTokens:     cacheRead,
					CacheCreationTokens: cacheCreate,
				},
				Done: true,
			}
			if gotUsage {
				u := usage
				final.Usage = &u
			}
			out = append(out, final)
			return out
		}
	}
	return out
}

// fallbackTurnEvents completes a failed streaming round with one non-streaming
// request and replays it as TurnStreamEvents without touching the fingerprint
// cache.
func (p *toolStreamProvider) fallbackTurnEvents(ctx context.Context, req *synth.CompletionRequest, tools []synth.ToolDefinition, cause error) ([]TurnStreamEvent, error) {
	var resp *synth.ToolCallResponse
	var err error
	if p.isGeminiToolImageTurn(req) {
		resp, err = p.geminiTurnProvider(req).geminiNativeCall(ctx, req.Messages, tools, p.requestMaxTokens(req))
	} else {
		resp, err = p.callNonStreaming(ctx, req, tools)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w; non-streaming fallback failed: %v", cause, err)
	}
	if resp == nil || (resp.Content == "" && len(resp.ToolCalls) == 0) {
		return nil, fmt.Errorf("%w; non-streaming fallback ended without content or tool calls", cause)
	}
	return turnEventsFromResponse(resp), nil
}

// turnEventsFromResponse replays a non-streaming response as ordered events.
// Usage is reported once on the terminal event so callers never double count.
func turnEventsFromResponse(resp *synth.ToolCallResponse) []TurnStreamEvent {
	if resp == nil {
		return []TurnStreamEvent{{Done: true}}
	}
	runes := []rune(resp.Content)
	out := make([]TurnStreamEvent, 0, len(runes)/120+2)
	for len(runes) > 0 {
		n := 120
		if len(runes) < n {
			n = len(runes)
		}
		out = append(out, TurnStreamEvent{TextDelta: string(runes[:n])})
		runes = runes[n:]
	}
	final := TurnStreamEvent{ToolCalls: resp.ToolCalls, Done: true}
	if usageHasTokens(resp.Usage) {
		u := resp.Usage
		final.Usage = &u
	}
	out = append(out, final)
	return out
}

func usageHasTokens(u synth.Usage) bool {
	return u.PromptTokens > 0 || u.CompletionTokens > 0 || u.TotalTokens > 0
}
