package tools

import (
	"bytes"
	"compress/gzip"
	"embed"
	"fmt"
	"io"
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
//go:embed builtin_skills/*/SKILL.md.gz
var builtinSkillsFS embed.FS

func readGzipEmbedded(fs embed.FS, name string) ([]byte, error) {
	gz, err := fs.ReadFile(name)
	if err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	return io.ReadAll(zr)
}

// BuiltinSkill is one bundled SKILL.md.
type BuiltinSkill struct {
	Name         string
	Description  string
	Version      string
	Globs        []string
	Paths        []string
	AllowedTools []string
	Body         string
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
		raw, err := readGzipEmbedded(builtinSkillsFS, "builtin_skills/"+e.Name()+"/SKILL.md.gz")
		if err != nil {
			continue
		}
		meta, body := parseSkillMetadata(string(raw))
		display := strings.ToLower(strings.TrimSpace(meta.Name))
		if display == "" {
			display = e.Name()
		}
		if !skillNameRe.MatchString(display) {
			continue
		}
		desc := meta.Description
		if desc == "" {
			desc = strings.TrimSpace(strings.SplitN(body, "\n", 2)[0])
		}
		out = append(out, BuiltinSkill{
			Name:         display,
			Description:  desc,
			Version:      meta.Version,
			Globs:        meta.Globs,
			Paths:        meta.Paths,
			AllowedTools: meta.AllowedTools,
			Body:         body,
		})
	}
	for _, extra := range builtinExtraSkills {
		if skillNameRe.MatchString(extra.Name) {
			out = append(out, extra)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// renderBuiltinSkill serializes a bundled skill back to SKILL.md, preserving the
// extended frontmatter fields (version/globs/paths/allowed-tools).
func renderBuiltinSkill(s BuiltinSkill) string {
	var sb strings.Builder
	sb.WriteString("---\n")
	sb.WriteString("name: " + s.Name + "\n")
	sb.WriteString("description: " + s.Description + "\n")
	if strings.TrimSpace(s.Version) != "" {
		sb.WriteString("version: " + strings.TrimSpace(s.Version) + "\n")
	}
	writeList := func(key string, vals []string) {
		if len(vals) == 0 {
			return
		}
		clean := make([]string, 0, len(vals))
		for _, v := range vals {
			v = strings.TrimSpace(v)
			if v != "" {
				clean = append(clean, v)
			}
		}
		if len(clean) == 0 {
			return
		}
		switch {
		case len(clean) == 1 && (key == "version" || key == "description" || key == "name"):
			sb.WriteString(key + ": " + clean[0] + "\n")
		default:
			sb.WriteString(key + ":\n")
			for _, v := range clean {
				sb.WriteString("  - " + v + "\n")
			}
		}
	}
	writeList("globs", s.Globs)
	writeList("paths", s.Paths)
	writeList("allowed-tools", s.AllowedTools)
	sb.WriteString("---\n\n")
	sb.WriteString(s.Body)
	sb.WriteString("\n")
	return sb.String()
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
		content := renderBuiltinSkill(s)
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
