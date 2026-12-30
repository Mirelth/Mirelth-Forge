package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMaxCostUSDResolutionCLIEnvFile(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	cwd := filepath.Join(root, "work")
	_ = os.MkdirAll(dataDir, 0o700)
	_ = os.MkdirAll(cwd, 0o755)
	// file config
	if err := os.WriteFile(filepath.Join(dataDir, "config.json"), []byte(`{"provider":"demo","maxCostUSD":2.5}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FORGE_MAX_COST_USD", "")
	cfg := Load(Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir})
	if cfg.MaxCostUSD != 2.5 {
		t.Fatalf("file maxCostUSD = %v, want 2.5", cfg.MaxCostUSD)
	}
	t.Setenv("FORGE_MAX_COST_USD", "1.25")
	cfg = Load(Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir})
	if cfg.MaxCostUSD != 1.25 {
		t.Fatalf("env maxCostUSD = %v, want 1.25", cfg.MaxCostUSD)
	}
	cfg = Load(Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, MaxCostUSD: 0.5})
	if cfg.MaxCostUSD != 0.5 {
		t.Fatalf("cli maxCostUSD = %v, want 0.5", cfg.MaxCostUSD)
	}
	if err := SaveNonSensitive(Config{MaxCostUSD: 3.5, DataDir: dataDir, Cwd: cwd}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dataDir, "config.json"))
	if !strings.Contains(string(raw), `"maxCostUSD": 3.5`) {
		t.Fatalf("SaveNonSensitive did not persist maxCostUSD: %s", raw)
	}
}
