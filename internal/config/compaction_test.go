package config

import (
	"os"
	"path/filepath"
	"testing"
)

func clearCompactionEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"FORGE_COMPACTION_TRIGGER_RATIO",
		"FORGE_COMPACTION_RESERVED_TOKENS",
		"FORGE_COMPACTION_KEEP_RECENT_TOKENS",
		"FORGE_COMPACTION_MODEL",
	} {
		t.Setenv(key, "")
	}
}

func TestCompactionDefaults(t *testing.T) {
	clearCompactionEnv(t)
	tmp := t.TempDir()
	cfg := Load(Overrides{Provider: "demo", DataDir: tmp, Cwd: tmp})

	if cfg.Compaction.TriggerRatio != DefaultCompactionTriggerRatio {
		t.Fatalf("triggerRatio = %v, want %v", cfg.Compaction.TriggerRatio, DefaultCompactionTriggerRatio)
	}
	if cfg.Compaction.KeepRecentTokens != DefaultCompactionKeepRecentTokens {
		t.Fatalf("keepRecentTokens = %d, want %d", cfg.Compaction.KeepRecentTokens, DefaultCompactionKeepRecentTokens)
	}
	if cfg.Compaction.ReservedTokens != 0 || cfg.Compaction.Model != "" {
		t.Fatalf("unexpected defaults: %+v", cfg.Compaction)
	}
	if got := cfg.Compaction.EffectiveReservedTokens(128000); got != 2560 {
		t.Fatalf("2%% reserved for 128k = %d, want 2560", got)
	}
	if got := cfg.Compaction.EffectiveReservedTokens(32000); got != 2048 {
		t.Fatalf("minimum reserved = %d, want 2048", got)
	}
}

func TestCompactionFileAndEnvOverrides(t *testing.T) {
	clearCompactionEnv(t)
	tmp := t.TempDir()
	raw := `{"provider":"demo","compaction":{"triggerRatio":0.9,"reservedTokens":4096,"keepRecentTokens":30000,"model":"cheap-compactor"}}`
	if err := os.WriteFile(filepath.Join(tmp, "config.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := Load(Overrides{Provider: "demo", DataDir: tmp, Cwd: tmp})
	if cfg.Compaction.TriggerRatio != 0.9 || cfg.Compaction.ReservedTokens != 4096 ||
		cfg.Compaction.KeepRecentTokens != 30000 || cfg.Compaction.Model != "cheap-compactor" {
		t.Fatalf("file compaction config not loaded: %+v", cfg.Compaction)
	}

	t.Setenv("FORGE_COMPACTION_TRIGGER_RATIO", "0.75")
	t.Setenv("FORGE_COMPACTION_RESERVED_TOKENS", "1024")
	t.Setenv("FORGE_COMPACTION_KEEP_RECENT_TOKENS", "8000")
	t.Setenv("FORGE_COMPACTION_MODEL", "env-compactor")
	cfg = Load(Overrides{Provider: "demo", DataDir: tmp, Cwd: tmp})
	if cfg.Compaction.TriggerRatio != 0.75 || cfg.Compaction.ReservedTokens != 1024 ||
		cfg.Compaction.KeepRecentTokens != 8000 || cfg.Compaction.Model != "env-compactor" {
		t.Fatalf("env compaction config not applied: %+v", cfg.Compaction)
	}

	// Invalid env values must keep the file/default values instead of zeroing them.
	t.Setenv("FORGE_COMPACTION_TRIGGER_RATIO", "nope")
	t.Setenv("FORGE_COMPACTION_KEEP_RECENT_TOKENS", "-5")
	cfg = Load(Overrides{Provider: "demo", DataDir: tmp, Cwd: tmp})
	if cfg.Compaction.TriggerRatio != 0.9 || cfg.Compaction.KeepRecentTokens != 30000 {
		t.Fatalf("invalid env values changed config: %+v", cfg.Compaction)
	}
}

func TestCompactionSaveRoundTrip(t *testing.T) {
	clearCompactionEnv(t)
	tmp := t.TempDir()
	cfg := Load(Overrides{Provider: "demo", DataDir: tmp, Cwd: tmp})
	cfg.Compaction = CompactionOptions{
		TriggerRatio:     0.92,
		ReservedTokens:   3072,
		KeepRecentTokens: 24000,
		Model:            "summary-model",
	}
	if err := SaveNonSensitive(cfg); err != nil {
		t.Fatal(err)
	}

	reloaded := Load(Overrides{Provider: "demo", DataDir: tmp, Cwd: tmp})
	if reloaded.Compaction != cfg.Compaction {
		t.Fatalf("compaction round trip mismatch: %+v != %+v", reloaded.Compaction, cfg.Compaction)
	}
}

func TestNormalizeCompactionOptionsClamps(t *testing.T) {
	got := NormalizeCompactionOptions(CompactionOptions{TriggerRatio: 2, KeepRecentTokens: -1, ReservedTokens: -10})
	if got.TriggerRatio != 0.99 {
		t.Fatalf("high trigger ratio = %v, want 0.99", got.TriggerRatio)
	}
	if got.KeepRecentTokens != DefaultCompactionKeepRecentTokens {
		t.Fatalf("keepRecentTokens = %d, want default", got.KeepRecentTokens)
	}
	if got.ReservedTokens != 0 {
		t.Fatalf("reservedTokens = %d, want 0", got.ReservedTokens)
	}
	got = NormalizeCompactionOptions(CompactionOptions{TriggerRatio: 0.1})
	if got.TriggerRatio != 0.5 {
		t.Fatalf("low trigger ratio = %v, want 0.5", got.TriggerRatio)
	}
}
