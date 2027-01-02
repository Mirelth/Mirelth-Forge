package security

import (
	"strings"
	"testing"
)

func TestSensitiveEnvKeyCoverage(t *testing.T) {
	sensitive := []string{
		"FORGE_API_KEY", "OPENAI_API_KEY", "AWS_SECRET_ACCESS_KEY", "AWS_ACCESS_KEY_ID",
		"GITHUB_TOKEN", "GITLAB_TOKEN", "SSH_AUTH_SOCK", "PGPASSWORD",
		"PG_DB_PASSWORD", "MYSQL_PASSWORD", "DOCKER_PASSWORD", "VAULT_TOKEN",
		"SOME_CLIENT_SECRET", "MY_SERVICE_PASSWD",
		"DATABASE_URL", "REDIS_URL", "MONGODB_URI",
		"GOOGLE_APPLICATION_CREDENTIALS", "GCP_CREDENTIALS",
		"HF_TOKEN", "HUGGINGFACE_TOKEN", "CLOUDFLARE_API_TOKEN", "VERCEL_TOKEN",
		"CUSTOM_API_TOKEN", "SERVICE_TOKEN", "WEBHOOK_SECRET",
	}
	for _, k := range sensitive {
		if !IsSensitiveEnvKey(k) {
			t.Errorf("IsSensitiveEnvKey(%q) = false, want true", k)
		}
	}
	for _, k := range []string{"PATH", "HOME", "GIT_AUTHOR_NAME", "LANG", "TERM", "HTTP_PROXY"} {
		if IsSensitiveEnvKey(k) {
			t.Errorf("IsSensitiveEnvKey(%q) = true, want false", k)
		}
	}
}

func TestSanitizeChildEnvStripsCredentialsAndKeepsOthers(t *testing.T) {
	env := []string{
		"PATH=/usr/bin",
		"HOME=/home/user",
		"GITLAB_TOKEN=glpat-secret",
		"PG_DB_PASSWORD=hunter2",
		"SSH_AUTH_SOCK=/tmp/ssh-agent.sock",
		"AWS_ACCESS_KEY_ID=AKIAEXAMPLE",
		"OPENAI_API_KEY=sk-secret",
		"TERM=xterm",
	}
	got := SanitizeChildEnv(env)
	joined := strings.Join(got, "\n")
	for _, secret := range []string{"GITLAB_TOKEN", "PG_DB_PASSWORD", "SSH_AUTH_SOCK", "AWS_ACCESS_KEY_ID", "OPENAI_API_KEY"} {
		if strings.Contains(joined, secret) {
			t.Errorf("SanitizeChildEnv leaked %s: %v", secret, got)
		}
	}
	for _, keep := range []string{"PATH=/usr/bin", "HOME=/home/user", "TERM=xterm"} {
		if !strings.Contains(joined, keep) {
			t.Errorf("SanitizeChildEnv dropped non-sensitive %s: %v", keep, got)
		}
	}
}
