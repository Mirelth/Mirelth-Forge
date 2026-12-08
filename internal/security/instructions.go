package security

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
// present project instruction files and their contents.
func ProjectInstructionsHash(cwd string) (string, bool) {
	files := ProjectInstructionFiles(cwd)
	if len(files) == 0 {
		return "", false
	}
	h := sha256.New()
	for _, rel := range files {
		raw, err := os.ReadFile(filepath.Join(cwd, rel))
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

// ProjectInstructionsTrusted returns true when no project instruction files exist
// or when their exact SHA-256 hash has been explicitly trusted by the user.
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
// instruction files exist but have not yet been trusted by SHA-256.
func PendingInstructionsNotice(cfg config.Config) string {
	if ProjectInstructionsTrusted(cfg) {
		return ""
	}
	files := ProjectInstructionFiles(cfg.Cwd)
	if len(files) == 0 {
		return ""
	}
	return fmt.Sprintf("检测到未信任的项目指令文件（%s），已隔离以防间接 Prompt 注入；核对内容后可输入 /instructions-trust 启用",
		strings.Join(files, ", "))
}
