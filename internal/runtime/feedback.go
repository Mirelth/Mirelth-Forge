package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
)

// HumanFeedbackRecord captures a sanitized conversation turn and human rating
// so badcases can be promoted into regression EvalCases.
type HumanFeedbackRecord struct {
	Timestamp     string `json:"ts"`
	SessionID     string `json:"sessionId"`
	Branch        string `json:"branch"`
	Provider      string `json:"provider"`
	Model         string `json:"model"`
	PromptVersion string `json:"promptVersion"`
	Rating        string `json:"rating"` // good | bad
	Note          string `json:"note,omitempty"`
	LastPrompt    string `json:"lastPrompt,omitempty"`
	LastAnswer    string `json:"lastAnswer,omitempty"`
}

// ExportHumanFeedback writes a secret-redacted human evaluation record to
// <dataDir>/feedback.jsonl (0600 permissions).
func ExportHumanFeedback(eng *Engine, rating, note string) (string, error) {
	if eng == nil || eng.Cfg.DataDir == "" {
		return "", fmt.Errorf("未设置 DataDir")
	}
	sid, br, _ := eng.Tree.SnapshotMeta()
	var lastUser, lastAssistant string
	for _, n := range eng.Tree.ActiveContextPath() {
		switch n.Role {
		case "user":
			lastUser = n.Content
		case "assistant":
			lastAssistant = n.Content
		}
	}
	lastUser, _ = security.RedactSecrets(lastUser)
	lastAssistant, _ = security.RedactSecrets(lastAssistant)
	note, _ = security.RedactSecrets(strings.TrimSpace(note))

	rec := HumanFeedbackRecord{
		Timestamp:     time.Now().UTC().Format(time.RFC3339Nano),
		SessionID:     sid,
		Branch:        br,
		Provider:      eng.Cfg.Provider,
		Model:         eng.Cfg.Model,
		PromptVersion: PromptVersion,
		Rating:        rating,
		Note:          note,
		LastPrompt:    lastUser,
		LastAnswer:    lastAssistant,
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return "", err
	}
	line = append(line, '\n')
	if err := os.MkdirAll(eng.Cfg.DataDir, 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(eng.Cfg.DataDir, "feedback.jsonl")
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.Write(line); err != nil {
		return "", err
	}
	return dst, nil
}
