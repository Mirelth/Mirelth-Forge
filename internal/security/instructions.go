package security

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

// ProjectInstructionCandidates lists repository-level instruction files loaded
// into the system prompt once trusted by SHA-256 hash.
var ProjectInstructionCandidates = []string{
	"AGENTS.md",
	"FORGE.md",
	"CLAUDE.md",
	filepath.Join(".forge", "AGENTS.md"),
}

func trustedInstructionsPath(dataDir string) string {
	return filepath.Join(dataDir, "trusted-instructions.json")
}

// ProjectAutoLoadFiles returns sorted relative paths of repository auto-loaded
// instruction, skill, and custom role files that can inject prompt text or
// behavior into Forge (.agents/skills, .forge/skills, .forge/agents).
func ProjectAutoLoadFiles(cwd string) []string {
	if strings.TrimSpace(cwd) == "" {
		return nil
	}
	seen := map[string]bool{}
	var found []string
	add := func(rel string) {
		rel = filepath.ToSlash(rel)
		if rel == "" || seen[rel] {
			return
		}
		seen[rel] = true
		found = append(found, rel)
	}
	for _, rel := range ProjectInstructionFiles(cwd) {
		add(rel)
	}
	for _, skillRoot := range []string{
		filepath.Join(".agents", "skills"),
		filepath.Join(".forge", "skills"),
	} {
		absRoot := filepath.Join(cwd, skillRoot)
		_ = filepath.WalkDir(absRoot, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if !strings.EqualFold(filepath.Base(p), "SKILL.md") {
				return nil
			}
			if rel, rerr := filepath.Rel(cwd, p); rerr == nil {
				add(rel)
			}
			return nil
		})
	}
	rolesDir := filepath.Join(cwd, ".forge", "agents")
	if entries, err := os.ReadDir(rolesDir); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
				continue
			}
			add(filepath.Join(".forge", "agents", e.Name()))
		}
	}
	sort.Strings(found)
	return found
}

// ProjectInstructionFiles returns the relative paths of existing non-empty
// instruction files found under cwd.
func ProjectInstructionFiles(cwd string) []string {
	if strings.TrimSpace(cwd) == "" {
		return nil
	}
	var found []string
	for _, rel := range ProjectInstructionCandidates {
		raw, err := os.ReadFile(filepath.Join(cwd, rel))
		if err != nil {
			continue
		}
		if strings.TrimSpace(string(raw)) != "" {
			found = append(found, rel)
		}
	}
	return found
}

// ProjectInstructionsHash returns a deterministic SHA-256 digest covering all
// present project instruction files as well as repo-scoped skills and custom
// agent role definitions.
func ProjectInstructionsHash(cwd string) (string, bool) {
	files := ProjectAutoLoadFiles(cwd)
	if len(files) == 0 {
		return "", false
	}
	h := sha256.New()
	for _, rel := range files {
		raw, err := os.ReadFile(filepath.Join(cwd, filepath.FromSlash(rel)))
		if err != nil {
			continue
		}
		_, _ = h.Write([]byte(filepath.ToSlash(rel)))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(raw)
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)), true
}

func instructionTrustKey(cwd string) string {
	return trustKey(cwd)
}

// ProjectInstructionsTrusted returns true when no project instruction, skill,
// or custom role files exist, or when their exact combined SHA-256 hash has
// been explicitly trusted by the user.
func ProjectInstructionsTrusted(cfg config.Config) bool {
	hash, exists := ProjectInstructionsHash(cfg.Cwd)
	if !exists {
		return true
	}
	if strings.TrimSpace(cfg.DataDir) == "" {
		return false
	}
	raw, err := os.ReadFile(trustedInstructionsPath(cfg.DataDir))
	if err != nil {
		return false
	}
	var m map[string]string
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	return m[instructionTrustKey(cfg.Cwd)] == hash
}

// ProjectAutoLoadTrusted returns true only when repository auto-loaded skills
// and roles (.agents/skills, .forge/skills, .forge/agents) are explicitly
// pinned by SHA-256. If any such file exists and has not been trusted, this
// returns false even when no AGENTS.md/FORGE.md/CLAUDE.md exists.
func ProjectAutoLoadTrusted(cfg config.Config) bool {
	return ProjectInstructionsTrusted(cfg)
}

// TrustProjectInstructions pins the current SHA-256 digest of repository
// instruction files into <dataDir>/trusted-instructions.json (0600).
func TrustProjectInstructions(cfg config.Config) bool {
	hash, exists := ProjectInstructionsHash(cfg.Cwd)
	if !exists || strings.TrimSpace(cfg.DataDir) == "" {
		return false
	}
	m := map[string]string{}
	if raw, err := os.ReadFile(trustedInstructionsPath(cfg.DataDir)); err == nil {
		_ = json.Unmarshal(raw, &m)
	}
	m[instructionTrustKey(cfg.Cwd)] = hash
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return false
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return false
	}
	return os.WriteFile(trustedInstructionsPath(cfg.DataDir), append(data, '\n'), 0o600) == nil
}

// PendingInstructionsNotice returns a user-facing warning if repository
// instruction, skill, or role files exist but have not yet been trusted by SHA-256.
func PendingInstructionsNotice(cfg config.Config) string {
	if ProjectInstructionsTrusted(cfg) {
		return ""
	}
	files := ProjectAutoLoadFiles(cfg.Cwd)
	if len(files) == 0 {
		return ""
	}
	return fmt.Sprintf("检测到未信任的项目指令文件（%s），已隔离以防间接 Prompt 注入；核对内容后可输入 /instructions-trust 启用",
		strings.Join(files, ", "))
}
