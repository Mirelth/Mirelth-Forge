package config

import (
	"context"
	"strings"

	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

var outboundRedactor func(string) (string, int)

// SetOutboundRedactor installs the secret-redaction function used by the
// pre-send layer. Runtime wires security.RedactSecrets here to keep config free
// of an import cycle with security.
func SetOutboundRedactor(fn func(string) (string, int)) {
	outboundRedactor = fn
}

func redactOutboundText(s string) (string, int) {
	if s == "" || outboundRedactor == nil {
		return s, 0
	}
	return outboundRedactor(s)
}

// RedactOutboundMessages scrubs secrets from model-bound messages when
// PreSendRedact is enabled. It returns a new slice; caller history is never
// mutated. Tool-call arguments and tool results are scrubbed too so secrets
// read from disk cannot be exfiltrated to a cloud model.
func (c Config) RedactOutboundMessages(msgs []synth.ChatMessage) ([]synth.ChatMessage, int) {
	if !c.PreSendRedact || len(msgs) == 0 {
		return msgs, 0
	}
	out := make([]synth.ChatMessage, len(msgs))
	hits := 0
	for i, m := range msgs {
		cp := m
		if red, n := redactOutboundText(cp.Content); n > 0 {
			cp.Content = red
			hits += n
		}
		if len(cp.ToolCalls) > 0 {
			calls := make([]synth.FunctionCall, len(cp.ToolCalls))
			copy(calls, cp.ToolCalls)
			for j := range calls {
				if red, n := redactOutboundText(calls[j].Arguments); n > 0 {
					calls[j].Arguments = red
					hits += n
				}
			}
			cp.ToolCalls = calls
		}
		out[i] = cp
	}
	return out, hits
}

func (p *toolStreamProvider) redactCompletionRequest(req *synth.CompletionRequest) *synth.CompletionRequest {
	if req == nil || !p.cfg.PreSendRedact {
		return req
	}
	msgs, hits := p.cfg.RedactOutboundMessages(req.Messages)
	if hits == 0 {
		return req
	}
	cp := *req
	cp.Messages = msgs
	return &cp
}

func (p *toolStreamProvider) redactTurnRequest(req *TurnStreamRequest) *TurnStreamRequest {
	if req == nil || !p.cfg.PreSendRedact {
		return req
	}
	msgs, hits := p.cfg.RedactOutboundMessages(req.Messages)
	if hits == 0 {
		return req
	}
	cp := *req
	cp.Messages = msgs
	return &cp
}

func (p *toolStreamProvider) redactToolCallRequest(req *synth.ToolCallRequest) *synth.ToolCallRequest {
	if req == nil || !p.cfg.PreSendRedact {
		return req
	}
	msgs, hits := p.cfg.RedactOutboundMessages(req.Messages)
	if hits == 0 {
		return req
	}
	cp := *req
	cp.Messages = msgs
	return &cp
}

// Complete implements the pre-send redaction wrapper around the embedded
// provider's non-streaming completion path.
func (p *toolStreamProvider) Complete(ctx context.Context, req *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return p.Provider.Complete(ctx, p.redactCompletionRequest(req))
}

// SensitiveRouteFor returns the route for sensitive/tainted context when one is
// configured (explicit SensitiveRoute, ZDR endpoint, or opt-in local Ollama via
// FORGE_SENSITIVE_ROUTING=1). Without explicit configuration it returns false
// so normal runs are unaffected.
func (c Config) SensitiveRouteFor() (ModelRoute, bool) {
	if r := c.SensitiveRoute; r.Provider != "" || r.Model != "" || r.BaseURL != "" {
		return r, true
	}
	if strings.TrimSpace(c.ZDREndpoint) != "" {
		r := ModelRoute{Provider: c.Provider, Model: c.Model, BaseURL: strings.TrimSpace(c.ZDREndpoint)}
		return r, true
	}
	raw := strings.ToLower(strings.TrimSpace(envString("FORGE_SENSITIVE_ROUTING")))
	if raw == "1" || raw == "true" || raw == "on" || raw == "yes" || raw == "ollama" || raw == "local" {
		model := strings.TrimSpace(envString("FORGE_LOCAL_MODEL"))
		if model == "" {
			model = "qwen2.5-coder:7b"
		}
		base := strings.TrimSpace(envString("FORGE_LOCAL_BASE_URL"))
		if base == "" {
			base = "http://localhost:11434/v1"
		}
		return ModelRoute{Provider: "ollama", Model: model, BaseURL: base}, true
	}
	return ModelRoute{}, false
}
