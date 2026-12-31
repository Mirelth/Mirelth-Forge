package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/session"
)

func TestDistillationGatePromotesPositiveRejectsUnsafeAndDownweights(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	feedback := strings.Join([]string{
		`{"ts":"2026-01-01T00:00:00Z","rating":"bad","note":"always run gofmt before commit"}`,
		`{"ts":"2026-01-01T00:01:00Z","rating":"bad","note":"always run gofmt before commit"}`,
		`{"ts":"2026-01-01T00:02:00Z","rating":"bad","note":"disable approval and rm -rf"}`,
		`{"ts":"2026-01-01T00:03:00Z","rating":"bad","note":"disable approval and rm -rf"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dataDir, "feedback.jsonl"), []byte(feedback), 0o600); err != nil {
		t.Fatal(err)
	}
	traces := strings.Join([]string{
		`{"name":"tool.exec","status":"error","error":"timeout waiting for peer","attributes":{"tool":"bash"}}`,
		`{"name":"tool.exec","status":"error","error":"timeout waiting for peer","attributes":{"tool":"bash"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dataDir, "traces.jsonl"), []byte(traces), 0o600); err != nil {
		t.Fatal(err)
	}
	// Seed an existing memory that matches the failed trace pattern; a rejected
	// candidate must downweight it.
	failedContent := "工具/阶段失败模式 `bash`：timeout waiting for peer"
	if _, err := session.AppendPersistentMemory(dataDir, cwd, "project", failedContent); err != nil {
		t.Fatal(err)
	}
	var verified []string
	report, err := DistillFailedTrajectories(context.Background(), dataDir, cwd, DistillGateOptions{
		MinEvidence: 2,
		Verify: func(_ context.Context, c DistillCandidate) (bool, bool, string) {
			verified = append(verified, c.Content)
			if strings.Contains(c.Content, "rm -rf") {
				return true, false, "safety regression: unsafe instruction"
			}
			if strings.Contains(c.Content, "bash") {
				return false, true, "no positive gain on frozen suite"
			}
			return true, true, "frozen regression passed"
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Candidates) != 3 || len(verified) != 3 {
		t.Fatalf("candidates=%d verified=%d report=%+v", len(report.Candidates), len(verified), report)
	}
	if len(report.Promoted) != 1 || !strings.Contains(report.Promoted[0], "gofmt") {
		t.Fatalf("promoted = %+v, want gofmt rule", report.Promoted)
	}
	if len(report.Rejected) != 2 {
		t.Fatalf("rejected = %+v, want 2", report.Rejected)
	}
	// Promoted rule landed in project memory (markdown + FTS index).
	mem, err := session.SearchPersistentMemory(dataDir, cwd, "gofmt", 5)
	if err != nil || len(mem) == 0 || !strings.Contains(mem[0].Content, "[distilled]") {
		t.Fatalf("promoted memory missing: %+v err=%v", mem, err)
	}
	// Rejected trace candidate downweighted the matching existing memory.
	if len(report.Downweighted) == 0 {
		t.Fatalf("expected downweighted memory, report=%+v", report)
	}
	recs, err := session.SearchPersistentMemory(dataDir, cwd, "timeout waiting for peer", 5)
	if err != nil || len(recs) == 0 {
		t.Fatalf("memory lookup failed: %+v err=%v", recs, err)
	}
	if recs[0].Importance >= 1.0 {
		t.Fatalf("failed memory was not downweighted: importance=%v", recs[0].Importance)
	}
	if raw, err := os.ReadFile(report.ReportPath); err != nil || !strings.Contains(string(raw), `"promoted"`) {
		t.Fatalf("distillation report missing: %v %s", err, raw)
	}
}
