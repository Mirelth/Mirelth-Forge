package config

import (
	"context"
	"fmt"
	"strings"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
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

// isLocalOrZDRDestination reports whether cfg targets a local Ollama or
// configured ZDR endpoint where pre-send blocking is relaxed.
func (c Config) isLocalOrZDRDestination() bool {
	if strings.EqualFold(strings.TrimSpace(c.Provider), "ollama") {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(c.BaseURL))
	if strings.HasPrefix(lower, "http://localhost") ||
		strings.HasPrefix(lower, "http://127.0.0.1") ||
		strings.HasPrefix(lower, "http://[::1]") {
		return true
	}
	if zdr := strings.TrimSpace(c.ZDREndpoint); zdr != "" && strings.EqualFold(strings.TrimSpace(c.BaseURL), zdr) {
		return true
	}
	return false
}

// checkOutboundBlock returns a blocking error when PreSendBlock is enabled on
// a non-local/non-ZDR cloud destination and outbound text contains secrets.
func (c Config) checkOutboundBlock(msgs []synth.ChatMessage) error {
	if !c.PreSendBlock || len(msgs) == 0 || c.isLocalOrZDRDestination() {
		return nil
	}
	hits := 0
	for _, m := range msgs {
		if _, n := redactOutboundText(m.Content); n > 0 {
			hits += n
		}
		for _, tc := range m.ToolCalls {
			if _, n := redactOutboundText(tc.Arguments); n > 0 {
				hits += n
			}
		}
	}
	if hits > 0 {
		return fmt.Errorf("pre-send 安全阻断：检测到 %d 处敏感凭据，已阻止发往云端端点 %s/%s（请移除密钥、启用 PreSendRedact 或配置 ZDR/本地模型）", hits, c.Provider, c.Model)
	}
	return nil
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
	if req != nil {
		if err := p.cfg.checkOutboundBlock(req.Messages); err != nil {
			return nil, err
		}
	}
	return p.Provider.Complete(ctx, p.redactCompletionRequest(req))
}

// presendMultimodalProvider enforces PreSendBlock and PreSendRedact on the
// multimodal provider path so attached-image turns cannot bypass pre-send
// secret protection.
type presendMultimodalProvider struct {
	synth.MultimodalProvider
	cfg Config
}

func (p *presendMultimodalProvider) StreamMultimodal(ctx context.Context, req *synth.CompletionRequestExt) (<-chan synth.Chunk, error) {
	if req != nil && (p.cfg.PreSendBlock || p.cfg.PreSendRedact) {
		hits := 0
		msgs := make([]*synth.ChatMessageExt, len(req.Messages))
		for i, m := range req.Messages {
			if m == nil {
				continue
			}
			cp := *m
			if len(m.Contents) > 0 {
				contents := make([]*synth.MultimodalContent, len(m.Contents))
				for j, c := range m.Contents {
					if c == nil {
						continue
					}
					cc := *c
					if cc.Text != "" {
						if red, n := redactOutboundText(cc.Text); n > 0 {
							hits += n
							if p.cfg.PreSendRedact {
								cc.Text = red
							}
						}
					}
					contents[j] = &cc
				}
				cp.Contents = contents
			}
			msgs[i] = &cp
		}
		if hits > 0 && p.cfg.PreSendBlock && !p.cfg.isLocalOrZDRDestination() {
			return nil, fmt.Errorf("pre-send 安全阻断：多模态请求检测到 %d 处敏感凭据，已阻止发往云端端点 %s/%s", hits, p.cfg.Provider, p.cfg.Model)
		}
		if p.cfg.PreSendRedact && hits > 0 {
			cpReq := *req
			cpReq.Messages = msgs
			req = &cpReq
		}
	}
	return p.MultimodalProvider.StreamMultimodal(ctx, req)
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
