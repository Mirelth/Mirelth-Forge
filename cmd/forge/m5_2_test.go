package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPermissionsSuggestCLI(t *testing.T) {
	dir := t.TempDir()
	lines := strings.Join([]string{
		`{"ts":"2026-01-01T00:00:00Z","tool":"read_file","target":"pkg/a.go","readOnly":true,"decision":"ask","userChoice":"yes"}`,
		`{"ts":"2026-01-01T00:01:00Z","tool":"read_file","target":"pkg/b.go","readOnly":true,"decision":"ask","userChoice":"yes"}`,
		`{"ts":"2026-01-01T00:02:00Z","tool":"bash","target":"rm -rf /","readOnly":false,"decision":"ask","userChoice":"yes"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "audit.jsonl"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out := captureStdout(t, func() int { return runPermissions([]string{"suggest", "--min-count", "2"}, dir) })
	if code != 0 || !strings.Contains(out, "allow:read_file:read_file") || strings.Contains(out, "rm -rf") || strings.Contains(out, "bash") {
		t.Fatalf("code=%d out=\n%s", code, out)
	}
	code, out = captureStdout(t, func() int { return runPermissions([]string{"suggest", "--json", "--min-count", "2"}, dir) })
	if code != 0 || !strings.Contains(out, `"suggestions"`) || !strings.Contains(out, `"read_file"`) {
		t.Fatalf("json code=%d out=\n%s", code, out)
	}
	if code, _ := captureStdout(t, func() int { return runPermissions([]string{"bogus"}, dir) }); code != 2 {
		t.Fatalf("usage code = %d, want 2", code)
	}
}
