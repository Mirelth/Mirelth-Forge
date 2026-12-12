package tools

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

func TestRunCodePython(t *testing.T) {
	if _, err := exec.LookPath("python"); err != nil {
		if _, err := exec.LookPath("python3"); err != nil {
			t.Skip("no python interpreter")
		}
	}
	dir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: dir, DataDir: dir, Mode: config.ModeBuild, Yes: true, RunCode: true})
	tool := newRunCodeTool(&cfg, nil)
	raw, _ := json.Marshal(map[string]any{"language": "python", "code": "print(6*7)"})
	res, err := tool.Execute(context.Background(), raw)
	if err != nil || res == nil {
		t.Fatalf("err=%v", err)
	}
	if res.IsError || !strings.Contains(res.Content, "42") {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !strings.Contains(res.Content, "[exit 0]") {
		t.Fatalf("missing exit marker: %s", res.Content)
	}

	raw, _ = json.Marshal(map[string]any{"language": "python", "code": "import sys; sys.exit(3)"})
	res, _ = tool.Execute(context.Background(), raw)
	if !res.IsError || !strings.Contains(res.Content, "[exit 3]") {
		t.Fatalf("non-zero exit not surfaced: %+v", res)
	}
}

func TestRunCodeRegistrationIsOptIn(t *testing.T) {
	dir := t.TempDir()
	base := config.Load(config.Overrides{Provider: "demo", Cwd: dir, DataDir: dir, Mode: config.ModeBuild, Yes: true})
	guard := &Guard{Cfg: &base, Policy: security.NewPolicy(base.Approval), Locks: synth.NewFileLockManager()}
	reg, err := RegisterAll(&base, guard, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("run_code"); ok {
		t.Fatal("run_code must be opt-in")
	}
	on := base
	on.RunCode = true
	guard2 := &Guard{Cfg: &on, Policy: security.NewPolicy(on.Approval), Locks: synth.NewFileLockManager()}
	reg2, err := RegisterAll(&on, guard2, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg2.Get("run_code"); !ok {
		t.Fatal("run_code should be registered when enabled")
	}
}
