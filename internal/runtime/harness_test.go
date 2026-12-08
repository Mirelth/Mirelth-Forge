package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

func TestPromptCacheOrderAndInstructionsTrust(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(dataDir, 0o700)
	_ = os.WriteFile(filepath.Join(cwd, "AGENTS.md"), []byte("TRUSTED_MARKER_XYZ"), 0o644)
	_, _ = session.AppendPersistentMemory(dataDir, cwd, "project", "MEM_MARKER_ABC")

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, Yes: true})

	// Untrusted AGENTS.md must NOT be injected into system prompt
	sp1 := BuildSystemPrompt(cfg)
	if strings.Contains(sp1, "TRUSTED_MARKER_XYZ") {
		t.Fatal("untrusted AGENTS.md should not appear in system prompt")
	}
	if !strings.Contains(sp1, PromptVersion) || !strings.Contains(sp1, "Anti-Prompt-Injection") {
		t.Fatal("expected upgraded versioned basePrompt with anti-injection policy")
	}

	// After trusting, AGENTS.md appears BEFORE <persistent-memory> and <environment>
	if !security.TrustProjectInstructions(cfg) {
		t.Fatal("TrustProjectInstructions failed")
	}
	sp2 := BuildSystemPrompt(cfg)
	idxProj := strings.Index(sp2, "TRUSTED_MARKER_XYZ")
	idxMem := strings.Index(sp2, "<persistent-memory>")
	idxEnv := strings.Index(sp2, "<environment>")
	if idxProj < 0 || idxMem < 0 || idxEnv < 0 || !(idxProj < idxMem && idxMem < idxEnv) {
		t.Fatalf("unexpected prompt cache ordering: proj=%d mem=%d env=%d", idxProj, idxMem, idxEnv)
	}
}

func TestTaintEscalationAuditFeedbackAndTrace(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(dataDir, 0o700)

	asked := false
	cfg := config.Load(config.Overrides{
		Provider: "demo",
		Cwd:      cwd,
		DataDir:  dataDir,
		Mode:     config.ModeBuild,
		Approval: config.ApprovalWrites,
	})
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(req tools.ApprovalPrompt) tools.ApprovalChoice {
			if strings.Contains(req.Preview, "污点安全升级") {
				asked = true
			}
			return tools.ChoiceNo
		},
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	// Allow writes via session rule, then taint the session and verify escalation to Ask.
	eng.Policy.Remember(security.ApprovalRule{Tool: "write", Pattern: "**", Label: "write:**", Scope: security.ScopeSession})
	eng.Guard.MarkTainted("web_fetch")

	wt, ok := eng.Registry.Get("write_file")
	if !ok {
		t.Fatal("write_file tool missing")
	}
	res, err := wt.Execute(ctx, json.RawMessage(`{"path":"a.txt","content":"hi"}`))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !asked || !res.IsError {
		t.Fatalf("expected taint escalation to trigger Confirm and deny on ChoiceNo; asked=%v res=%+v", asked, res)
	}

	// Verify audit.jsonl was written.
	if raw, err := os.ReadFile(eng.Audit.Path()); err != nil || !strings.Contains(string(raw), `"tainted":true`) {
		t.Fatalf("expected tainted audit entry in %s, err=%v raw=%s", eng.Audit.Path(), err, string(raw))
	}

	// Run a turn, persist Todos, verify trace.jsonl and feedback.jsonl export.
	eng.Todos.Set([]tools.TodoItem{{ID: "t1", Content: "check state", Status: "done"}})
	if _, err := eng.RunTurn(ctx, "测试轨迹与状态持久化", nil, nil, nil, nil); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if raw, err := os.ReadFile(eng.Trace.Path()); err != nil || !strings.Contains(string(raw), `"name":"turn.run"`) {
		t.Fatalf("expected turn.run span in traces.jsonl, err=%v raw=%s", err, string(raw))
	}
	fbPath, err := ExportHumanFeedback(eng, "bad", "leaked sk-proj-abcdefghijklmnopqrstuvwxyz123456")
	if err != nil {
		t.Fatalf("ExportHumanFeedback: %v", err)
	}
	fbRaw, _ := os.ReadFile(fbPath)
	if strings.Contains(string(fbRaw), "sk-proj-abcdefghijklmnopqrstuvwxyz123456") || !strings.Contains(string(fbRaw), "[REDACTED:API_KEY]") {
		t.Fatalf("expected redacted feedback record, got: %s", string(fbRaw))
	}

	// Reload session and confirm Todo state persisted across /resume.
	loaded, err := session.Load(dataDir, eng.Tree.ID)
	if err != nil {
		t.Fatalf("session.Load: %v", err)
	}
	eng.Todos.Set(nil)
	if err := eng.ResumeSession(ctx, loaded); err != nil {
		t.Fatalf("ResumeSession: %v", err)
	}
	if len(eng.Todos.List()) != 1 || eng.Todos.List()[0].Content != "check state" {
		t.Fatalf("expected todos restored on ResumeSession, got %+v", eng.Todos.List())
	}
}
