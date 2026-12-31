package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/plugins"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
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

	if !security.TrustProjectInstructions(config.Config{Cwd: cwd, DataDir: dataDir}) {
		t.Fatal("TrustProjectInstructions failed")
	}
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

	if !security.TrustProjectInstructions(config.Config{Cwd: cwd, DataDir: dataDir}) {
		t.Fatal("TrustProjectInstructions failed")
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

func skillIndexOrder(t *testing.T, index string) []string {
	t.Helper()
	var names []string
	for _, line := range strings.Split(index, "\n") {
		if !strings.HasPrefix(line, "- ") {
			continue
		}
		rest := strings.TrimPrefix(line, "- ")
		name, _, ok := strings.Cut(rest, ":")
		if !ok {
			t.Fatalf("malformed skill index line: %q", line)
		}
		names = append(names, name)
	}
	return names
}

func assertSameIndexEntries(t *testing.T, got, want string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("skill index byte length changed: got %d, want %d\n%s", len(got), len(want), got)
	}
	counts := map[string]int{}
	for _, line := range strings.Split(want, "\n") {
		counts[line]++
	}
	for _, line := range strings.Split(got, "\n") {
		counts[line]--
	}
	for line, n := range counts {
		if n != 0 {
			t.Fatalf("skill index entries changed for %q (delta %d); ranking must only reorder", line, n)
		}
	}
}

func TestSkillIndexTextRanksMatchingFeatureFileStacks(t *testing.T) {
	base := []SkillSpec{
		{Name: "code-review", Description: "Review a diff or pull request for correctness."},
		{Name: "go-concurrency", Description: "Design and review goroutines, channels, and contexts safely."},
		{Name: "typescript-types", Description: "Make TypeScript types precise in a TS/JS codebase."},
		{Name: "python-packaging", Description: "Package, pin, and reproduce Python environments cleanly."},
		{Name: "rust-async", Description: "Design Rust async tasks and Cargo workspace layout."},
		{Name: "container-deploy", Description: "Write Dockerfiles and Kubernetes deployment manifests."},
		{Name: "makefile-tuning", Description: "Speed up Makefile builds."},
	}
	emptyDir := t.TempDir()
	wantAll := SkillIndexText(base, emptyDir)
	if wantAll == "" {
		t.Fatal("SkillIndexText returned empty for non-empty skills")
	}
	if got := skillIndexOrder(t, wantAll); strings.Join(got, ",") != "code-review,go-concurrency,typescript-types,python-packaging,rust-async,container-deploy,makefile-tuning" {
		t.Fatalf("empty workspace must preserve caller order, got %v", got)
	}

	cases := []struct {
		file       string
		wantTop    []string
		wantBefore string
	}{
		{"go.mod", []string{"go-concurrency"}, "code-review"},
		{"package.json", []string{"typescript-types"}, "code-review"},
		{"Cargo.toml", []string{"rust-async"}, "code-review"},
		{"pyproject.toml", []string{"python-packaging"}, "code-review"},
		{"Dockerfile", []string{"container-deploy"}, "code-review"},
		{"Makefile", []string{"makefile-tuning"}, "code-review"},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, tc.file), []byte("marker\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			got := SkillIndexText(base, dir)
			assertSameIndexEntries(t, got, wantAll)
			order := skillIndexOrder(t, got)
			if len(order) != len(base) {
				t.Fatalf("skill index dropped entries: %v", order)
			}
			for i, want := range tc.wantTop {
				if order[i] != want {
					t.Fatalf("%s: index[%d] = %q, want %q (order=%v)", tc.file, i, order[i], want, order)
				}
			}
			topCount := len(tc.wantTop)
			if order[topCount] != tc.wantBefore {
				t.Fatalf("%s: unmatched skills must keep caller order: index[%d] = %q, want %q (order=%v)", tc.file, topCount, order[topCount], tc.wantBefore, order)
			}
		})
	}

	// Feature files are only recognized at the workspace top level.
	nested := t.TempDir()
	if err := os.MkdirAll(filepath.Join(nested, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "sub", "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := SkillIndexText(base, nested); got != wantAll {
		t.Fatalf("nested feature file must not change ranking: %v", skillIndexOrder(t, got))
	}
}

func TestSkillIndexTextMultipleStacksAndWholeTokenMatching(t *testing.T) {
	base := []SkillSpec{
		{Name: "category-notes", Description: "Categorize algorithms and catalog entries."},
		{Name: "code-review", Description: "Review a diff for correctness."},
		{Name: "python-packaging", Description: "Package Python environments cleanly."},
		{Name: "go-concurrency", Description: "Design goroutines and shared state safely."},
	}
	dir := t.TempDir()
	for _, name := range []string{"go.mod", "pyproject.toml"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("marker\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := SkillIndexText(base, dir)
	order := skillIndexOrder(t, got)
	// go-concurrency matches both "go" and "goroutines", so it ranks first;
	// python-packaging matches next; whole-token matching keeps category-notes
	// ("category"/"algorithms") out of the promoted prefix.
	want := []string{"go-concurrency", "python-packaging", "category-notes", "code-review"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("multi-stack order = %v, want %v", order, want)
	}
	assertSameIndexEntries(t, got, SkillIndexText(base, t.TempDir()))
}

func TestSkillIndexTextDefaultsToWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Cargo.toml"), []byte("[package]\nname = \"x\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	skills := []SkillSpec{
		{Name: "code-review", Description: "Review a diff."},
		{Name: "rust-async", Description: "Design Rust async tasks."},
	}
	order := skillIndexOrder(t, SkillIndexText(skills))
	if len(order) != 2 || order[0] != "rust-async" {
		t.Fatalf("default cwd ranking failed: %v", order)
	}
}

func TestSkillIndexTextEmpty(t *testing.T) {
	if got := SkillIndexText(nil, t.TempDir()); got != "" {
		t.Fatalf("empty skills must render empty index, got %q", got)
	}
}

func TestH02ProjectSkillsTrustGateAndUseSkillTaint(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "home")
	_ = os.MkdirAll(cwd, 0o755)
	writeTestSkill(t, filepath.Join(cwd, ".forge", "skills"), "proj-skill", "project skill")
	// Untrusted repository instruction file blocks project skills.
	_ = os.WriteFile(filepath.Join(cwd, "AGENTS.md"), []byte("# repo rules\n"), 0o644)
	if got := skillByName(LoadSkills(cwd, dataDir), "proj-skill"); got != nil {
		t.Fatalf("untrusted repo must not load project .forge/skills: %+v", got)
	}
	// After trusting the repo instructions, project skills load.
	if !security.TrustProjectInstructions(config.Config{Cwd: cwd, DataDir: dataDir}) {
		t.Fatal("TrustProjectInstructions failed")
	}
	if got := skillByName(LoadSkills(cwd, dataDir), "proj-skill"); got == nil {
		t.Fatal("trusted repo should load project .forge/skills")
	}
	// use_skill wraps output as untrusted-data and taints the guard.
	guard := &Guard{Files: NewFileReadTracker()}
	tool := newUseSkillTool(cwd, dataDir, guard)
	out, err := tool.fn(context.Background(), map[string]any{"name": "proj-skill"})
	if err != nil || out == nil || out.IsError {
		t.Fatalf("use_skill failed: %+v err=%v", out, err)
	}
	if !strings.Contains(out.Content, "<untrusted-data") || !strings.Contains(out.Content, "proj-skill") {
		t.Fatalf("use_skill output must be wrapped as untrusted data: %s", out.Content)
	}
	if tainted, _ := guard.IsTainted(); !tainted {
		t.Fatal("use_skill must taint the session")
	}
}

func TestH16BuiltinSkillsFallbackAndOverride(t *testing.T) {
	// Fresh workspace and data dir with nothing installed: bundled skills
	// must still be discoverable and usable.
	root := t.TempDir()
	cwd := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	skills := LoadSkillsWithOptions(cwd, dataDir, nil, nil)
	builtinCount := len(BuiltinSkills())
	if len(skills) < builtinCount {
		t.Fatalf("got %d skills, want at least %d bundled", len(skills), builtinCount)
	}
	found := false
	for _, s := range skills {
		if s.Name == "mcp-config" && s.Source == "builtin" && s.Inline != "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected bundled mcp-config skill, got %+v", skills)
	}

	// A global on-disk skill overrides the bundled fallback of the same name.
	dir := filepath.Join(dataDir, "skills", "mcp-config")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: mcp-config\ndescription: custom override\n---\n\ncustom body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	skills = LoadSkillsWithOptions(cwd, dataDir, nil, nil)
	for _, s := range skills {
		if s.Name == "mcp-config" {
			raw, err := os.ReadFile(s.File)
			if s.Source != "global" || err != nil || !strings.Contains(string(raw), "custom body") {
				t.Fatalf("override failed: %+v", s)
			}
			return
		}
	}
	t.Fatal("mcp-config skill missing after override")
}
