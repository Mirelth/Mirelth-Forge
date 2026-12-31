package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAgentModelRoutesResolutionAndEscalationChain(t *testing.T) {
	dir := t.TempDir()
	cfgDir := filepath.Join(dir, "data")
	_ = os.MkdirAll(cfgDir, 0o700)
	raw := `{
	  "provider":"openai","model":"gpt-4o-mini",
	  "agentModels":{
	    "memory-extraction":"deepseek/deepseek-chat",
	    "compaction":{"provider":"openai","model":"gpt-4o-mini"},
	    "explorer":"openai/gpt-4o-mini",
	    "verifier":{"model":"claude-sonnet-4-5"}
	  },
	  "escalationModel":"anthropic/claude-sonnet-4-5",
	  "fallbackChain":["openai/gpt-4o",{"provider":"openrouter","model":"anthropic/claude-sonnet-4"}]
	}`
	if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FORGE_AGENT_MODELS", "")
	t.Setenv("FORGE_ESCALATION_MODEL", "")
	t.Setenv("FORGE_FALLBACK_CHAIN", "")
	cfg := Load(Overrides{Provider: "openai", Model: "gpt-4o-mini", Cwd: dir, DataDir: cfgDir})
	if r, ok := cfg.RoleRoute("memory-extraction"); !ok || r.Provider != "deepseek" || r.Model != "deepseek-chat" {
		t.Fatalf("memory route = %+v ok=%v", r, ok)
	}
	if r, ok := cfg.RoleRoute("compaction"); !ok || r.Provider != "openai" || r.Model != "gpt-4o-mini" {
		t.Fatalf("compaction route = %+v ok=%v", r, ok)
	}
	if r, ok := cfg.RoleRoute("verifier"); !ok || r.Model != "claude-sonnet-4-5" || r.Provider != "" {
		t.Fatalf("verifier route = %+v ok=%v", r, ok)
	}
	if r, ok := cfg.RoleRoute("explorer"); !ok || r.Provider != "openai" || r.Model != "gpt-4o-mini" {
		t.Fatalf("explorer route = %+v ok=%v", r, ok)
	}
	chain := cfg.EscalationChain()
	if len(chain) != 3 || chain[0].Provider != "anthropic" || chain[0].Model != "claude-sonnet-4-5" ||
		chain[1].Provider != "openai" || chain[1].Model != "gpt-4o" ||
		chain[2].Provider != "openrouter" || chain[2].Model != "anthropic/claude-sonnet-4" {
		t.Fatalf("escalation chain = %+v", chain)
	}

	// Env overrides config file.
	t.Setenv("FORGE_AGENT_MODELS", `{"compaction":"openai/gpt-4.1-mini","explorer":{"provider":"deepseek","model":"deepseek-chat"}}`)
	t.Setenv("FORGE_ESCALATION_MODEL", "openai/o3")
	t.Setenv("FORGE_FALLBACK_CHAIN", "anthropic/claude-opus-4-1,openai/gpt-4.1")
	cfg = Load(Overrides{Provider: "openai", Model: "gpt-4o-mini", Cwd: dir, DataDir: cfgDir})
	if r, _ := cfg.RoleRoute("compaction"); r.Model != "gpt-4.1-mini" {
		t.Fatalf("env compaction route = %+v", r)
	}
	if r, _ := cfg.RoleRoute("explorer"); r.Provider != "deepseek" || r.Model != "deepseek-chat" {
		t.Fatalf("env explorer route = %+v", r)
	}
	chain = cfg.EscalationChain()
	if len(chain) != 3 || chain[0].Model != "o3" || chain[1].Model != "claude-opus-4-1" || chain[2].Model != "gpt-4.1" {
		t.Fatalf("env escalation chain = %+v", chain)
	}
	if r, ok := cfg.RoleRoute("main"); !ok || r.Model != "gpt-4o-mini" {
		t.Fatalf("main route = %+v", r)
	}
	if _, err := os.Stat(filepath.Join(cfgDir, "config.json")); err != nil {
		t.Fatal(err)
	}
}
