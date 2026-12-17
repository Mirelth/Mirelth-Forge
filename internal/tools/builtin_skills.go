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
// Directory packs under builtin_skills/<name>/SKILL.md (including the vertical
// multi-repo-debug and devops-sre-runbook packs) are registered automatically
// by the embed glob below and sorted by their frontmatter name.
//
//go:embed builtin_skills/*/SKILL.md
var builtinSkillsFS embed.FS

// BuiltinSkill is one bundled SKILL.md.
type BuiltinSkill struct {
	Name        string
	Description string
	Body        string
}

// builtinExtraSkills are compiled-in skills that are not stored as separate
// files. mcp-config drives the conversational `/mcp` setup flow.
var builtinExtraSkills = []BuiltinSkill{{
	Name:        "mcp-config",
	Description: "Guide a conversation that writes mcp.json and starts OAuth PKCE login for an MCP server.",
	Body: `# MCP Config

Use when the user wants to add, inspect, or repair an MCP server.

## Procedure
1. Ask for the server name (letters, digits, '-', '_'), then the transport:
   - stdio: the executable ` + "`command`" + `, args, and any non-secret env vars;
   - remote: the HTTPS ` + "`url`" + ` and, for OAuth, the authorization/token URLs, clientId, scopes and the loopback redirect URL.
2. Never invent endpoints. Ask for missing OAuth values instead of guessing.
3. Write the entry with the ` + "`mcp_add_server`" + ` tool:
   - scope=global writes ` + "`~/.forge/mcp.json`" + ` (or FORGE_HOME/mcp.json);
   - scope=project writes ` + "`<cwd>/.forge/mcp.json`" + `, which stays untrusted until the user runs /mcp-trust.
4. If the tool returns a trust warning, show it verbatim before continuing.
5. For an HTTP server with oauth settings, tell the user to run ` + "`/mcp login <server>`" + `.
   That command runs the authorization-code + PKCE (S256) flow, listens on the loopback
   callback, saves the token to mcp-oauth-tokens.json, and is never stored in mcp.json.
6. Verify with ` + "`/mcp`" + `; run ` + "`/mcp reload`" + ` after a global write, or
   ` + "`/mcp-trust`" + ` to preview a project-scoped server and ` + "`/mcp-trust confirm`" + ` to pin it, so tools are rediscovered.

## Guardrails
- Secrets belong in env/headers only; do not echo tokens back to the user.
- A local unsigned plugin's MCP definitions are marked local and must be shown with a warning.
- Prefer the smallest scope that works; global servers are loaded in every workspace.`,
}}

// BuiltinSkills returns every bundled skill sorted by name.
func BuiltinSkills() []BuiltinSkill {
	entries, err := builtinSkillsFS.ReadDir("builtin_skills")
	if err != nil {
		entries = nil
	}
	out := make([]BuiltinSkill, 0, len(entries)+len(builtinExtraSkills))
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
	for _, extra := range builtinExtraSkills {
		if skillNameRe.MatchString(extra.Name) {
			out = append(out, extra)
		}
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
