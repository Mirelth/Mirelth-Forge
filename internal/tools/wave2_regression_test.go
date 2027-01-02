package tools

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestWave2IsBlockedIPUsesSharedSSRFHelper(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "10.0.0.1", "100.64.0.1", "169.254.169.254",
		"64:ff9b::127.0.0.1", "64:ff9b:1::1", "2002:7f00:0001::1",
		"2001:0000:4136:e378:8000:63bf:3fff:fdd2", "2001:db8::1",
	}
	for _, s := range blocked {
		ip := net.ParseIP(s)
		if !IsBlockedIP(ip) {
			t.Errorf("IsBlockedIP(%s) = false, want true", s)
		}
	}
	if IsBlockedIP(net.ParseIP("93.184.216.34")) {
		t.Error("public IPv4 must not be blocked")
	}
}

func TestWave2ApprovalNeverBlocksTaintedExfilTool(t *testing.T) {
	guard := newP18Guard(t)
	if guard.Policy.Mode() != config.ApprovalNever {
		t.Fatalf("expected ApprovalNever mode, got %v", guard.Policy.Mode())
	}
	var ran bool
	tool := &guardedTool{
		readOnly: false,
		guard:    guard,
		inner: &simpleTool{
			name: "write_file",
			fn: func(_ context.Context, _ map[string]any) (*synth.ToolResult, error) {
				ran = true
				return synth.NewToolResult("ok"), nil
			},
		},
	}
	raw, _ := json.Marshal(map[string]any{"path": "a.txt", "content": "hi"})
	// Non-tainted ApprovalNever still runs.
	if res, err := tool.Execute(context.Background(), raw); err != nil || res.IsError || !ran {
		t.Fatalf("non-tainted call should succeed: res=%+v err=%v ran=%v", res, err, ran)
	}
	ran = false
	guard.MarkTainted("web_fetch")
	res, err := tool.Execute(context.Background(), raw)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "污点安全策略") || ran {
		t.Fatalf("tainted ApprovalNever exfil tool must be blocked: res=%+v ran=%v", res, ran)
	}
	if m := guard.TrajectorySnapshot(); m.TaintedEscalations != 1 {
		t.Fatalf("expected TaintedEscalations=1, got %d", m.TaintedEscalations)
	}
}

func TestWave2IsUntrustedSourceIncludesComputerTools(t *testing.T) {
	for _, name := range []string{"computer_screenshot", "computer_ui_tree", "computer_windows"} {
		if !isUntrustedSourceTool(name) {
			t.Errorf("%s must be classified as untrusted source tool", name)
		}
	}
}

func TestWave2ApplyPatchDashLinesAndFuzzyAmbiguity(t *testing.T) {
	patch := `--- a/doc.md
+++ b/doc.md
@@ -1,3 +1,2 @@
 header
--- old divider
 footer
`
	files := parseUnifiedDiff(patch)
	if len(files) != 1 || len(files[0].hunks) != 1 {
		t.Fatalf("parseUnifiedDiff mis-parsed '--- ' inside hunk: %+v", files)
	}
	h := files[0].hunks[0]
	if len(h.oldLines) != 3 || h.oldLines[1] != "-- old divider" {
		t.Fatalf("unexpected hunk oldLines: %+v", h.oldLines)
	}

	// Ambiguous fuzzy fallback must be rejected instead of modifying first match.
	dupContent := "func a() {\n  x :=  1\n}\nfunc b() {\n  x :=  1\n}\n"
	_, err := applyHunks(dupContent, []patchHunk{{
		oldStart: 1,
		oldLines: []string{"x := 1"},
		newLines: []string{"x := 2"},
	}})
	if err == nil || !strings.Contains(err.Error(), "歧义") {
		t.Fatalf("expected ambiguity error for duplicated fuzzy hunk, got: %v", err)
	}
}

func TestWave2ToolSearchDefaultLimitDescription(t *testing.T) {
	tool := newToolSearchTool(synth.NewToolRegistry(), nil)
	if !strings.Contains(string(tool.Parameters()), "默认 12") {
		t.Fatalf("tool_search schema description should match default 12: %s", string(tool.Parameters()))
	}
}

func TestWave2HashlinePreviewRuneSafe(t *testing.T) {
	lines := []string{strings.Repeat("汉", 100)}
	_, _, msg := validateAnchorRange(lines, "1#000", "")
	if msg == "" || !utf8.ValidString(msg) {
		t.Fatalf("expected valid UTF-8 error message, got valid=%v msg=%q", utf8.ValidString(msg), msg)
	}
}

func TestWave2BashExecCommandAppliesFormatBashBody(t *testing.T) {
	cfg := config.Load(config.Overrides{Cwd: t.TempDir(), DataDir: t.TempDir()})
	guard := &Guard{
		Cfg:    &cfg,
		Policy: security.NewPolicy(config.ApprovalNever),
		ExecCommand: func(context.Context, string, string, time.Duration, map[string]string) (string, string, int, error) {
			return strings.Repeat("x", 20000), "", 0, nil
		},
	}
	res, err := newBashTool(&cfg, guard).fn(context.Background(), map[string]any{"command": "echo big"})
	if err != nil {
		t.Fatalf("bash error: %v", err)
	}
	if len(res.Content) >= 20000 || !strings.Contains(res.Content, "截断") {
		t.Fatalf("expected ExecCommand output to be truncated by formatBashBody, len=%d", len(res.Content))
	}
}

func TestWave2WriteFileAtomicNoTempLeftover(t *testing.T) {
	dir := t.TempDir()
	abs := filepath.Join(dir, "script.sh")
	if err := writeFilePreserveModeAtomic(abs, []byte("#!/bin/sh\necho hi\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeFilePreserveModeAtomic(abs, []byte("#!/bin/sh\necho bye\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "script.sh" {
		t.Fatalf("unexpected leftover files: %+v", entries)
	}
	got, _ := os.ReadFile(abs)
	if string(got) != "#!/bin/sh\necho bye\n" {
		t.Fatalf("unexpected content: %q", string(got))
	}
}
