package session

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
)

func projectMemoryKey(cwd string) string {
	abs, err := filepath.Abs(cwd)
	if err != nil {
		abs = cwd
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	sum := sha256.Sum256([]byte(filepath.Clean(abs)))
	return hex.EncodeToString(sum[:])[:12]
}

// MemoryPaths returns the global and project-scoped persistent memory Markdown file paths.
func MemoryPaths(dataDir, cwd string) (globalPath, projectPath string) {
	if dataDir == "" {
		return "", ""
	}
	globalPath = filepath.Join(dataDir, "memory", "global.md")
	if cwd != "" {
		projectPath = filepath.Join(dataDir, "memory", "projects", projectMemoryKey(cwd)+".md")
	}
	return globalPath, projectPath
}

// LoadPersistentMemory reads global and project-specific long-term memory entries.
func LoadPersistentMemory(dataDir, cwd string, maxBytes int) string {
	if dataDir == "" {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = 8000
	}
	gPath, pPath := MemoryPaths(dataDir, cwd)
	var parts []string
	if raw, err := os.ReadFile(gPath); err == nil {
		if txt := strings.TrimSpace(string(raw)); txt != "" {
			parts = append(parts, "## Global Memory\n"+txt)
		}
	}
	if pPath != "" {
		if raw, err := os.ReadFile(pPath); err == nil {
			if txt := strings.TrimSpace(string(raw)); txt != "" {
				parts = append(parts, "## Project Memory ("+filepath.Base(cwd)+")\n"+txt)
			}
		}
	}
	combined := strings.Join(parts, "\n\n")
	if trunc, ok := textutil.TruncateBytes(combined, maxBytes); ok {
		return trunc + "\n…(truncated)"
	}
	return combined
}

// AppendPersistentMemory appends a timestamped bullet entry to "project" (default) or "global" memory.
func AppendPersistentMemory(dataDir, cwd, scope, entry string) (string, error) {
	if dataDir == "" {
		return "", fmt.Errorf("未设置 DataDir")
	}
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return "", fmt.Errorf("记忆内容不能为空")
	}
	if looksLikePrivateKey(entry) {
		return "", fmt.Errorf("拒绝保存私钥内容到长期记忆")
	}
	if containsMemorySecret(entry) {
		redacted, _ := redactMemorySecrets(entry)
		if meaningfulMemoryRunes(redacted) < 4 {
			return "", fmt.Errorf("拒绝保存纯敏感凭据到长期记忆")
		}
		entry = redacted
	}
	gPath, pPath := MemoryPaths(dataDir, cwd)
	target := pPath
	if strings.EqualFold(strings.TrimSpace(scope), "global") || target == "" {
		target = gPath
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return "", err
	}
	line := fmt.Sprintf("- [%s] %s\n", time.Now().Format("2006-01-02 15:04"), entry)
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.WriteString(line); err != nil {
		return "", err
	}
	if idx, ierr := OpenMemoryIndex(dataDir); ierr == nil {
		_ = idx.Add(scope, cwd, entry, "")
		_ = idx.Close()
	}
	return target, nil
}

// ClearPersistentMemory removes persisted memory for "project", "global", or "all".
func ClearPersistentMemory(dataDir, cwd, scope string) error {
	if dataDir == "" {
		return nil
	}
	if idx, ierr := OpenMemoryIndex(dataDir); ierr == nil {
		_ = idx.Clear(cwd, scope)
		_ = idx.Close()
	}
	gPath, pPath := MemoryPaths(dataDir, cwd)
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "global":
		err := os.Remove(gPath)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	case "all":
		_ = os.Remove(gPath)
		if pPath != "" {
			_ = os.Remove(pPath)
		}
		return nil
	default:
		if pPath == "" {
			return nil
		}
		err := os.Remove(pPath)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
}
