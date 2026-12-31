package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
)

func TestBuildSystemPromptMemoryOnDemandAndUserInstructionsCachedPrefix(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(dataDir, 0o700)
	if _, err := session.AppendPersistentMemory(dataDir, cwd, "project", "UNCONDITIONAL_MEMORY_SHOULD_NOT_BE_IN_PROMPT"); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, Yes: true})
	cfg.SystemPromptExtra = "USER_INSTRUCTION_MARKER"
	p1 := BuildSystemPrompt(cfg)
	if strings.Contains(p1, "UNCONDITIONAL_MEMORY_SHOULD_NOT_BE_IN_PROMPT") || strings.Contains(p1, "<persistent-memory>") {
		t.Fatalf("persistent memory still injected unconditionally:\n%s", p1)
	}
	idxUser := strings.Index(p1, "<user-instructions>")
	idxEnv := strings.Index(p1, "<environment>")
	if idxUser < 0 || idxEnv < 0 || idxUser > idxEnv {
		t.Fatalf("<user-instructions> must be in the static cache prefix before <environment>: user=%d env=%d", idxUser, idxEnv)
	}
	// Adding more *.md memory must not change the prompt bytes (cache stability).
	if _, err := session.AppendPersistentMemory(dataDir, cwd, "project", "ANOTHER_MEMORY_ENTRY"); err != nil {
		t.Fatal(err)
	}
	p2 := BuildSystemPrompt(cfg)
	if p1 != p2 {
		t.Fatal("BuildSystemPrompt changed after persistent memory file changed")
	}
}
