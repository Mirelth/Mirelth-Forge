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
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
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
	Name         string
	Description  string
	Version      string
	Globs        []string // optional frontmatter file patterns where the skill applies
	Paths        []string // optional frontmatter path prefixes where the skill applies
	AllowedTools []string // optional frontmatter tool allow-list hint
	File         string
	Dir          string // non-empty for directory-based skills with bundled resources
	Source       string // "global" | "user" | "extra" | "project-agents" | "project" | "plugin:<name>"
	// Inline carries a non-file body (plugin prompt fragments). use_skill
	// serves it directly instead of reading File.
	Inline string
}

type skillFrontmatter struct {
	Name         string
	Description  string
	Version      string
	Globs        []string
	Paths        []string
	AllowedTools []string
}

func parseFrontmatterList(v string) []string {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	if strings.HasPrefix(v, "[") && strings.HasSuffix(v, "]") {
		v = strings.TrimSpace(v[1 : len(v)-1])
	}
	var out []string
	for _, part := range strings.Split(v, ",") {
		item := strings.Trim(strings.TrimSpace(part), `"'`)
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}

func parseSkillMetadata(raw string) (skillFrontmatter, string) {
	var meta skillFrontmatter
	text := strings.TrimPrefix(strings.ReplaceAll(raw, "\r\n", "\n"), "\ufeff")
	if !strings.HasPrefix(text, "---\n") {
		return meta, strings.TrimSpace(text)
	}
	rest := text[4:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return meta, strings.TrimSpace(text)
	}
	head := rest[:end]
	body := strings.TrimSpace(rest[end+4:])
	currentListKey := ""
	for _, rawLine := range strings.Split(head, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "- ") && currentListKey != "" {
			item := strings.Trim(strings.TrimSpace(line[2:]), `"'`)
			if item == "" {
				continue
			}
			switch currentListKey {
			case "globs":
				meta.Globs = append(meta.Globs, item)
			case "paths":
				meta.Paths = append(meta.Paths, item)
			case "allowed-tools", "allowed_tools":
				meta.AllowedTools = append(meta.AllowedTools, item)
			}
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			currentListKey = ""
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		currentListKey = ""
		switch k {
		case "name":
			meta.Name = strings.Trim(v, `"'`)
		case "description":
			meta.Description = strings.Trim(v, `"'`)
		case "version":
			meta.Version = strings.Trim(v, `"'`)
		case "globs":
			if list := parseFrontmatterList(v); len(list) > 0 {
				meta.Globs = append(meta.Globs, list...)
			} else {
				currentListKey = "globs"
			}
		case "paths":
			if list := parseFrontmatterList(v); len(list) > 0 {
				meta.Paths = append(meta.Paths, list...)
			} else {
				currentListKey = "paths"
			}
		case "allowed-tools", "allowed_tools":
			if list := parseFrontmatterList(v); len(list) > 0 {
				meta.AllowedTools = append(meta.AllowedTools, list...)
			} else {
				currentListKey = "allowed-tools"
			}
		}
	}
	return meta, body
}

func parseSkillFrontmatter(raw string) (name, desc, body string) {
	meta, body := parseSkillMetadata(raw)
	return meta.Name, meta.Description, body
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
	meta, body := parseSkillMetadata(txt)
	name, desc := meta.Name, meta.Description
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
		Name:         finalName,
		Description:  desc,
		Version:      meta.Version,
		Globs:        meta.Globs,
		Paths:        meta.Paths,
		AllowedTools: meta.AllowedTools,
		File:         file,
		Dir:          dir,
		Source:       source,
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

	// Bundled skills are always available as a lowest-precedence fallback so
	// a fresh install works without running `forge skills init`; any on-disk
	// global/user/extra/project/plugin skill with the same name overrides them.
	for _, builtin := range BuiltinSkills() {
		if _, exists := byName[builtin.Name]; exists {
			continue
		}
		byName[builtin.Name] = SkillSpec{
			Name:         builtin.Name,
			Description:  builtin.Description,
			Version:      builtin.Version,
			Globs:        builtin.Globs,
			Paths:        builtin.Paths,
			AllowedTools: builtin.AllowedTools,
			File:         filepath.Join("builtin", builtin.Name, "SKILL.md"),
			Source:       "builtin",
			Inline:       builtin.Body,
		}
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
	// Project-scoped skill roots are untrusted until the repository instruction
	// files are pinned via ProjectInstructionsTrusted; an untrusted checkout
	// must not inject skills into the prompt or use_skill index.
	projectTrusted := security.ProjectAutoLoadTrusted(config.Config{Cwd: cwd, DataDir: dataDir})
	if projectTrusted {
		for _, root := range agentSkillRoots(cwd) {
			addRoot(root, "project-agents")
		}
	}
	for _, rec := range records {
		if rec.Scope == "global" {
			continue
		}
		for _, root := range rec.Skills {
			addRoot(root, "plugin:"+rec.Name)
		}
	}
	if cwd != "" && projectTrusted {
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

// skillFeatureHints maps top-level workspace feature files to lowercase
// technology keywords. A skill whose name or description contains a keyword as
// a whole token is treated as relevant to the detected stack.
var skillFeatureHints = []struct {
	file     string
	keywords []string
}{
	{"go.mod", []string{"go", "golang", "goroutine", "goroutines"}},
	{"package.json", []string{"javascript", "typescript", "node", "nodejs", "npm", "yarn", "pnpm", "js", "ts"}},
	{"Cargo.toml", []string{"rust", "cargo", "crate", "crates"}},
	{"pyproject.toml", []string{"python", "pyproject", "pip", "pytest"}},
	{"Dockerfile", []string{"docker", "dockerfile", "container", "containers", "containerize", "containerized", "kubernetes", "k8s", "devops", "sre", "runbook"}},
	{"Makefile", []string{"makefile", "makefiles", "cmake", "gnumake"}},
}

func skillTokens(s string) map[string]bool {
	tokens := map[string]bool{}
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			tokens[b.String()] = true
			b.Reset()
		}
	}
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return tokens
}

func skillWorkspaceHints(workspace []string) map[string]bool {
	dir := ""
	if len(workspace) > 0 {
		dir = strings.TrimSpace(workspace[0])
	}
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil
		}
		dir = wd
	}
	hints := map[string]bool{}
	for _, feature := range skillFeatureHints {
		info, err := os.Stat(filepath.Join(dir, feature.file))
		if err != nil || info.IsDir() {
			continue
		}
		for _, kw := range feature.keywords {
			hints[kw] = true
		}
	}
	if len(hints) == 0 {
		return nil
	}
	return hints
}

// rankSkillsForWorkspace stably sorts workspace-matching skills ahead of the
// rest using both keyword hints and frontmatter Globs/Paths patterns.
func rankSkillsForWorkspace(skills []SkillSpec, workspace []string) []SkillSpec {
	hints := skillWorkspaceHints(workspace)
	if len(skills) < 2 {
		return skills
	}
	dir := ""
	if len(workspace) > 0 {
		dir = strings.TrimSpace(workspace[0])
	}
	if dir == "" {
		dir, _ = os.Getwd()
	}
	hasPatternMatch := func(patterns []string) bool {
		if dir == "" || len(patterns) == 0 {
			return false
		}
		for _, pat := range patterns {
			pat = strings.TrimSpace(pat)
			if pat == "" {
				continue
			}
			if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(pat))); err == nil {
				return true
			}
			if matches, err := filepath.Glob(filepath.Join(dir, filepath.FromSlash(pat))); err == nil && len(matches) > 0 {
				return true
			}
			// Check top-level basename glob for patterns like "**/*.tsx".
			if strings.HasPrefix(pat, "**/") {
				basePat := strings.TrimPrefix(pat, "**/")
				found := false
				_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
					if err != nil {
						return nil
					}
					if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == "vendor") {
						return filepath.SkipDir
					}
					if d.IsDir() {
						return nil
					}
					if ok, _ := filepath.Match(basePat, d.Name()); ok {
						found = true
						return filepath.SkipAll
					}
					return nil
				})
				if found {
					return true
				}
			}
		}
		return false
	}
	type rankedSkill struct {
		spec  SkillSpec
		score int
	}
	ranked := make([]rankedSkill, len(skills))
	for i, s := range skills {
		tokens := skillTokens(s.Name + " " + s.Description)
		score := 0
		for kw := range hints {
			if tokens[kw] {
				score++
			}
		}
		if hasPatternMatch(s.Globs) {
			score += 3
		}
		if hasPatternMatch(s.Paths) {
			score += 3
		}
		ranked[i] = rankedSkill{spec: s, score: score}
	}
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })
	out := make([]SkillSpec, len(skills))
	for i := range ranked {
		out[i] = ranked[i].spec
	}
	return out
}

// SkillIndexText renders progressive-disclosure skill metadata for the system
// prompt. It scans the workspace top-level feature files (go.mod,
// package.json, Cargo.toml, pyproject.toml, Dockerfile, Makefile) and moves
// skills matching the detected stack to the front without adding entries or
// tokens. workspace is optional and defaults to the current working directory.
func SkillIndexText(skills []SkillSpec, workspace ...string) string {
	if len(skills) == 0 {
		return ""
	}
	ranked := rankSkillsForWorkspace(skills, workspace)
	lines := make([]string, 0, len(ranked)+3)
	lines = append(lines, "<skills>",
		"Available skills. When a task matches a skill description, call use_skill with its name to load the full instructions BEFORE acting.")
	for _, s := range ranked {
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

func newUseSkillTool(cwd, dataDir string, guards ...*Guard) *simpleTool {
	var guard *Guard
	if len(guards) > 0 {
		guard = guards[0]
	}
	wrapSkill := func(source, content string) *synth.ToolResult {
		if guard != nil {
			guard.MarkTainted("use_skill")
		}
		return synth.NewToolResult(security.WrapUntrustedData(source, content))
	}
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
				return wrapSkill("use_skill:"+found.Name+"/"+filepath.ToSlash(resRel), fmt.Sprintf("# skill:%s/%s\n\n%s", found.Name, filepath.ToSlash(resRel), txt)), nil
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
			fmt.Fprintf(&sb, "# Skill: %s (%s)\n", found.Name, found.Source)
			if strings.TrimSpace(found.Version) != "" {
				fmt.Fprintf(&sb, "version: %s\n", strings.TrimSpace(found.Version))
			}
			if len(found.AllowedTools) > 0 {
				fmt.Fprintf(&sb, "allowed-tools: %s\n", strings.Join(found.AllowedTools, ", "))
			}
			sb.WriteString("\n" + body)
			if resources := listSkillResources(found.Dir); len(resources) > 0 {
				sb.WriteString("\n\n## Bundled Resources (call use_skill with resource=...)\n")
				for _, r := range resources {
					sb.WriteString("- " + r + "\n")
				}
			}
			return wrapSkill("use_skill:"+found.Name, strings.TrimRight(sb.String(), "\n")), nil
		},
	}
}
