package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"
)

func utf16LEBytes(s string) []byte {
	out := []byte{0xFF, 0xFE}
	for _, u := range utf16.Encode([]rune(s)) {
		out = append(out, byte(u), byte(u>>8))
	}
	return out
}

func TestReadFileDecodesLegacyEncodings(t *testing.T) {
	dir := t.TempDir()
	gbkPath := filepath.Join(dir, "gbk.txt")
	// "订单总额：596.60" in GBK.
	gbk := []byte{0xB6, 0xA9, 0xB5, 0xA5, 0xD7, 0xDC, 0xB6, 0xEE, 0xA3, 0xBA, '5', '9', '6', '.', '6', '0'}
	if err := os.WriteFile(gbkPath, gbk, 0o644); err != nil {
		t.Fatal(err)
	}
	utf16Path := filepath.Join(dir, "utf16.txt")
	if err := os.WriteFile(utf16Path, utf16LEBytes("PowerShell 输出：成功"), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := newReadFileTool(dir, nil)
	for _, tc := range []struct{ name, want string }{
		{"gbk.txt", "订单总额：596.60"},
		{"utf16.txt", "PowerShell 输出：成功"},
	} {
		raw, _ := json.Marshal(map[string]any{"path": tc.name})
		res, err := tool.Execute(context.Background(), raw)
		if err != nil || res == nil {
			t.Fatalf("%s: err=%v", tc.name, err)
		}
		if res.IsError {
			t.Fatalf("%s: unexpected tool error: %s", tc.name, res.Content)
		}
		if !strings.Contains(res.Content, tc.want) {
			t.Fatalf("%s: content missing %q:\n%s", tc.name, tc.want, res.Content)
		}
		if strings.ContainsRune(res.Content, 0xFFFD) {
			t.Fatalf("%s: decoded content still has replacement characters", tc.name)
		}
		if !strings.Contains(res.Content, "[decoded from ") {
			t.Fatalf("%s: missing encoding note:\n%s", tc.name, res.Content)
		}
	}
}

func TestShellDetectionHonoursOverride(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific shell override test")
	}
	t.Setenv("FORGE_SHELL", "cmd")
	if got := detectShell(); got.Kind != "cmd" {
		t.Fatalf("kind = %q, want cmd", got.Kind)
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "bash.exe")
	if err := os.WriteFile(fake, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FORGE_SHELL", "")
	t.Setenv("FORGE_GIT_BASH", fake)
	if got := detectShell(); got.Kind != "bash" || got.Path != fake {
		t.Fatalf("got %+v", got)
	}
}
