package config

import "testing"

func TestMaxTurnsPrecedence(t *testing.T) {
	dir := t.TempDir()
	base := Overrides{Provider: "demo", Cwd: dir, DataDir: dir}

	if got := Load(base).MaxTurns; got != 32 {
		t.Fatalf("default MaxTurns = %d, want 32", got)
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
	if got := Load(base).MaxTurns; got != 32 {
		t.Fatalf("invalid env MaxTurns = %d, want 32", got)
	}
}
