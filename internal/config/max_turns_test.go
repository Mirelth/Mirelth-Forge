package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMaxTurnsPrecedence(t *testing.T) {
	dir := t.TempDir()
	base := Overrides{Provider: "demo", Cwd: dir, DataDir: dir}

	if DefaultMaxTurns != 128 {
		t.Fatalf("DefaultMaxTurns = %d, want 128", DefaultMaxTurns)
	}
	if got := Load(base).MaxTurns; got != 128 {
		t.Fatalf("default MaxTurns = %d, want 128", got)
	}
	t.Setenv("FORGE_MAX_TURNS", "70")
	if got := Load(base).MaxTurns; got != 70 {
		t.Fatalf("env MaxTurns = %d, want 70", got)
	}
	ov := base
	ov.MaxTurns = 9
	if got := Load(ov).MaxTurns; got != 9 {
		t.Fatalf("override MaxTurns = %d, want 9", got)
	}
	t.Setenv("FORGE_MAX_TURNS", "not-a-number")
	if got := Load(base).MaxTurns; got != DefaultMaxTurns {
		t.Fatalf("invalid env MaxTurns = %d, want %d", got, DefaultMaxTurns)
	}
	t.Setenv("FORGE_MAX_TURNS", "")
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"maxTurns": 55}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Load(base).MaxTurns; got != 55 {
		t.Fatalf("config.json MaxTurns = %d, want 55", got)
	}
	if t.Setenv("FORGE_MAX_TURNS", "64"); Load(base).MaxTurns != 64 {
		t.Fatalf("env should win over config.json")
	}
	if got := Load(ov).MaxTurns; got != 9 {
		t.Fatalf("override should win over env/config.json, got %d", got)
	}
}

func TestMaxTurnsBounds(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name string
		ov   Overrides
		env  string
		want int
	}{
		{"override caps at 500", Overrides{MaxTurns: 900}, "", 500},
		{"env caps at 500", Overrides{}, "900", 500},
		{"override ignores non-positive", Overrides{MaxTurns: -3}, "", DefaultMaxTurns},
		{"env rejects zero", Overrides{}, "0", DefaultMaxTurns},
		{"env accepts 1", Overrides{}, "1", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FORGE_MAX_TURNS", tc.env)
			ov := tc.ov
			ov.Provider = "demo"
			ov.Cwd = dir
			ov.DataDir = dir
			if got := Load(ov).MaxTurns; got != tc.want {
				t.Fatalf("MaxTurns = %d, want %d", got, tc.want)
			}
		})
	}
}
