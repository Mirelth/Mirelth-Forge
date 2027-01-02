package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/snapshot"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestPlanModeGateDiffPreviewSnapshotsAndSSRF(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(home, 0o755)
	_ = os.WriteFile(filepath.Join(cwd, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: home, Mode: config.ModePlan, Yes: true})
	pol := security.NewPolicy(cfg.Approval)
	snaps := snapshot.NewStore(cwd, home, "s1")
	guard := &Guard{
		Cfg:       &cfg,
		Policy:    pol,
		Snapshots: snaps,
		Locks:     synth.NewFileLockManager(),
	}
	reg, err := RegisterAll(&cfg, guard, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	exec := synth.NewToolExecutor(reg)
	ctx := context.Background()

	// 1. Plan mode blocks write_file & mutating bash, allows read_file & git status
	writeCall := &synth.ToolFunctionCall{ID: "1", Name: "write_file", Args: `{"path":"x.txt","content":"hi"}`}
	res, err := exec.Execute(ctx, writeCall)
	if err != nil || !res.IsError || !strings.Contains(res.Content, "Plan") {
		t.Fatalf("expected Plan mode to block write_file, got res=%+v err=%v", res, err)
	}
	readCall := &synth.ToolFunctionCall{ID: "2", Name: "read_file", Args: `{"path":"main.go"}`}
	resRead, err := exec.Execute(ctx, readCall)
	if err != nil || resRead.IsError || !strings.Contains(resRead.Content, "package main") {
		t.Fatalf("expected Plan mode to allow read_file, got res=%+v err=%v", resRead, err)
	}

	// 2. Switch to Build mode -> write_file succeeds & creates snapshot
	cfg.Mode = config.ModeBuild
	res2, err := exec.Execute(ctx, writeCall)
	if err != nil || res2.IsError || guard.LastSnapshot == 0 {
		t.Fatalf("expected Build mode write + snapshot, got res=%+v err=%v snap=%d", res2, err, guard.LastSnapshot)
	}

	// 3. Diff preview generates colored unified diff
	detail, preview := BuildDiffPreview(cwd, "edit_file", map[string]any{
		"path":    "main.go",
		"old_str": "func main() {}",
		"new_str": "func main() { println(1) }",
	})
	if detail != "main.go" || !strings.Contains(preview, "\x1b[32m+") {
		t.Fatalf("unexpected diff preview: detail=%s preview=%q", detail, preview)
	}

	// 4. SSRF blocking (IPv6 NAT64 / loopback / hex IPv4)
	for _, u := range []string{"http://127.0.0.1:8080/", "http://0x7f000001/", "http://[64:ff9b::127.0.0.1]/"} {
		wf := &synth.ToolFunctionCall{ID: "3", Name: "web_fetch", Args: `{"url":"` + u + `"}`}
		wres, _ := exec.Execute(ctx, wf)
		if !wres.IsError {
			t.Fatalf("expected SSRF block for %s, got %+v", u, wres)
		}
	}
}
