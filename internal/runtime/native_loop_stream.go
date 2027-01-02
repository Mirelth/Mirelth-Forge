package runtime

import (
	"context"
	"fmt"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// StreamTurn adapters let the native loop drive the middleware chain through
// config.NativeToolStreamer without skipping guard, redline, or dynamic tool
// publication. Each wrapper forwards to the next provider via
// config.AsNativeToolStreamer so legacy providers (including demo/mock) are
// adapted by legacyProviderStreamer.

func (p *promptGuardProvider) StreamTurn(ctx context.Context, req *config.TurnStreamRequest) (<-chan config.TurnStreamEvent, error) {
	if p != nil && req != nil {
		cp := *req
		cp.Messages = p.guard(req.Messages)
		req = &cp
	}
	var inner synth.Provider
	if p != nil {
		inner = p.Provider
	}
	streamer := config.AsNativeToolStreamer(inner)
	if streamer == nil {
		return nil, fmt.Errorf("runtime: prompt guard has no provider")
	}
	return streamer.StreamTurn(ctx, req)
}

func (p *handoffRedlineProvider) StreamTurn(ctx context.Context, req *config.TurnStreamRequest) (<-chan config.TurnStreamEvent, error) {
	if p != nil && req != nil {
		if err := p.redline(ctx, req.Messages); err != nil {
			return nil, err
		}
	}
	var inner synth.Provider
	if p != nil {
		inner = p.Provider
	}
	streamer := config.AsNativeToolStreamer(inner)
	if streamer == nil {
		return nil, fmt.Errorf("runtime: handoff redline has no provider")
	}
	return streamer.StreamTurn(ctx, req)
}

func (p *dynamicToolProvider) StreamTurn(ctx context.Context, req *config.TurnStreamRequest) (<-chan config.TurnStreamEvent, error) {
	var cp config.TurnStreamRequest
	if req != nil {
		cp = *req
	}
	if p != nil {
		if defs := p.publish(); defs != nil {
			cp.Tools = defs
		}
	}
	var inner synth.Provider
	if p != nil {
		inner = p.Provider
	}
	streamer := config.AsNativeToolStreamer(inner)
	if streamer == nil {
		return nil, fmt.Errorf("runtime: dynamic tool provider has no provider")
	}
	return streamer.StreamTurn(ctx, &cp)
}
