package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestGuardClassificationCoversMultiEditAndLSPWriteTools(t *testing.T) {
	mutating := []struct {
		name string
		args map[string]any
	}{
		{"multi_edit", map[string]any{"path": "a.go"}},
		{"lsp_rename", map[string]any{"path": "b.go"}},
		{"lsp_code_action", map[string]any{"path": "c.go"}},
	}
	for _, tc := range mutating {
		cls := classifyGuardCall(tc.name, tc.args, "/repo")
		if !cls.mutating || !cls.editsWorkspace {
			t.Fatalf("%s should be mutating workspace edit: %+v", tc.name, cls)
		}
		if len(cls.modifiedPaths) != 1 {
			t.Fatalf("%s modifiedPaths = %v, want 1", tc.name, cls.modifiedPaths)
		}
	}
	if cls := classifyGuardCall("lsp_hover", map[string]any{"path": "a.go"}, "/repo"); cls.mutating {
		t.Fatalf("lsp_hover must remain read-only: %+v", cls)
	}
	msgs := []synth.ChatMessage{
		{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: "1", Name: "multi_edit", Arguments: `{"path":"a.go","edits":[]}`}}},
		{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: "2", Name: "lsp_rename", Arguments: `{"path":"b.go"}`}}},
	}
	prog := scanGuardProgress(msgs, "/repo")
	if !prog.hasMutatingCall || prog.editsCount != 2 {
		t.Fatalf("guard progress = %+v, want 2 mutating edits", prog)
	}
	if prog.modifiedFiles["a.go"] == 0 || prog.modifiedFiles["b.go"] == 0 {
		t.Fatalf("modifiedFiles = %+v", prog.modifiedFiles)
	}
}

func TestHandoffCanMutateWorkspaceNewWriteTools(t *testing.T) {
	for _, name := range []string{"multi_edit", "lsp_rename", "lsp_code_action", "write_file", "bash"} {
		if !handoffCanMutateWorkspace(name) {
			t.Fatalf("handoffCanMutateWorkspace(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"read_file", "lsp_hover", "grep"} {
		if handoffCanMutateWorkspace(name) {
			t.Fatalf("handoffCanMutateWorkspace(%q) = true, want false", name)
		}
	}
}

func TestHandoffSummaryUsesGitStatusAndPreservesVerifiedChecks(t *testing.T) {
	cwd := t.TempDir()
	if out, err := exec.Command("git", "-C", cwd, "init").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(cwd, "untracked.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: t.TempDir(), Yes: true})
	eng := &Engine{Cfg: cfg, Todos: tools.NewTodoStore()}

	hs := newTurnHandoffState()
	hs.recordToolExecution("c1", "bash", `{"command":"go test ./..."}`, "PASS", false)
	for i := 0; i < 20; i++ {
		hs.recordToolExecution(
			"x"+string(rune('a'+i)),
			"read_file",
			`{"path":"internal/runtime/generated/very-long-path-name-with-lots-of-content-`+strings.Repeat("x", 40)+`.go"}`,
			strings.Repeat("long observation payload ", 80),
			false,
		)
	}
	summary := eng.buildTurnHandoffSummary("verify all the things", hs, 1)
	if len(summary) > handoffSummaryMaxBytes {
		t.Fatalf("summary length = %d > %d", len(summary), handoffSummaryMaxBytes)
	}
	for _, want := range []string{
		"## 原始目标", "## 已修改文件清单", "## 已验证命令", "## 已确认事实", "## 剩余步骤",
		"untracked.go", "已验证命令: $ go test ./...",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary missing %q:\n%s", want, summary)
		}
	}
	if !strings.HasSuffix(summary, handoffSummaryCloseTag) {
		t.Fatalf("summary missing closing tag:\n%s", summary)
	}
}

func TestHandoffSummaryEmptyBundleRenderMarkdownFallbacks(t *testing.T) {
	b := HandoffBundle{Goal: "do it", HandoffIndex: 2}
	md := b.RenderMarkdown()
	if !strings.Contains(md, "## 原始目标") || !strings.Contains(md, "do it") || !strings.Contains(md, "handoff #2") {
		t.Fatalf("RenderMarkdown = %s", md)
	}
}
