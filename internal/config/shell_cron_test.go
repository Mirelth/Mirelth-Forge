package config

import (
	"path/filepath"
	"testing"
)

func TestShellTimeoutAndCronConfigDefaults(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")

	cfg := Load(Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir})
	if cfg.ShellTimeout != 120 {
		t.Fatalf("ShellTimeout default = %d, want 120", cfg.ShellTimeout)
	}
	if cfg.CronMaxTasks != 50 {
		t.Fatalf("CronMaxTasks default = %d, want 50", cfg.CronMaxTasks)
	}
	if cfg.CronTTLDays != 7 {
		t.Fatalf("CronTTLDays default = %d, want 7", cfg.CronTTLDays)
	}

	cfg.ShellTimeout = 45
	cfg.CronMaxTasks = 10
	cfg.CronTTLDays = 3
	if err := SaveNonSensitive(cfg); err != nil {
		t.Fatalf("SaveNonSensitive: %v", err)
	}
	reloaded := Load(Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir})
	if reloaded.ShellTimeout != 45 || reloaded.CronMaxTasks != 10 || reloaded.CronTTLDays != 3 {
		t.Fatalf("round trip lost settings: shell=%d cronMax=%d cronTTL=%d",
			reloaded.ShellTimeout, reloaded.CronMaxTasks, reloaded.CronTTLDays)
	}
}

func TestShellTimeoutAndCronNormalization(t *testing.T) {
	cases := []struct {
		name string
		got  int
		want int
	}{
		{"shell zero", NormalizeShellTimeout(0), 120},
		{"shell negative", NormalizeShellTimeout(-5), 120},
		{"shell low", NormalizeShellTimeout(1), 1},
		{"shell high", NormalizeShellTimeout(9999), 600},
		{"cron max zero", NormalizeCronMaxTasks(0), 50},
		{"cron max high", NormalizeCronMaxTasks(500), 50},
		{"cron max low", NormalizeCronMaxTasks(5), 5},
		{"cron ttl zero", NormalizeCronTTLDays(0), 7},
		{"cron ttl high", NormalizeCronTTLDays(500), 90},
		{"cron ttl low", NormalizeCronTTLDays(2), 2},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Fatalf("%s = %d, want %d", tc.name, tc.got, tc.want)
		}
	}
}

func TestShellTimeoutAndCronEnvOverrides(t *testing.T) {
	root := t.TempDir()
	t.Setenv("FORGE_SHELL_TIMEOUT", "30")
	t.Setenv("FORGE_CRON_MAX_TASKS", "7")
	t.Setenv("FORGE_CRON_TTL_DAYS", "2")

	cfg := Load(Overrides{Provider: "demo", Cwd: filepath.Join(root, "work"), DataDir: filepath.Join(root, "data")})
	if cfg.ShellTimeout != 30 || cfg.CronMaxTasks != 7 || cfg.CronTTLDays != 2 {
		t.Fatalf("env overrides ignored: shell=%d cronMax=%d cronTTL=%d",
			cfg.ShellTimeout, cfg.CronMaxTasks, cfg.CronTTLDays)
	}

	t.Setenv("FORGE_SHELL_TIMEOUT", "not-a-number")
	cfg = Load(Overrides{Provider: "demo", Cwd: filepath.Join(root, "work"), DataDir: filepath.Join(root, "data2")})
	if cfg.ShellTimeout != 120 {
		t.Fatalf("invalid env should fall back to the default, got %d", cfg.ShellTimeout)
	}
}
