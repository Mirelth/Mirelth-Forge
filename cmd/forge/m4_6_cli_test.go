package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDistillCLIDryRunApplyAndJSON(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	feedback := strings.Join([]string{
		`{"rating":"bad","note":"always run gofmt before commit"}`,
		`{"rating":"bad","note":"always run gofmt before commit"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dataDir, "feedback.jsonl"), []byte(feedback), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FORGE_DISTILL_VERIFY", "go version")

	// Default dry-run: gate verdict printed but memory untouched.
	code, out := captureStdout(t, func() int { return runDistill(nil, dataDir, cwd, false, 2, false) })
	if code != 0 || !strings.Contains(out, "晋升 1") || !strings.Contains(out, "dry-run") {
		t.Fatalf("dry-run code=%d out=\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "memory", "projects")); err == nil {
		// project memory might not exist; check markdown file content instead below
	}
	memFile := ""
	if entries, _ := os.ReadDir(filepath.Join(dataDir, "memory", "projects")); len(entries) > 0 {
		memFile = filepath.Join(dataDir, "memory", "projects", entries[0].Name())
	}
	if memFile != "" {
		if raw, _ := os.ReadFile(memFile); strings.Contains(string(raw), "[distilled]") {
			t.Fatalf("dry-run wrote distilled memory: %s", raw)
		}
	}

	code, out = captureStdout(t, func() int { return runDistill([]string{"--apply", "--json"}, dataDir, cwd, false, 2, false) })
	if code != 0 || !strings.Contains(out, `"promoted"`) || !strings.Contains(out, "gofmt") {
		t.Fatalf("apply json code=%d out=\n%s", code, out)
	}
	// Verify the distilled rule persisted through the normal memory store.
	found := false
	_ = filepath.WalkDir(dataDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.HasSuffix(path, ".md") {
			if raw, _ := os.ReadFile(path); strings.Contains(string(raw), "[distilled]") && strings.Contains(string(raw), "gofmt") {
				found = true
			}
		}
		return nil
	})
	if !found {
		t.Fatalf("applied distill rule not persisted under %s", dataDir)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "distillation", "latest.json")); err != nil {
		t.Fatalf("distillation report not written: %v", err)
	}
}
