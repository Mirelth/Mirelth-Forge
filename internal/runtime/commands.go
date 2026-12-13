package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/plugins"
)

// CustomCommand represents a user-defined slash command loaded from
// `~/.forge/commands/<name>.md` or `<cwd>/.forge/commands/<name>.md`.
type CustomCommand struct {
	Name        string
	Description string
	Template    string
	Source      string // "global" | "project"
	Path        string
}

// LoadCustomCommands discovers custom Markdown slash commands from global and
// project `.forge/commands` directories (project overrides global). Unified
// plugin manifests can bundle additional commands under `slashCommands`.
func LoadCustomCommands(cwd, dataDir string) map[string]CustomCommand {
	cmds := map[string]CustomCommand{}
	if dataDir != "" {
		loadCommandsFromDir(filepath.Join(dataDir, "commands"), "global", cmds)
	}
	dirs := plugins.PluginDirs(dataDir, cwd)
	records := plugins.LoadManifestRecordsWithOptions(dirs, plugins.RecordLoadOptions{
		CustomKeys:     plugins.LoadTrustedManifestKeys(dataDir),
		ProjectTrusted: plugins.ProjectPluginsTrusted(dataDir, dirs["project"]),
	})
	for _, rec := range records {
		source := "plugin:" + rec.Name
		for _, p := range rec.SlashCmds {
			info, err := os.Stat(p)
			if err != nil {
				continue
			}
			if info.IsDir() {
				loadCommandsFromDir(p, source, cmds)
			} else if strings.HasSuffix(strings.ToLower(p), ".md") {
				loadCommandFile(p, source, cmds)
			}
		}
	}
	if cwd != "" {
		loadCommandsFromDir(filepath.Join(cwd, ".forge", "commands"), "project", cmds)
	}
	return cmds
}

// ListCustomCommands returns all discovered custom commands sorted by name.
func ListCustomCommands(cwd, dataDir string) []CustomCommand {
	m := LoadCustomCommands(cwd, dataDir)
	out := make([]CustomCommand, 0, len(m))
	for _, c := range m {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func loadCommandsFromDir(dir, source string, dst map[string]CustomCommand) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		loadCommandFile(filepath.Join(dir, e.Name()), source, dst)
	}
}

func loadCommandFile(fullPath, source string, dst map[string]CustomCommand) {
	raw, err := os.ReadFile(fullPath)
	if err != nil {
		return
	}
	base := strings.TrimSuffix(filepath.Base(fullPath), filepath.Ext(fullPath))
	name := strings.ToLower(strings.TrimSpace(base))
	if name == "" {
		return
	}
	desc, body := parseCommandMarkdown(string(raw))
	if body == "" {
		return
	}
	if desc == "" {
		desc = fmt.Sprintf("自定义命令（%s）", source)
	}
	dst[name] = CustomCommand{
		Name:        name,
		Description: desc,
		Template:    body,
		Source:      source,
		Path:        fullPath,
	}
}

func parseCommandMarkdown(raw string) (desc, body string) {
	text := strings.ReplaceAll(raw, "\r\n", "\n")
	body = strings.TrimSpace(text)
	if strings.HasPrefix(text, "---\n") {
		rest := text[4:]
		if idx := strings.Index(rest, "\n---"); idx >= 0 {
			fm := rest[:idx]
			body = strings.TrimSpace(rest[idx+4:])
			for _, line := range strings.Split(fm, "\n") {
				line = strings.TrimSpace(line)
				if k, v, ok := strings.Cut(line, ":"); ok {
					k = strings.ToLower(strings.TrimSpace(k))
					v = strings.Trim(strings.TrimSpace(v), `"'`)
					if k == "description" || k == "desc" {
						desc = v
					}
				}
			}
		}
	}
	return desc, body
}

// ExpandCustomCommand checks whether raw slash input `/<name> [args]` matches a
// custom command in ~/.forge/commands or .forge/commands and returns the expanded prompt.
func ExpandCustomCommand(cwd, dataDir, raw string) (CustomCommand, string, bool) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "/") {
		return CustomCommand{}, "", false
	}
	withoutSlash := strings.TrimPrefix(trimmed, "/")
	fields := strings.Fields(withoutSlash)
	if len(fields) == 0 {
		return CustomCommand{}, "", false
	}
	name := strings.ToLower(fields[0])
	cmds := LoadCustomCommands(cwd, dataDir)
	cmd, ok := cmds[name]
	if !ok {
		return CustomCommand{}, "", false
	}
	argStr := strings.TrimSpace(strings.TrimPrefix(withoutSlash, fields[0]))
	argFields := strings.Fields(argStr)

	prompt := cmd.Template
	hasPlaceholder := strings.Contains(prompt, "$ARGUMENTS")
	prompt = strings.ReplaceAll(prompt, "$ARGUMENTS", argStr)
	for i, a := range argFields {
		ph := fmt.Sprintf("$%d", i+1)
		if strings.Contains(prompt, ph) {
			hasPlaceholder = true
			prompt = strings.ReplaceAll(prompt, ph, a)
		}
	}
	if !hasPlaceholder && argStr != "" {
		prompt += "\n\n" + argStr
	}
	return cmd, strings.TrimSpace(prompt), true
}
