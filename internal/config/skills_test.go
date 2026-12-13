package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func writeConfigJSON(t *testing.T, dir string, v any) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestResolveSkillSettingsFromFileAndEnv(t *testing.T) {
	t.Setenv("FORGE_EXTRA_SKILL_DIRS", "")
	t.Setenv("FORGE_DISABLED_SKILLS", "")
	dataDir := t.TempDir()
	cwd := t.TempDir()
	envDir := filepath.Join(t.TempDir(), "env-skills")
	writeConfigJSON(t, dataDir, fileConfig{
		ExtraSkillDirs: []string{"team", "~/shared"},
		DisabledSkills: []string{"Alpha", "beta", "alpha"},
	})
	t.Setenv("FORGE_EXTRA_SKILL_DIRS", envDir)
	t.Setenv("FORGE_DISABLED_SKILLS", "beta,gamma")

	got := ResolveSkillSettings(cwd, dataDir)
	if len(got.ExtraDirs) != 3 {
		t.Fatalf("ExtraDirs = %+v", got.ExtraDirs)
	}
	if got.ExtraDirs[0] != filepath.Join(cwd, "team") {
		t.Fatalf("relative extra dir should resolve against cwd: %q", got.ExtraDirs[0])
	}
	if !filepath.IsAbs(got.ExtraDirs[1]) || filepath.Base(got.ExtraDirs[1]) != "shared" {
		t.Fatalf("~ expansion failed: %q", got.ExtraDirs[1])
	}
	if got.ExtraDirs[2] != envDir {
		t.Fatalf("env extra dir missing: %+v", got.ExtraDirs)
	}
	if want := []string{"alpha", "beta", "gamma"}; !reflect.DeepEqual(got.Disabled, want) {
		t.Fatalf("Disabled = %+v, want %+v", got.Disabled, want)
	}
}

func TestLoadSkillFieldsAndMCPLazyDefault(t *testing.T) {
	t.Setenv("FORGE_EXTRA_SKILL_DIRS", "")
	t.Setenv("FORGE_DISABLED_SKILLS", "")
	t.Setenv("FORGE_MCP_LAZY", "")
	cwd := t.TempDir()
	dataDir := t.TempDir()
	writeConfigJSON(t, dataDir, fileConfig{
		Provider:       "demo",
		ExtraSkillDirs: []string{"team"},
		DisabledSkills: []string{"Nope"},
		MCPLazySchemas: boolPtr(false),
	})
	cfg := Load(Overrides{Cwd: cwd, DataDir: dataDir})
	if len(cfg.ExtraSkillDirs) != 1 || cfg.ExtraSkillDirs[0] != filepath.Join(cwd, "team") {
		t.Fatalf("ExtraSkillDirs = %+v", cfg.ExtraSkillDirs)
	}
	if len(cfg.DisabledSkills) != 1 || cfg.DisabledSkills[0] != "nope" {
		t.Fatalf("DisabledSkills = %+v", cfg.DisabledSkills)
	}
	if cfg.MCPLazySchemas {
		t.Fatal("mcpLazySchemas=false in config.json should disable lazy schemas")
	}

	// A fresh profile defaults lazy schemas on; FORGE_MCP_LAZY=off overrides.
	empty := t.TempDir()
	if !Load(Overrides{Cwd: cwd, DataDir: empty}).MCPLazySchemas {
		t.Fatal("MCP lazy schemas should default to true")
	}
	t.Setenv("FORGE_MCP_LAZY", "off")
	if Load(Overrides{Cwd: cwd, DataDir: empty}).MCPLazySchemas {
		t.Fatal("FORGE_MCP_LAZY=off should disable lazy schemas")
	}
}

func TestSaveNonSensitiveRoundTripsSkillSettings(t *testing.T) {
	t.Setenv("FORGE_EXTRA_SKILL_DIRS", "")
	t.Setenv("FORGE_DISABLED_SKILLS", "")
	t.Setenv("FORGE_MCP_LAZY", "")
	cwd := t.TempDir()
	dataDir := t.TempDir()
	cfg := Config{
		Provider:       "demo",
		MaxTurns:       8,
		Cwd:            cwd,
		DataDir:        dataDir,
		ExtraSkillDirs: []string{filepath.Join(cwd, "team")},
		DisabledSkills: []string{"secret-skill"},
		MCPLazySchemas: false,
	}
	if err := SaveNonSensitive(cfg); err != nil {
		t.Fatal(err)
	}
	loaded := Load(Overrides{Cwd: cwd, DataDir: dataDir})
	if len(loaded.ExtraSkillDirs) != 1 || loaded.ExtraSkillDirs[0] != filepath.Join(cwd, "team") {
		t.Fatalf("saved ExtraSkillDirs = %+v", loaded.ExtraSkillDirs)
	}
	if len(loaded.DisabledSkills) != 1 || loaded.DisabledSkills[0] != "secret-skill" {
		t.Fatalf("saved DisabledSkills = %+v", loaded.DisabledSkills)
	}
	if loaded.MCPLazySchemas {
		t.Fatal("saved mcpLazySchemas=false was not round-tripped")
	}
}

func boolPtr(v bool) *bool { return &v }
