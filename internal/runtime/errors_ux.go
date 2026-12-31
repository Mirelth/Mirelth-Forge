package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
)

// UserErrorInfo describes a formatted, actionable error for TUI, TernUI, REPL,
// and headless CLI surfaces.
type UserErrorInfo struct {
	Summary   string
	Hint      string
	Retryable bool
	IsCancel  bool
}

// FormatString formats Summary and Hint into a concise human-readable message.
func (u UserErrorInfo) FormatString() string {
	if u.Hint == "" {
		return u.Summary
	}
	return u.Summary + "\n" + i18n.T("建议：") + u.Hint
}

// FormatUserError translates raw Go, HTTP, sandbox, auth, and budget errors
// into structured summaries with concrete next-step hints.
func FormatUserError(err error, cfg config.Config) UserErrorInfo {
	if err == nil {
		return UserErrorInfo{}
	}
	if errors.Is(err, context.Canceled) {
		return UserErrorInfo{
			Summary:   i18n.T("已中止本轮推理"),
			Retryable: false,
			IsCancel:  true,
		}
	}
	raw := strings.TrimSpace(err.Error())
	low := strings.ToLower(raw)

	// Budget fuse — retrying immediately hits the exact same ceiling.
	if strings.Contains(raw, "最大费用上限") || strings.Contains(low, "max cost") || strings.Contains(low, "budget exceeded") || strings.Contains(low, "cost fuse") {
		nextLimit := cfg.MaxCostUSD * 2
		if nextLimit <= 0 {
			nextLimit = 1.0
		}
		return UserErrorInfo{
			Summary:   raw,
			Hint:      fmt.Sprintf(i18n.T("已触发费用硬熔断；继续执行请提高预算：forge --continue --max-cost-usd %.2f"), nextLimit),
			Retryable: false,
		}
	}

	// Auth / missing API key / 401 / 403
	if strings.Contains(low, "http 401") || strings.Contains(low, "http 403") || strings.Contains(low, "unauthorized") ||
		strings.Contains(low, "invalid api key") || strings.Contains(low, "incorrect api key") ||
		strings.Contains(low, "authentication") || strings.Contains(raw, "未配置 API Key") || strings.Contains(raw, "未检测到") {
		envName := "FORGE_API_KEY"
		if pr, ok := config.Presets[strings.ToLower(cfg.Provider)]; ok && pr.KeyEnv != "" && pr.KeyEnv != "FORGE_API_KEY" {
			envName = pr.KeyEnv + " / FORGE_API_KEY"
		}
		return UserErrorInfo{
			Summary:   raw,
			Hint:      fmt.Sprintf(i18n.T("鉴权失败：请检查 %s，或在 TUI 内按 Ctrl+G / 输入 /setup 重新配置。"), envName),
			Retryable: false,
		}
	}

	// Rate limit / quota (429)
	if strings.Contains(low, "http 429") || strings.Contains(low, "rate limit") || strings.Contains(low, "too many requests") || strings.Contains(low, "insufficient_quota") || strings.Contains(low, "quota") {
		if strings.Contains(low, "quota") || strings.Contains(low, "insufficient_quota") || strings.Contains(low, "billing") {
			return UserErrorInfo{
				Summary:   raw,
				Hint:      i18n.T("账户额度不足或已欠费；请检查服务商账单，或使用 /model / /provider 切换备用模型。"),
				Retryable: false,
			}
		}
		return UserErrorInfo{
			Summary:   raw,
			Hint:      i18n.T("触发速率限制（429）；请稍后按 [重试]，或使用 /model 切换至备用模型。"),
			Retryable: true,
		}
	}

	// Model not found (404)
	if strings.Contains(low, "http 404") || strings.Contains(low, "model_not_found") || strings.Contains(low, "does not exist") {
		return UserErrorInfo{
			Summary:   raw,
			Hint:      fmt.Sprintf(i18n.T("未找到模型或接口路径（当前：%s / %s）；请运行 forge models 或使用 /model 确认名称与 Base URL。"), cfg.Provider, cfg.Model),
			Retryable: false,
		}
	}

	// Timeout / deadline exceeded
	if errors.Is(err, context.DeadlineExceeded) || strings.Contains(low, "deadline exceeded") || strings.Contains(low, "timed out") || strings.Contains(low, "timeout") {
		return UserErrorInfo{
			Summary:   raw,
			Hint:      i18n.T("请求超时；可点击 [重试]、检查网络/代理，或调大超时配置。"),
			Retryable: true,
		}
	}

	// TLS / x509 certificate error
	if strings.Contains(low, "x509:") || strings.Contains(low, "certificate") || strings.Contains(low, "tls:") {
		return UserErrorInfo{
			Summary:   raw,
			Hint:      i18n.T("TLS 证书校验失败；如在企业代理内网环境，请配置 SSL_CERT_FILE 指向根证书。"),
			Retryable: false,
		}
	}

	// Connection refused / DNS / network
	if strings.Contains(low, "connection refused") || strings.Contains(low, "no such host") || strings.Contains(low, "dial tcp") {
		if strings.EqualFold(cfg.Provider, "ollama") {
			return UserErrorInfo{
				Summary:   raw,
				Hint:      i18n.T("无法连接本地 Ollama；请确认 `ollama serve` 已启动，或检查 --base-url。"),
				Retryable: true,
			}
		}
		return UserErrorInfo{
			Summary:   raw,
			Hint:      i18n.T("网络连接失败；请检查 --base-url、代理设置（HTTP_PROXY/HTTPS_PROXY）或网络连通性。"),
			Retryable: true,
		}
	}

	// Sandbox / permission denied
	if strings.Contains(raw, "超出工作目录") || strings.Contains(low, "permission denied") || strings.Contains(low, "eacces") || strings.Contains(low, "eperm") {
		return UserErrorInfo{
			Summary:   raw,
			Hint:      fmt.Sprintf(i18n.T("受到沙箱或权限限制（当前工作区：%s）；如需跨目录请调整 --cwd，如需出站请传 --sandbox-egress-allow。"), cfg.Cwd),
			Retryable: false,
		}
	}

	return UserErrorInfo{
		Summary:   raw,
		Retryable: true,
	}
}
