package runtime

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

var errEscalatedRetry = errors.New("model escalated; retry turn")

// providerForRole resolves the provider/model configured for a role or stage.
// Without a route it returns the main provider/model. Routed providers are
// cached per (role, provider, model, baseURL) so the fast model used by
// memory_extraction/compaction/explorer is built once and reused.
func (e *Engine) providerForRole(role string) (synth.Provider, string) {
	if e == nil {
		return nil, ""
	}
	route, ok := e.Cfg.RoleRoute(role)
	if !ok || (route.Provider == "" && route.Model == "") {
		return e.Provider, e.Cfg.Model
	}
	provider := strings.ToLower(strings.TrimSpace(route.Provider))
	if provider == "" {
		provider = e.Cfg.Provider
	}
	model := strings.TrimSpace(route.Model)
	if model == "" {
		if provider != e.Cfg.Provider {
			if pr, ok := config.Presets[provider]; ok {
				model = pr.Model
			}
		}
		if model == "" {
			model = e.Cfg.Model
		}
	}
	baseURL := strings.TrimSpace(route.BaseURL)
	if baseURL == "" && provider == e.Cfg.Provider {
		baseURL = e.Cfg.BaseURL
	}
	if baseURL == "" {
		if pr, ok := config.Presets[provider]; ok {
			baseURL = pr.BaseURL
		}
	}
	if provider == e.Cfg.Provider && model == e.Cfg.Model && baseURL == e.Cfg.BaseURL {
		return e.Provider, e.Cfg.Model
	}
	key := normalizeAgentRoleKey(role) + "|" + provider + "|" + model + "|" + baseURL
	e.routeMu.Lock()
	if p, ok := e.roleProviders[key]; ok && p != nil {
		e.routeMu.Unlock()
		return p, model
	}
	e.routeMu.Unlock()

	rc := e.Cfg
	rc.Provider = provider
	rc.Model = model
	rc.BaseURL = baseURL
	if provider != e.Cfg.Provider {
		rc.APIKey = config.ResolveProviderAPIKey(rc.DataDir, provider)
	}
	p, err := config.BuildProvider(rc)
	if err != nil || p == nil {
		return e.Provider, e.Cfg.Model
	}
	e.routeMu.Lock()
	if e.roleProviders == nil {
		e.roleProviders = map[string]synth.Provider{}
	}
	e.roleProviders[key] = p
	e.routeMu.Unlock()
	return p, model
}

func normalizeAgentRoleKey(role string) string {
	r := strings.ToLower(strings.TrimSpace(role))
	r = strings.ReplaceAll(r, "-", "_")
	switch r {
	case "memory", "memory_extract", "memoryextraction":
		return "memory_extraction"
	case "compact":
		return "compaction"
	case "explore":
		return "explorer"
	case "verify":
		return "verifier"
	case "coder":
		return "worker"
	case "review":
		return "reviewer"
	}
	return r
}

// escalateModel advances the configured escalation/fallback chain and applies
// the next route to the live engine. Each route is tried at most once per
// process/turn chain; the return value reports whether a switch happened.
func (e *Engine) escalateModel(reason string) bool {
	if e == nil {
		return false
	}
	chain := e.Cfg.EscalationChain()
	if len(chain) == 0 {
		return false
	}
	for e.escalationStep < len(chain) {
		route := chain[e.escalationStep]
		e.escalationStep++
		provider := strings.ToLower(strings.TrimSpace(route.Provider))
		model := strings.TrimSpace(route.Model)
		if provider == "" && model == "" {
			continue
		}
		next := e.Cfg
		if provider != "" && provider != next.Provider {
			next.Provider = provider
			if pr, ok := config.Presets[provider]; ok {
				if next.BaseURL == "" || next.BaseURL == e.Cfg.BaseURL {
					next.BaseURL = pr.BaseURL
				}
				if model == "" {
					model = pr.Model
				}
			}
			next.APIKey = config.ResolveProviderAPIKey(next.DataDir, provider)
		}
		if model != "" {
			next.Model = model
		}
		if strings.TrimSpace(route.BaseURL) != "" {
			next.BaseURL = strings.TrimSpace(route.BaseURL)
		} else if provider != "" && provider != e.Cfg.Provider {
			next.BaseURL = ""
			if pr, ok := config.Presets[provider]; ok {
				next.BaseURL = pr.BaseURL
			}
		}
		if next.Provider == e.Cfg.Provider && next.Model == e.Cfg.Model && next.BaseURL == e.Cfg.BaseURL {
			continue
		}
		next.Provider = strings.ToLower(strings.TrimSpace(next.Provider))
		if err := e.ApplyConfig(next, false, false); err != nil {
			continue
		}
		// Escalation is a one-way chain per process; remember the reason for
		// trace/status consumers without feeding untrusted text into prompts.
		e.lastEscalationReason = reason
		return true
	}
	return false
}

// isRetryableProviderError recognizes 429/5xx/overload errors that should
// trigger model escalation after the provider retry budget is exhausted.
func isRetryableProviderError(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	for _, marker := range []string{"429", "too many requests", "rate limit", "rate_limit", "500", "502", "503", "504", "529", "overloaded", "service unavailable", "bad gateway", "gateway timeout"} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

func (e *Engine) escalationNotice(reason string) string {
	return fmt.Sprintf("[模型升级] 触发原因：%s，已切换到 %s/%s（fallback chain step %d）", reason, e.Cfg.Provider, e.Cfg.Model, e.escalationStep)
}
