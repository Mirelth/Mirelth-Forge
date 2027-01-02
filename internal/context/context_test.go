package context

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestAtCompletionExpansionAndMultimodal(t *testing.T) {
	cwd := t.TempDir()
	_ = os.MkdirAll(filepath.Join(cwd, "src", "auth"), 0o755)
	_ = os.WriteFile(filepath.Join(cwd, "src", "auth", "login.go"), []byte("package auth\nfunc Login() {}\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cwd, "shot.png"), []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3}, 0o644)

	matches := Complete(cwd, "log", 5)
	if len(matches) == 0 || matches[0] != "src/auth/login.go" {
		t.Fatalf("unexpected fuzzy completion: %+v", matches)
	}

	// Email addresses must be ignored, @login should fuzzy-resolve, @shot.png should attach as multimodal image
	msg, refs, warnings, err := BuildUserMessage(cwd, "请看 @login 和 @shot.png，联系 admin@example.com", nil)
	if err != nil {
		t.Fatalf("BuildUserMessage: %v (warnings=%v)", err, warnings)
	}
	if len(refs) != 2 {
		t.Fatalf("expected 2 resolved refs, got %+v (warnings=%v)", refs, warnings)
	}
	if !strings.Contains(msg.Content, "func Login()") {
		t.Fatalf("expected file content injected:\n%s", msg.Content)
	}
	if !msg.HasMultimodal() || len(msg.ContentParts) != 2 || msg.ContentParts[1].Type != string(synth.ContentTypeImageB64) {
		t.Fatalf("expected multimodal image part attached, got %+v", msg.ContentParts)
	}
}
