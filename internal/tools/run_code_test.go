package tools

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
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
