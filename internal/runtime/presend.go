package runtime

import (
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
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
// when a switch happened.
func (e *Engine) activateSensitiveRoute(reason string) (string, bool) {
	if e == nil {
		return "", false
	}
	route, ok := e.Cfg.SensitiveRouteFor()
	if !ok {
		return "", false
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
		return "", false
	}
	next := e.Cfg
	next.Provider = provider
	next.Model = model
	next.BaseURL = baseURL
	if provider != e.Cfg.Provider {
		next.APIKey = config.ResolveProviderAPIKey(next.DataDir, provider)
	}
	if err := e.ApplyConfig(next, false, false); err != nil {
		return "", false
	}
	return "[隐私路由] 检测到敏感/污点上下文（" + reason + "），已将后续模型请求路由到 " + provider + "/" + model + "（" + baseURL + "）", true
}

// maybeRouteSensitiveContext must be called before a turn's model calls.
func (e *Engine) maybeRouteSensitiveContext(userInput string, onThought func(string)) {
	sensitive, reason := e.contextHasSensitiveData(userInput)
	if !sensitive {
		return
	}
	if notice, ok := e.activateSensitiveRoute(reason); ok && onThought != nil {
		onThought(notice + "\n")
	}
}

var _ = synth.Usage{}
