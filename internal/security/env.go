package security

import "strings"

var exactSensitiveEnvKeys = map[string]bool{
	"FORGE_API_KEY":         true,
	"FORGE_AGUI_TOKEN":      true,
	"OPENAI_API_KEY":        true,
	"ANTHROPIC_API_KEY":     true,
	"GEMINI_API_KEY":        true,
	"GOOGLE_API_KEY":        true,
	"DEEPSEEK_API_KEY":      true,
	"DASHSCOPE_API_KEY":     true,
	"ZHIPU_API_KEY":         true,
	"MISTRAL_API_KEY":       true,
	"COHERE_API_KEY":        true,
	"AWS_SECRET_ACCESS_KEY": true,
	"AWS_ACCESS_KEY_ID":     true,
	"AWS_SESSION_TOKEN":     true,
	"GITHUB_TOKEN":          true,
	"GH_TOKEN":              true,
	"GITLAB_TOKEN":          true,
	"NPM_TOKEN":             true,
	"PYPI_API_TOKEN":        true,
	"DOCKER_PASSWORD":       true,
	"SLACK_BOT_TOKEN":       true,
	"SSH_AUTH_SOCK":         true,
	"PGPASSWORD":                     true,
	"VAULT_TOKEN":                    true,
	"AZURE_CLIENT_SECRET":            true,
	"DATABASE_URL":                   true,
	"REDIS_URL":                      true,
	"MONGODB_URI":                    true,
	"GOOGLE_APPLICATION_CREDENTIALS": true,
	"GCP_CREDENTIALS":                true,
	"HF_TOKEN":                       true,
	"HUGGINGFACE_TOKEN":              true,
	"CLOUDFLARE_API_TOKEN":           true,
	"VERCEL_TOKEN":                   true,
}

var sensitiveEnvSuffixes = []string{
	"_API_KEY",
	"_API_TOKEN",
	"_SECRET_KEY",
	"_ACCESS_TOKEN",
	"_AUTH_TOKEN",
	"_TOKEN",
	"_SECRET",
	"_PRIVATE_KEY",
	"_CLIENT_SECRET",
	"_PASSWORD",
	"_PASSWD",
}

// IsSensitiveEnvKey reports whether an environment variable name holds host
// credentials or API keys that must be stripped from child shell processes.
func IsSensitiveEnvKey(key string) bool {
	up := strings.ToUpper(strings.TrimSpace(key))
	if up == "" {
		return false
	}
	if exactSensitiveEnvKeys[up] {
		return true
	}
	for _, suf := range sensitiveEnvSuffixes {
		if strings.HasSuffix(up, suf) {
			return true
		}
	}
	return false
}

// SanitizeChildEnv returns a copy of env with host API keys, cloud secrets, and
// auth tokens removed so child shell commands (e.g. `env` / `printenv`) cannot
// exfiltrate host credentials.
func SanitizeChildEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if ok && IsSensitiveEnvKey(k) {
			continue
		}
		out = append(out, kv)
	}
	return out
}
