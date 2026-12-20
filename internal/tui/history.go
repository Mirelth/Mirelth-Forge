package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

const (
	promptHistoryFileName = "prompt_history.json"
	maxPersistedHistory   = 300
)

func promptHistoryPath(dataDir string) string {
	if strings.TrimSpace(dataDir) == "" {
		return ""
	}
	return filepath.Join(dataDir, promptHistoryFileName)
}

// LoadPromptHistory reads deduplicated prompt history from <dataDir>/prompt_history.json.
func LoadPromptHistory(dataDir string) []string {
	p := promptHistoryPath(dataDir)
	if p == "" {
		return nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var items []string
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil
	}
	return dedupeHistory(items)
}

// SavePromptHistory atomically writes deduplicated prompt history (up to 300 items).
func SavePromptHistory(dataDir string, items []string) {
	p := promptHistoryPath(dataDir)
	if p == "" {
		return
	}
	clean := dedupeHistory(items)
	if len(clean) == 0 {
		return
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return
	}
	data, err := json.MarshalIndent(clean, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(p, data, 0o600)
}

func dedupeHistory(items []string) []string {
	out := make([]string, 0, len(items))
	for _, raw := range items {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if len(out) > 0 && out[len(out)-1] == s {
			continue
		}
		out = append(out, s)
	}
	if len(out) > maxPersistedHistory {
		out = out[len(out)-maxPersistedHistory:]
	}
	return out
}
