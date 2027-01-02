package security

import (
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

// ScopeManaged marks rules that come from the immutable system-level managed
// policy. They are prepended to evaluation and can never be forgotten by the
// user trust/persistence flows.
const ScopeManaged RuleScope = "managed"

// ApplyManaged installs the system policy on this Policy instance. It is
// additive and idempotent: managed rules replace any previous managed set but
// never touch user rules. A fail-closed managed policy degrades to the
// strictest approval mode and forces the sandbox decision upstream.
func (p *Policy) ApplyManaged(managed *config.ManagedPolicy) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.managed = nil
	p.approvalFloor = ""
	if managed == nil || (!managed.Present && !managed.FailClosed) {
		return
	}
	if managed.FailClosed {
		p.approvalFloor = config.ApprovalAll
		p.mode = config.ApprovalAll
	} else if managed.ApprovalFloor != "" {
		p.approvalFloor = managed.ApprovalFloor
		p.mode = config.StricterApproval(p.mode, p.approvalFloor)
	}
	for _, r := range managed.Rules {
		tool := strings.TrimSpace(r.Tool)
		pattern := strings.TrimSpace(r.Pattern)
		if tool == "" || pattern == "" {
			continue
		}
		effect := RuleEffect(strings.ToLower(strings.TrimSpace(r.Effect)))
		switch effect {
		case EffectAllow, EffectAsk, EffectDeny:
		default:
			// Fail closed on unknown or missing effect values.
			effect = EffectDeny
		}
		label := strings.TrimSpace(r.Label)
		if label == "" {
			label = tool + ":" + pattern
		}
		p.managed = append(p.managed, ApprovalRule{
			Tool:    tool,
			Pattern: pattern,
			Label:   label,
			Scope:   ScopeManaged,
			Effect:  effect,
		})
	}
}

// ApprovalFloor returns the managed minimum approval mode ("" when unset).
func (p *Policy) ApprovalFloor() config.ApprovalMode {
	if p == nil {
		return ""
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.approvalFloor
}

// ManagedRules returns a copy of the enterprise rules in evaluation order.
func (p *Policy) ManagedRules() []ApprovalRule {
	if p == nil {
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]ApprovalRule, len(p.managed))
	copy(out, p.managed)
	return out
}

// clampModeLocked enforces the managed approval floor on the effective mode.
func (p *Policy) clampModeLocked(mode config.ApprovalMode) config.ApprovalMode {
	if p.approvalFloor == "" {
		return mode
	}
	return config.StricterApproval(mode, p.approvalFloor)
}
