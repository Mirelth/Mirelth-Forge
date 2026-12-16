package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestRunOnceUsageJSON(t *testing.T) {
	usagePath := filepath.Join(t.TempDir(), "nested", "usage.json")
	t.Setenv("FORGE_USAGE_JSON", usagePath)

	cfg := config.Config{
		Provider: "demo",
		DataDir:  t.TempDir(),
		Cwd:      t.TempDir(),
		Approval: config.ApprovalNever,
		MaxTurns: 4,
	}
	code := RunOnce(context.Background(), cfg, "hello", nil)
	if code != 0 {
		t.Fatalf("RunOnce returned %d, want 0", code)
	}

	raw, err := os.ReadFile(usagePath)
	if err != nil {
		t.Fatalf("failed to read usage JSON %s: %v", usagePath, err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("failed to unmarshal usage JSON: %v\nraw: %s", err, string(raw))
	}
	for _, key := range []string{"input_tokens", "output_tokens", "cache_read_tokens", "cache_creation_tokens", "cost_usd"} {
		if _, ok := got[key]; !ok {
			t.Fatalf("missing key %q in usage JSON: %s", key, string(raw))
		}
	}
}
