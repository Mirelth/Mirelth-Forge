package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestAutonomousRecordsDistillationGatePhone(t *testing.T) {
	root := initAutonomousRepo(t, nil)
	dataDir := t.TempDir()
	// Seed repeated bad feedback so the distillation gate has a candidate.
	feedback := strings.Join([]string{
		`{"rating":"bad","note":"always verify exit codes"}`,
		`{"rating":"bad","note":"always verify exit codes"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dataDir, "feedback.jsonl"), []byte(feedback), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FORGE_DISTILL_VERIFY", "go version")
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: root, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	runner := func(_ context.Context, cfg config.Config, _ string, _ AutonomousHooks) (*TurnOutput, error) {
		_ = os.WriteFile(filepath.Join(cfg.Cwd, "impl.txt"), []byte("good\n"), 0o644)
		return &TurnOutput{Answer: "done"}, nil
	}
	res, err := RunAutonomous(context.Background(), cfg, "", "implement", AutonomousOptions{
		Runner:         runner,
		VerifyCommands: []string{"go run verify.go"},
		ApplyDistill:   true,
	})
	if err != nil {
		t.Fatalf("RunAutonomous: %v", err)
	}
	dec, _ := os.ReadFile(filepath.Join(res.DeliverableDir, "decisions.jsonl"))
	if !strings.Contains(string(dec), `"kind":"distill"`) || !strings.Contains(string(dec), "promoted=1") {
		t.Fatalf("autonomous decision log missing distillation gate result:\n%s", dec)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "distillation", "latest.json")); err != nil {
		t.Fatalf("distillation report missing: %v", err)
	}
}
