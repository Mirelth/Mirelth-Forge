package config

import (
	"encoding/json"
	"strings"
)

// ModelRoute pins a provider/model (and optional base URL) to one role or
// escalation step. A YAML-free JSON string form such as "deepseek/deepseek-chat"
// or a bare model id is accepted when unmarshaling.
type ModelRoute struct {
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
	BaseURL  string `json:"baseURL,omitempty"`
}

// UnmarshalJSON accepts either an object or a string route specification.
func (r *ModelRoute) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*r = ModelRoute{}
		return nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var spec string
		if err := json.Unmarshal(data, &spec); err != nil {
			return err
		}
		*r = ParseModelRouteSpec(spec)
		return nil
	}
	type alias ModelRoute
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*r = ModelRoute(a)
	return nil
}

// ParseModelRouteSpec parses "provider/model", "provider:model" or a bare model
// id. Provider prefixes are recognized only for known presets so OpenRouter
// ids such as "anthropic/claude-sonnet-4" stay model-only unless prefixed with
// "openrouter/".
func ParseModelRouteSpec(spec string) ModelRoute {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return ModelRoute{}
	}
	if strings.Contains(spec, "=") {
		parts := strings.SplitN(spec, "=", 2)
		role := strings.TrimSpace(parts[0])
		_ = role
		spec = strings.TrimSpace(parts[1])
	}
	for _, sep := range []string{"/", ":"} {
		if idx := strings.Index(spec, sep); idx > 0 {
			left := strings.ToLower(strings.TrimSpace(spec[:idx]))
			right := strings.TrimSpace(spec[idx+1:])
			if _, ok := Presets[left]; ok && right != "" {
				return ModelRoute{Provider: left, Model: right}
			}
		}
	}
	return ModelRoute{Model: spec}
}

func normalizeAgentRole(role string) string {
	r := strings.ToLower(strings.TrimSpace(role))
	r = strings.ReplaceAll(r, "-", "_")
	switch r {
	case "memory", "memory_extract", "memoryextraction":
		return "memory_extraction"
	case "compact", "compaction":
		return "compaction"
	case "explore", "explorer":
		return "explorer"
	case "verify", "verifier":
		return "verifier"
	case "coder", "worker":
		return "worker"
	case "review", "reviewer":
		return "reviewer"
	case "main", "default", "primary":
		return "main"
	}
	return r
}

// RoleRoute returns the configured route for a role/stage. The "main" role
// falls back to the active provider/model. Aliases such as memory-extraction or
// explorer are normalized.
func (c Config) RoleRoute(role string) (ModelRoute, bool) {
	key := normalizeAgentRole(role)
	if key == "main" {
		if c.Provider != "" || c.Model != "" {
			return ModelRoute{Provider: c.Provider, Model: c.Model, BaseURL: c.BaseURL}, true
		}
	}
	if len(c.AgentModels) == 0 {
		return ModelRoute{}, false
	}
	if r, ok := c.AgentModels[key]; ok && (r.Provider != "" || r.Model != "") {
		return r, true
	}
	// Also accept unnormalized keys written by the user.
	for k, r := range c.AgentModels {
		if normalizeAgentRole(k) == key && (r.Provider != "" || r.Model != "") {
			return r, true
		}
	}
	return ModelRoute{}, false
}

// EscalationChain returns the ordered escalation/fallback routes: the explicit
// escalationModel first, then each fallbackChain entry.
func (c Config) EscalationChain() []ModelRoute {
	var chain []ModelRoute
	if strings.TrimSpace(c.EscalationModel) != "" || strings.TrimSpace(c.EscalationProvider) != "" {
		r := ModelRoute{Provider: strings.TrimSpace(c.EscalationProvider), Model: strings.TrimSpace(c.EscalationModel)}
		if r.Provider == "" {
			r = ParseModelRouteSpec(r.Model)
		} else if strings.Contains(r.Model, "/") {
			if parsed := ParseModelRouteSpec(r.Model); parsed.Provider != "" {
				r = parsed
			}
		}
		if r.Provider != "" || r.Model != "" {
			chain = append(chain, r)
		}
	}
	for _, r := range c.FallbackChain {
		if r.Provider != "" || r.Model != "" {
			chain = append(chain, r)
		}
	}
	return chain
}

func resolveAgentModelRoutes(fc fileConfig) (map[string]ModelRoute, string, string, []ModelRoute) {
	routes := map[string]ModelRoute{}
	for k, r := range fc.AgentModels {
		if r.Provider != "" || r.Model != "" {
			routes[normalizeAgentRole(k)] = r
		}
	}
	if raw := strings.TrimSpace(envString("FORGE_AGENT_MODELS")); raw != "" {
		var parsed map[string]ModelRoute
		if json.Unmarshal([]byte(raw), &parsed) == nil {
			for k, r := range parsed {
				if r.Provider != "" || r.Model != "" {
					routes[normalizeAgentRole(k)] = r
				}
			}
		}
	}
	escalationModel := strings.TrimSpace(fc.EscalationModel)
	escalationProvider := strings.TrimSpace(fc.EscalationProvider)
	if v := strings.TrimSpace(envString("FORGE_ESCALATION_MODEL")); v != "" {
		escalationModel = v
		escalationProvider = ""
	}
	fallback := append([]ModelRoute(nil), fc.FallbackChain...)
	if raw := strings.TrimSpace(envString("FORGE_FALLBACK_CHAIN")); raw != "" {
		fallback = nil
		for _, part := range strings.Split(raw, ",") {
			if r := ParseModelRouteSpec(part); r.Provider != "" || r.Model != "" {
				fallback = append(fallback, r)
			}
		}
	}
	if len(routes) == 0 {
		routes = nil
	}
	return routes, escalationModel, escalationProvider, fallback
}
