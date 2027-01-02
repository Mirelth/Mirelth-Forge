package runtime

import (
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func init() {
	config.SetOutboundRedactor(security.RedactSecrets)
}

// contextHasSensitiveData reports whether the outgoing turn carries secrets
// (high-confidence redaction rules) or the session is tainted by untrusted data.
func (e *Engine) contextHasSensitiveData(userInput string) (bool, string) {
	if e == nil {
		return false, ""
	}
	if e.Guard != nil {
		if tainted, src := e.Guard.IsTainted(); tainted {
			src = strings.TrimSpace(src)
			if src == "" {
				src = "untrusted"
			}
			return true, "tainted:" + src
		}
	}
	if _, hits := security.RedactSecrets(userInput); hits > 0 {
		return true, "secret-in-prompt"
	}
	if e.Tree != nil {
		for _, n := range e.Tree.ActivePath() {
			if _, hits := security.RedactSecrets(n.Content); hits > 0 {
				return true, "secret-in-history"
			}
		}
	}
	return false, ""
}

// activateSensitiveRoute switches the live engine to the configured sensitive
// route (explicit SensitiveRoute, ZDR endpoint, or opt-in local Ollama) when
// sensitive or tainted context is detected. Returns a human-readable notice
// when a switch happened, or a non-nil error (fail-closed) when a sensitive
// route is configured but switching fails.
func (e *Engine) activateSensitiveRoute(reason string) (string, bool, error) {
	if e == nil {
		return "", false, nil
	}
	route, ok := e.Cfg.SensitiveRouteFor()
	if !ok {
		return "", false, nil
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
		return "", false, nil
	}
	next := e.Cfg
	next.Provider = provider
	next.Model = model
	next.BaseURL = baseURL
	if provider != e.Cfg.Provider {
		next.APIKey = config.ResolveProviderAPIKey(next.DataDir, provider)
	}
	if err := e.ApplyConfig(next, false, false); err != nil {
		return "", false, err
	}
	return "[隐私路由] 检测到敏感/污点上下文（" + reason + "），已将后续模型请求路由到 " + provider + "/" + model + "（" + baseURL + "）", true, nil
}

// SensitiveRouteBadge returns "LOCAL" or "ZDR" when the engine is currently
// routed to a sensitive-data endpoint, or "" otherwise.
func (e *Engine) SensitiveRouteBadge() string {
	if e == nil {
		return ""
	}
	route, ok := e.Cfg.SensitiveRouteFor()
	if !ok {
		return ""
	}
	prov := strings.ToLower(strings.TrimSpace(e.Cfg.Provider))
	base := strings.ToLower(strings.TrimSpace(e.Cfg.BaseURL))
	if route.BaseURL != "" && strings.EqualFold(strings.TrimSpace(e.Cfg.BaseURL), strings.TrimSpace(route.BaseURL)) {
		if prov == "ollama" || strings.HasPrefix(base, "http://localhost") || strings.HasPrefix(base, "http://127.0.0.1") || strings.HasPrefix(base, "http://[::1]") {
			return "LOCAL"
		}
		return "ZDR"
	}
	if route.Provider != "" && strings.EqualFold(prov, strings.TrimSpace(route.Provider)) {
		if prov == "ollama" {
			return "LOCAL"
		}
		return "ZDR"
	}
	return ""
}

// IsTainted reports whether the current turn guard is tainted by untrusted data.
func (e *Engine) IsTainted() bool {
	if e == nil || e.Guard == nil {
		return false
	}
	tainted, _ := e.Guard.IsTainted()
	return tainted
}

// maybeRouteSensitiveContext must be called before a turn's model calls.
// Returns a fail-closed error when a sensitive route is configured but cannot
// be activated.
func (e *Engine) maybeRouteSensitiveContext(userInput string, onThought func(string)) error {
	sensitive, reason := e.contextHasSensitiveData(userInput)
	if !sensitive {
		return nil
	}
	notice, ok, err := e.activateSensitiveRoute(reason)
	if err != nil {
		return err
	}
	if ok {
		if onThought != nil {
			onThought(notice + "\n")
		}
		if e.onToolEvent != nil {
			e.onToolEvent(ToolEvent{Phase: "notice", Detail: notice})
		}
	}
	return nil
}

var _ = synth.Usage{}
