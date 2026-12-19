package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/plugins"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

const (
	skillMaxBodyBytes     = 40_000
	skillMaxResourceBytes = 100_000
)

var skillNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// SkillSpec describes a discoverable Agent Skill.
//
// Discovery roots, from lowest to highest precedence:
//
//   - <dataDir>/skills          (global, legacy)
//   - ~/.agents/skills          (user-level Agent Skills)
//   - extra_skill_dirs          (config/env, in declaration order)
//   - <dataDir>/plugins/*       (global plugin manifests)
//   - <git root>...<cwd>/.agents/skills (nearest cwd wins)
//   - <cwd>/.forge/plugins/*    (project plugin manifests)
//   - <cwd>/.forge/skills       (project, legacy)
//
// Plugin prompt fragments are exposed as virtual skills and are capped by the
// plugins package.
type SkillSpec struct {
	Name        string
	Description string
	File        string
	Dir         string // non-empty for directory-based skills with bundled resources
	Source      string // "global" | "user" | "extra" | "project-agents" | "project" | "plugin:<name>"
	// Inline carries a non-file body (plugin prompt fragments). use_skill
	// serves it directly instead of reading File.
	Inline string
}

func parseSkillFrontmatter(raw string) (name, desc, body string) {
	text := strings.TrimPrefix(strings.ReplaceAll(raw, "\r\n", "\n"), "\ufeff")
	if !strings.HasPrefix(text, "---\n") {
		return "", "", strings.TrimSpace(text)
	}
	rest := text[4:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return "", "", strings.TrimSpace(text)
	}
	head := rest[:end]
	body = strings.TrimSpace(rest[end+4:])
	for _, line := range strings.Split(head, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "name":
			name = v
		case "description":
			desc = v
		}
	}
	return name, desc, body
}

func readSkillSpec(file, dir, fallbackName, source string) (SkillSpec, bool) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return SkillSpec{}, false
	}
	txt := strings.TrimSpace(string(raw))
	if txt == "" {
		return SkillSpec{}, false
	}
	name, desc, body := parseSkillFrontmatter(txt)
	finalName := strings.ToLower(strings.TrimSpace(name))
	if finalName == "" {
		finalName = strings.ToLower(strings.TrimSpace(fallbackName))
	}
	if !skillNameRe.MatchString(finalName) {
		return SkillSpec{}, false
	}
	if desc == "" {
		firstLine := strings.SplitN(body, "\n", 2)[0]
		firstLine = strings.TrimSpace(strings.TrimPrefix(firstLine, "#"))
		if trunc, ok := textutil.TruncateRunes(firstLine, 120); ok {
			firstLine = trunc
		}
		desc = firstLine
	}
	return SkillSpec{
		Name:        finalName,
		Description: desc,
		File:        file,
		Dir:         dir,
		Source:      source,
	}, true
}

// LoadSkills merges every configured skill root and filters disabled names.
// extra_skill_dirs / disabled_skills are resolved from config.json.
func LoadSkills(cwd, dataDir string) []SkillSpec {
	settings := config.ResolveSkillSettings(cwd, dataDir)
	return LoadSkillsWithOptions(cwd, dataDir, settings.ExtraDirs, settings.Disabled)
}

// LoadSkillsWithOptions is LoadSkills with explicit extra roots and disabled
// names (used by callers that already hold a config.Config).
func LoadSkillsWithOptions(cwd, dataDir string, extraDirs, disabled []string) []SkillSpec {
	byName := map[string]SkillSpec{}
	seen := map[string]bool{}

	addRoot := func(dir, source string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		key := filepath.Clean(dir) + "|" + source
		if seen[key] {
			return
		}
		seen[key] = true
		scanSkillRoot(dir, source, byName)
	}

	if dataDir != "" {
		addRoot(filepath.Join(dataDir, "skills"), "global")
	}
	if userDir := agentsDir(); userDir != "" {
		addRoot(filepath.Join(userDir, "skills"), "user")
	}
	for _, dir := range extraDirs {
		addRoot(dir, "extra")
	}

	pluginDirs := plugins.PluginDirs(dataDir, cwd)
	records := plugins.LoadManifestRecordsWithOptions(pluginDirs, plugins.RecordLoadOptions{
		CustomKeys:     plugins.LoadTrustedManifestKeys(dataDir),
		ProjectTrusted: plugins.ProjectPluginsTrusted(dataDir, pluginDirs["project"]),
	})
	for _, rec := range records {
		if rec.Scope != "global" {
			continue
		}
		for _, root := range rec.Skills {
			addRoot(root, "plugin:"+rec.Name)
		}
	}
	for _, root := range agentSkillRoots(cwd) {
		addRoot(root, "project-agents")
	}
	for _, rec := range records {
		if rec.Scope == "global" {
			continue
		}
		for _, root := range rec.Skills {
			addRoot(root, "plugin:"+rec.Name)
		}
	}
	if cwd != "" {
		addRoot(filepath.Join(cwd, ".forge", "skills"), "project")
	}

	for _, frag := range plugins.PromptFragments(records) {
		name := "plugin-" + frag.Plugin + "-context"
		if !skillNameRe.MatchString(name) {
			continue
		}
		byName[name] = SkillSpec{
			Name:        name,
			Description: fmt.Sprintf("插件 %s（%s）提供的受限系统提示片段；按需加载，长度上限 %d 字符。", frag.Plugin, frag.Trust.Label(), plugins.MaxPluginPromptLen),
			File:        filepath.Join("plugin", frag.Plugin, plugins.ManifestFile),
			Source:      "plugin:" + frag.Plugin,
			Inline:      frag.Text,
		}
	}

	disabledSet := map[string]bool{}
	for _, name := range disabled {
		if n := strings.ToLower(strings.TrimSpace(name)); n != "" {
			disabledSet[n] = true
		}
	}
	out := make([]SkillSpec, 0, len(byName))
	for _, s := range byName {
		if disabledSet[s.Name] {
			continue
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// scanSkillRoot reads a root that is either a collection of skills or a single
// skill directory/file (plugin manifests may point directly at one skill).
func scanSkillRoot(root, source string, byName map[string]SkillSpec) {
	info, err := os.Stat(root)
	if err != nil {
		return
	}
	if !info.IsDir() {
		if !strings.HasSuffix(strings.ToLower(root), ".md") {
			return
		}
		base := strings.TrimSuffix(filepath.Base(root), filepath.Ext(root))
		if spec, ok := readSkillSpec(root, "", base, source); ok {
			byName[spec.Name] = spec
		}
		return
	}
	if spec, ok := readSkillSpec(filepath.Join(root, "SKILL.md"), root, filepath.Base(root), source); ok {
		byName[spec.Name] = spec
		return
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			skillDir := filepath.Join(root, e.Name())
			skillFile := filepath.Join(skillDir, "SKILL.md")
			if spec, ok := readSkillSpec(skillFile, skillDir, e.Name(), source); ok {
				byName[spec.Name] = spec
			}
		} else if strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			base := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
			if spec, ok := readSkillSpec(filepath.Join(root, e.Name()), "", base, source); ok {
				byName[spec.Name] = spec
			}
		}
	}
}

// agentsDir returns the user-level ~/.agents directory. FORGE_AGENTS_HOME
// points directly at the .agents directory (not at the home directory), which
// keeps tests isolated from the real user profile. The data directory is
// deliberately ignored so a custom FORGE_HOME cannot hide user skills.
func agentsDir() string {
	if v := strings.TrimSpace(os.Getenv("FORGE_AGENTS_HOME")); v != "" {
		return filepath.Clean(v)
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".agents")
}

// FindGitRoot walks upward looking for a .git file or directory.
func FindGitRoot(cwd string) string {
	dir := strings.TrimSpace(cwd)
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// agentSkillRoots returns <dir>/.agents/skills from the git root down to cwd,
// farthest first so the nearest directory wins on name collisions. Outside a
// git repository only the cwd candidate is considered.
func agentSkillRoots(cwd string) []string {
	if strings.TrimSpace(cwd) == "" {
		return nil
	}
	start := cwd
	if abs, err := filepath.Abs(cwd); err == nil {
		start = abs
	}
	root := FindGitRoot(start)
	var roots []string
	dir := start
	for {
		candidate := filepath.Join(dir, ".agents", "skills")
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			roots = append(roots, candidate)
		}
		if root != "" && samePath(dir, root) {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		if root == "" && samePath(dir, start) {
			break
		}
		dir = parent
	}
	for i, j := 0, len(roots)-1; i < j; i, j = i+1, j-1 {
		roots[i], roots[j] = roots[j], roots[i]
	}
	return roots
}

func samePath(a, b string) bool {
	ca, errA := filepath.Abs(a)
	cb, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return strings.EqualFold(filepath.Clean(ca), filepath.Clean(cb))
}

// SkillIndexText renders progressive-disclosure skill metadata for the system prompt.
func SkillIndexText(skills []SkillSpec) string {
	if len(skills) == 0 {
		return ""
	}
	lines := make([]string, 0, len(skills)+3)
	lines = append(lines, "<skills>",
		"Available skills. When a task matches a skill description, call use_skill with its name to load the full instructions BEFORE acting.")
	for _, s := range skills {
		lines = append(lines, fmt.Sprintf("- %s: %s", s.Name, s.Description))
	}
	lines = append(lines, "</skills>")
	return strings.Join(lines, "\n")
}

func listSkillResources(skillDir string) []string {
	if skillDir == "" {
		return nil
	}
	var out []string
	_ = filepath.WalkDir(skillDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if len(out) >= 40 {
			return filepath.SkipAll
		}
		rel, rerr := filepath.Rel(skillDir, p)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if strings.EqualFold(rel, "SKILL.md") {
			return nil
		}
		out = append(out, rel)
		return nil
	})
	sort.Strings(out)
	return out
}

func newUseSkillTool(cwd, dataDir string) *simpleTool {
	return &simpleTool{
		name:     "use_skill",
		desc:     "Load a skill's full SKILL.md instructions or read reference/script files inside that skill directory.",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"技能名称"},"resource":{"type":"string","description":"可选：技能目录内的相对资源路径"}},"required":["name"]}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			name, _ := strArg(args, "name")
			name = strings.ToLower(strings.TrimSpace(name))
			if name == "" {
				return synth.NewToolErrorResult("缺少 name 参数"), nil
			}
			skills := LoadSkills(cwd, dataDir)
			var found *SkillSpec
			for i := range skills {
				if skills[i].Name == name {
					found = &skills[i]
					break
				}
			}
			if found == nil {
				var avail []string
				for _, s := range skills {
					avail = append(avail, s.Name)
				}
				return synth.NewToolErrorResult(fmt.Sprintf("未找到技能 %q（可用：%s）", name, strings.Join(avail, ", "))), nil
			}

			if resRel, _ := strArg(args, "resource"); strings.TrimSpace(resRel) != "" {
				if found.Dir == "" {
					return synth.NewToolErrorResult("该技能为单文件或内联形式，没有附带资源目录"), nil
				}
				abs, err := security.ResolveWithin(found.Dir, resRel)
				if err != nil {
					return synth.NewToolErrorResult(err.Error()), nil
				}
				raw, err := os.ReadFile(abs)
				if err != nil {
					return synth.NewToolErrorResult("读取技能资源失败：" + err.Error()), nil
				}
				if security.IsBinary(raw) {
					return synth.NewToolErrorResult("技能资源为二进制文件，无法按文本读取：" + resRel), nil
				}
				txt := string(raw)
				if trunc, ok := textutil.TruncateBytes(txt, skillMaxResourceBytes); ok {
					txt = trunc + "\n…(资源已截断)"
				}
				return synth.NewToolResult(fmt.Sprintf("# skill:%s/%s\n\n%s", found.Name, filepath.ToSlash(resRel), txt)), nil
			}

			body := found.Inline
			if strings.TrimSpace(body) == "" {
				raw, err := os.ReadFile(found.File)
				if err != nil {
					return synth.NewToolErrorResult("读取技能失败：" + err.Error()), nil
				}
				_, _, body = parseSkillFrontmatter(string(raw))
			}
			if trunc, ok := textutil.TruncateBytes(body, skillMaxBodyBytes); ok {
				body = trunc + "\n…(技能正文已截断)"
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "# Skill: %s (%s)\n\n%s", found.Name, found.Source, body)
			if resources := listSkillResources(found.Dir); len(resources) > 0 {
				sb.WriteString("\n\n## Bundled Resources (call use_skill with resource=...)\n")
				for _, r := range resources {
					sb.WriteString("- " + r + "\n")
				}
			}
			return synth.NewToolResult(strings.TrimRight(sb.String(), "\n")), nil
		},
	}
}
