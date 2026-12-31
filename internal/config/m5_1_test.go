package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPreSendRedactAndSensitiveRouteConfig(t *testing.T) {
	dir := t.TempDir()
	cfgDir := filepath.Join(dir, "data")
	_ = os.MkdirAll(cfgDir, 0o700)
	raw := `{"provider":"openai","model":"gpt-4o-mini","preSendRedact":true,"zdrEndpoint":"https://zdr.example/v1"}`
	if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FORGE_PRE_SEND_REDACT", "")
	t.Setenv("FORGE_ZDR_ENDPOINT", "")
	t.Setenv("FORGE_SENSITIVE_ROUTE", "")
	t.Setenv("FORGE_SENSITIVE_ROUTING", "")
	cfg := Load(Overrides{Provider: "openai", Model: "gpt-4o-mini", Cwd: dir, DataDir: cfgDir})
	if !cfg.PreSendRedact || cfg.ZDREndpoint != "https://zdr.example/v1" {
		t.Fatalf("cfg redaction/zdr = %+v", cfg)
	}
	if r, ok := cfg.SensitiveRouteFor(); !ok || r.BaseURL != "https://zdr.example/v1" || r.Model != "gpt-4o-mini" {
		t.Fatalf("SensitiveRouteFor = %+v ok=%v", r, ok)
	}
	t.Setenv("FORGE_SENSITIVE_ROUTE", "ollama/qwen2.5-coder:7b")
	cfg = Load(Overrides{Provider: "openai", Model: "gpt-4o-mini", Cwd: dir, DataDir: cfgDir})
	if r, ok := cfg.SensitiveRouteFor(); !ok || r.Provider != "ollama" || r.Model != "qwen2.5-coder:7b" {
		t.Fatalf("env sensitive route = %+v ok=%v", r, ok)
	}
}
