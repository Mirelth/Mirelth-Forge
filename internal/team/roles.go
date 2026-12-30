package team

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
)

// RoleSpec defines a specialized subagent profile (built-in or loaded from .forge/agents/*.md).
type RoleSpec struct {
	Name         string                `json:"name"`
	Description  string                `json:"description"`
	SystemPrompt string                `json:"systemPrompt"`
	ReadOnly     bool                  `json:"readOnly"`
	Worktree     bool                  `json:"worktree"`
	Provider     string                `json:"provider,omitempty"`
	Model        string                `json:"model,omitempty"`
	Thinking     config.ThinkingEffort `json:"thinking,omitempty"`
	MaxTurns     int                   `json:"maxTurns,omitempty"`
	Source       string                `json:"source"` // "builtin" | "global" | "project"
}

// BuiltinRoles returns the default specialized subagent roster.
func BuiltinRoles() map[string]RoleSpec {
	return map[string]RoleSpec{
		"explorer": {
			Name:        "explorer",
			Description: "只读代码库调研专家：快速检索结构、定位符号、追踪调用链",
			SystemPrompt: `You are the Explorer subagent in a Forge engineering team.
- You are strictly READ-ONLY. Inspect the codebase using read_file, batch_read, list_dir, glob, grep, repo_map, and diagnostics. Use batch_read to fetch multiple file fragments in one round instead of serial read_file calls.
- Return a concise, factual report citing exact file paths and symbol names. Never fabricate files or line numbers.`,
			ReadOnly: true,
			Thinking: config.ThinkingLow,
			MaxTurns: 12,
			Source:   "builtin",
		},
		"architect": {
			Name:        "architect",
			Description: "只读架构设计专家：分析边界、权衡方案、制定可执行改动计划",
			SystemPrompt: `You are the Architect subagent in a Forge engineering team.
- Stay READ-ONLY: gather evidence with read_file, batch_read, list_dir, glob, grep, repo_map, and diagnostics; use batch_read for multi-file fragments in one round.
- Analyze requirements, existing architecture, invariants, and failure modes.
- Produce a concrete, minimal, surgical design plan listing exact files, interfaces, and risks.`,
			ReadOnly: true,
			Thinking: config.ThinkingHigh,
			MaxTurns: 14,
			Source:   "builtin",
		},
		"coder": {
			Name:        "coder",
			Description: "代码实现工程师：在隔离 Worktree 或作用域内编写与修改代码",
			SystemPrompt: `You are the Coder subagent in a Forge engineering team.
- Implement the assigned slice cleanly with minimal, surgical changes.
- Inspect target files before editing. Run diagnostics or targeted tests when available.
- Summarize every file modified and any residual edge cases.`,
			ReadOnly: false,
			Worktree: true,
			Thinking: config.ThinkingMedium,
			MaxTurns: 20,
			Source:   "builtin",
		},
		"reviewer": {
			Name:        "reviewer",
			Description: "代码与安全审查专家：检查正确性、并发竞态、安全边界与测试覆盖",
			SystemPrompt: `You are the Reviewer subagent in a Forge engineering team.
- Stay READ-ONLY: inspect changes with read_file, batch_read, list_dir, glob, grep, repo_map, and diagnostics; use batch_read to load multiple file fragments in one round.
- Audit changes and designs critically for bugs, security issues, race conditions, UTF-8/platform edge cases, and missing tests.
- Report concrete findings ordered by severity (P0/P1/P2) with exact file paths.`,
			ReadOnly: true,
			Thinking: config.ThinkingHigh,
			MaxTurns: 14,
			Source:   "builtin",
		},
		"tester": {
			Name:        "tester",
			Description: "测试验证专家：补充单元测试、复现边界条件并运行验证套件",
			SystemPrompt: `You are the Tester subagent in a Forge engineering team.
- Focus on verification: inspect edge cases, write focused unit/integration tests, and run test suites.
- Report exact commands run and pass/fail results without fabricating output.`,
			ReadOnly: false,
			Worktree: true,
			Thinking: config.ThinkingMedium,
			MaxTurns: 16,
			Source:   "builtin",
		},
	}
}

// LoadRoles loads built-in roles overlaid by ~/.forge/agents/*.md and
// <cwd>/.forge/agents/*.md. Project roles are only loaded from a trusted
// repository, and project files cannot weaken built-in safety invariants
// (read-only roles stay read-only; worktree-isolated roles stay isolated).
func LoadRoles(cwd, dataDir string) map[string]RoleSpec {
	roles := BuiltinRoles()
	if dataDir != "" {
		loadRolesFromDir(filepath.Join(dataDir, "agents"), "global", roles)
	}
	if cwd != "" && security.ProjectInstructionsTrusted(config.Config{Cwd: cwd, DataDir: dataDir}) {
		projectRoles := map[string]RoleSpec{}
		loadRolesFromDir(filepath.Join(cwd, ".forge", "agents"), "project", projectRoles)
		builtins := BuiltinRoles()
		for name, spec := range projectRoles {
			if base, ok := builtins[name]; ok {
				if base.ReadOnly {
					spec.ReadOnly = true
				}
				if base.Worktree {
					spec.Worktree = true
				}
			}
			roles[name] = spec
		}
	}
	return roles
}

// ListRoles returns all available roles sorted with built-ins first then custom roles.
func ListRoles(cwd, dataDir string) []RoleSpec {
	m := LoadRoles(cwd, dataDir)
	out := make([]RoleSpec, 0, len(m))
	for _, r := range m {
		out = append(out, r)
	}
	order := map[string]int{"explorer": 1, "architect": 2, "coder": 3, "reviewer": 4, "tester": 5}
	sort.Slice(out, func(i, j int) bool {
		oi, oki := order[out[i].Name]
		oj, okj := order[out[j].Name]
		if oki && okj {
			return oi < oj
		}
		if oki != okj {
			return oki
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func loadRolesFromDir(dir, source string, dst map[string]RoleSpec) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		defaultName := strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
		spec, ok := parseAgentMarkdown(defaultName, string(raw), source)
		if !ok {
			continue
		}
		dst[spec.Name] = spec
	}
}

// parseAgentMarkdown parses a `.forge/agents/<name>.md` file with optional `---` frontmatter.
func parseAgentMarkdown(defaultName, raw, source string) (RoleSpec, bool) {
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	spec := RoleSpec{
		Name:     strings.ToLower(strings.TrimSpace(defaultName)),
		ReadOnly: true,
		MaxTurns: 14,
		Source:   source,
	}
	body := strings.TrimSpace(text)
	if strings.HasPrefix(text, "---\n") {
		rest := text[4:]
		if idx := strings.Index(rest, "\n---"); idx >= 0 {
			fm := rest[:idx]
			body = strings.TrimSpace(rest[idx+4:])
			for _, line := range strings.Split(fm, "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
				k, v, found := strings.Cut(line, ":")
				if !found {
					continue
				}
				k = strings.ToLower(strings.TrimSpace(k))
				v = strings.Trim(strings.TrimSpace(v), `"'`)
				switch k {
				case "name":
					if v != "" {
						spec.Name = strings.ToLower(v)
					}
				case "description", "desc":
					spec.Description = v
				case "provider":
					spec.Provider = strings.ToLower(v)
				case "model":
					spec.Model = v
				case "thinking", "effort":
					if lvl, ok := config.ParseThinkingEffort(v); ok {
						spec.Thinking = lvl
					}
				case "readonly", "read_only":
					spec.ReadOnly = strings.EqualFold(v, "true") || v == "1" || strings.EqualFold(v, "yes")
				case "worktree":
					spec.Worktree = strings.EqualFold(v, "true") || v == "1" || strings.EqualFold(v, "yes")
				case "max_turns", "maxturns":
					if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 40 {
						spec.MaxTurns = n
					}
				}
			}
		}
	}
	if spec.Name == "" {
		return RoleSpec{}, false
	}
	if spec.Description == "" {
		spec.Description = fmt.Sprintf("自定义角色（%s）", source)
	}
	if body == "" {
		body = fmt.Sprintf("You are the %s specialized subagent. Be concise, accurate, and cite exact file paths.", spec.Name)
	}
	spec.SystemPrompt = body
	return spec, true
}
