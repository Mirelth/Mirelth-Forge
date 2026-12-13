package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/plugins"
)

func TestMain(m *testing.M) {
	// Keep every tools test away from the real ~/.agents library.
	dir, err := os.MkdirTemp("", "forge-agents-home-")
	if err == nil {
		_ = os.Setenv("FORGE_AGENTS_HOME", dir)
	}
	code := m.Run()
	if err == nil {
		_ = os.RemoveAll(dir)
	}
	os.Exit(code)
}

func writeTestSkill(t *testing.T, root, name, desc string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: " + name + "\ndescription: " + desc + "\n---\n\n# " + name + "\n\ninstructions for " + name
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func skillByName(skills []SkillSpec, name string) *SkillSpec {
	for i := range skills {
		if skills[i].Name == name {
			return &skills[i]
		}
	}
	return nil
}

func TestLoadSkillsDiscoversAgentsGitRootExtraAndProject(t *testing.T) {
	t.Setenv("FORGE_EXTRA_SKILL_DIRS", "")
	t.Setenv("FORGE_DISABLED_SKILLS", "")
	root := t.TempDir()
	userAgents := filepath.Join(root, "home", ".agents")
	t.Setenv("FORGE_AGENTS_HOME", userAgents)

	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	// git root and a nested package both carry .agents/skills.
	writeTestSkill(t, filepath.Join(repo, ".agents", "skills"), "root-skill", "root level")
	writeTestSkill(t, filepath.Join(repo, ".agents", "skills"), "dup", "root dup")
	writeTestSkill(t, filepath.Join(repo, "pkg", ".agents", "skills"), "pkg-skill", "pkg level")
	writeTestSkill(t, filepath.Join(repo, "pkg", ".agents", "skills"), "dup", "pkg dup")

	cwd := filepath.Join(repo, "pkg", "sub")
	if err := os.MkdirAll(filepath.Join(cwd, ".forge", "skills"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestSkill(t, filepath.Join(cwd, ".forge", "skills"), "project-only", "project level")
	// The nearest project library wins over the git-root .agents copy.
	writeTestSkill(t, filepath.Join(cwd, ".forge", "skills"), "root-skill", "project override")

	dataDir := filepath.Join(root, "home", ".forge")
	writeTestSkill(t, filepath.Join(userAgents, "skills"), "user-skill", "user level")
	extra := filepath.Join(root, "team-skills")
	writeTestSkill(t, extra, "extra-skill", "extra level")

	skills := LoadSkillsWithOptions(cwd, dataDir, []string{extra}, nil)
	for _, want := range []string{"root-skill", "pkg-skill", "dup", "project-only", "user-skill", "extra-skill"} {
		if skillByName(skills, want) == nil {
			t.Fatalf("missing skill %q in %+v", want, skills)
		}
	}
	if got := skillByName(skills, "dup"); got == nil || got.Description != "pkg dup" || got.Source != "project-agents" {
		t.Fatalf("nearest .agents/skills should win: %+v", got)
	}
	if got := skillByName(skills, "root-skill"); got == nil || got.Source != "project" || got.Description != "project override" {
		t.Fatalf("project .forge/skills should win: %+v", got)
	}
	if got := skillByName(skills, "user-skill"); got == nil || got.Source != "user" {
		t.Fatalf("~/.agents/skills source = %+v", got)
	}
	if got := skillByName(skills, "extra-skill"); got == nil || got.Source != "extra" {
		t.Fatalf("extra_skill_dirs source = %+v", got)
	}
}

func TestUserAgentsRootIgnoresCustomForgeHome(t *testing.T) {
	t.Setenv("FORGE_EXTRA_SKILL_DIRS", "")
	t.Setenv("FORGE_DISABLED_SKILLS", "")
	root := t.TempDir()
	userAgents := filepath.Join(root, "user-profile", ".agents")
	t.Setenv("FORGE_AGENTS_HOME", userAgents)
	writeTestSkill(t, filepath.Join(userAgents, "skills"), "user-only", "from user agents root")

	cwd := filepath.Join(root, "work")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	// A sibling of a custom FORGE_HOME must not be mistaken for ~/.agents.
	writeTestSkill(t, filepath.Join(root, ".agents", "skills"), "forge-home-sibling", "wrong root")
	dataDir := filepath.Join(root, "custom-forge-home")

	skills := LoadSkills(cwd, dataDir)
	if got := skillByName(skills, "user-only"); got == nil || got.Source != "user" {
		t.Fatalf("user-level skill missing under custom FORGE_HOME: %+v", skills)
	}
	if skillByName(skills, "forge-home-sibling") != nil {
		t.Fatalf("FORGE_HOME parent must not be used as ~/.agents: %+v", skills)
	}
}

func TestUserAgentsRootFallsBackToUserHomeDir(t *testing.T) {
	t.Setenv("FORGE_EXTRA_SKILL_DIRS", "")
	t.Setenv("FORGE_DISABLED_SKILLS", "")
	t.Setenv("FORGE_AGENTS_HOME", "")
	home := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	} else {
		t.Setenv("HOME", home)
	}
	writeTestSkill(t, filepath.Join(home, ".agents", "skills"), "home-skill", "from os.UserHomeDir")

	skills := LoadSkills(t.TempDir(), filepath.Join(t.TempDir(), "custom-forge-home"))
	if got := skillByName(skills, "home-skill"); got == nil || got.Source != "user" {
		t.Fatalf("os.UserHomeDir fallback for ~/.agents/skills failed: %+v", skills)
	}
}

func TestLoadSkillsDisabledAndConfigSettings(t *testing.T) {
	t.Setenv("FORGE_EXTRA_SKILL_DIRS", "")
	t.Setenv("FORGE_DISABLED_SKILLS", "")
	root := t.TempDir()
	t.Setenv("FORGE_AGENTS_HOME", filepath.Join(root, "agents-home"))

	cwd := filepath.Join(root, "work")
	extra := filepath.Join(cwd, "team-skills")
	dataDir := filepath.Join(root, "home", ".forge")
	writeTestSkill(t, extra, "cfg-extra", "configured extra")
	writeTestSkill(t, filepath.Join(cwd, ".forge", "skills"), "cfg-visible", "visible")
	writeTestSkill(t, filepath.Join(cwd, ".forge", "skills"), "cfg-disabled", "disabled")

	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgJSON := `{"extra_skill_dirs":["team-skills"],"disabled_skills":["cfg-disabled"]}`
	if err := os.WriteFile(filepath.Join(dataDir, "config.json"), []byte(cfgJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	skills := LoadSkills(cwd, dataDir)
	if skillByName(skills, "cfg-extra") == nil {
		t.Fatalf("extra_skill_dirs from config.json was not loaded: %+v", skills)
	}
	if skillByName(skills, "cfg-visible") == nil {
		t.Fatalf("visible project skill missing: %+v", skills)
	}
	if skillByName(skills, "cfg-disabled") != nil {
		t.Fatalf("disabled_skills was not applied: %+v", skills)
	}
}

func TestLoadSkillsPluginSkillsAndPromptFragment(t *testing.T) {
	t.Setenv("FORGE_EXTRA_SKILL_DIRS", "")
	t.Setenv("FORGE_DISABLED_SKILLS", "")
	root := t.TempDir()
	t.Setenv("FORGE_AGENTS_HOME", filepath.Join(root, "agents-home"))
	dataDir := filepath.Join(root, "home", ".forge")
	cwd := filepath.Join(root, "work")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}

	src := filepath.Join(root, "pkg")
	writeTestSkill(t, filepath.Join(src, "skills"), "acme-review", "acme review checklist")
	manifest := plugins.Manifest{
		Schema:       1,
		Name:         "acme",
		Version:      "1.0.0",
		Description:  "acme bundle",
		Skills:       []string{"skills"},
		SystemPrompt: "Plugin context: prefer the acme deployment checklist.",
		MCPServers: map[string]plugins.ManifestMCPServer{
			"acme-mcp": {URL: "https://mcp.example.com"},
		},
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, plugins.ManifestFile), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := plugins.InstallManifest(plugins.ManifestInstallOptions{
		SourceDir: src,
		DestDir:   filepath.Join(dataDir, "plugins"),
		Scope:     "global",
	})
	if err != nil {
		t.Fatalf("InstallManifest: %v", err)
	}
	if res.Trust != plugins.TrustLocal || res.Warning == "" {
		t.Fatalf("unsigned plugin should be local with warning: %+v", res)
	}

	skills := LoadSkills(cwd, dataDir)
	if got := skillByName(skills, "acme-review"); got == nil || got.Source != "plugin:acme" {
		t.Fatalf("plugin skill missing: %+v", skills)
	}
	frag := skillByName(skills, "plugin-acme-context")
	if frag == nil || !strings.Contains(frag.Inline, "acme deployment checklist") {
		t.Fatalf("plugin prompt fragment missing: %+v", frag)
	}

	tool := newUseSkillTool(cwd, dataDir)
	out, err := tool.fn(context.Background(), map[string]any{"name": "plugin-acme-context"})
	if err != nil || out == nil || out.IsError {
		t.Fatalf("use_skill inline fragment failed: %+v err=%v", out, err)
	}
	if !strings.Contains(out.Content, "prefer the acme deployment checklist") {
		t.Fatalf("inline fragment body missing: %+v", out)
	}
}
