package runtime

import (
	"embed"
	"strings"
)

// Prompt packs live beside the code so mode/agent/surface changes are
// reviewable as Markdown. Keep the static prefix order stable (base, mode,
// agent, surface) so prompt caching stays effective.
//
//go:embed prompts/base.md prompts/modes/*.md prompts/surfaces/*.md prompts/agents/*.md
var promptFS embed.FS

var basePrompt = renderPromptFile("prompts/base.md")

func renderPromptFile(path string) string {
	raw, err := promptFS.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.ReplaceAll(strings.TrimSpace(string(raw)), "{{PROMPT_VERSION}}", PromptVersion)
}

// promptName accepts only lowercase letters, digits, '-' and '_' so a config
// value cannot escape the prompts directory.
func promptName(raw, fallback string) string {
	name := strings.ToLower(strings.TrimSpace(raw))
	if name == "" {
		return fallback
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		return fallback
	}
	return name
}

func promptFragment(dir, name, fallback string) string {
	safe := promptName(name, fallback)
	if f := renderPromptFile("prompts/" + dir + "/" + safe + ".md"); f != "" {
		return f
	}
	// A well-formed but unknown pack name falls back to the default pack
	// instead of silently dropping the section.
	if safe != fallback && fallback != "" {
		return renderPromptFile("prompts/" + dir + "/" + fallback + ".md")
	}
	return ""
}
