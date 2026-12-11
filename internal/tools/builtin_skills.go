package tools

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Bundled skill packs ship inside the binary so a fresh install has useful
// Agent Skills without downloading anything. `forge skills init` writes them
// into the global (~/.forge/skills) or project (.forge/skills) library.
//
//go:embed builtin_skills/*/SKILL.md
var builtinSkillsFS embed.FS

// BuiltinSkill is one embedded SKILL.md.
type BuiltinSkill struct {
	Name        string
	Description string
	Body        string
}

// BuiltinSkills returns every bundled skill sorted by name.
func BuiltinSkills() []BuiltinSkill {
	entries, err := builtinSkillsFS.ReadDir("builtin_skills")
	if err != nil {
		return nil
	}
	out := make([]BuiltinSkill, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		raw, err := builtinSkillsFS.ReadFile("builtin_skills/" + e.Name() + "/SKILL.md")
		if err != nil {
			continue
		}
		name, desc, body := parseSkillFrontmatter(string(raw))
		display := strings.ToLower(strings.TrimSpace(name))
		if display == "" {
			display = e.Name()
		}
		if !skillNameRe.MatchString(display) {
			continue
		}
		if desc == "" {
			desc = strings.TrimSpace(strings.SplitN(body, "\n", 2)[0])
		}
		out = append(out, BuiltinSkill{Name: display, Description: desc, Body: body})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// InstallBuiltinSkills writes each bundled skill as <targetDir>/<name>/SKILL.md.
// Existing files are skipped unless force is set.
func InstallBuiltinSkills(targetDir string, force bool) (installed, skipped []string, err error) {
	if strings.TrimSpace(targetDir) == "" {
		return nil, nil, fmt.Errorf("技能目录为空")
	}
	for _, s := range BuiltinSkills() {
		dir := filepath.Join(targetDir, s.Name)
		file := filepath.Join(dir, "SKILL.md")
		if _, statErr := os.Stat(file); statErr == nil && !force {
			skipped = append(skipped, s.Name)
			continue
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return installed, skipped, err
		}
		content := fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n%s\n", s.Name, s.Description, s.Body)
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			return installed, skipped, err
		}
		installed = append(installed, s.Name)
	}
	return installed, skipped, nil
}

// DefaultSkillsDir returns the global or project skill directory.
func DefaultSkillsDir(cwd, dataDir string, project bool) string {
	if project {
		return filepath.Join(cwd, ".forge", "skills")
	}
	return filepath.Join(dataDir, "skills")
}
