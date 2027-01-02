package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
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

	// After trusting, AGENTS.md appears in the static prefix before <environment>,
	// while persistent *.md memory is no longer injected unconditionally.
	if !security.TrustProjectInstructions(cfg) {
		t.Fatal("TrustProjectInstructions failed")
	}
	sp2 := BuildSystemPrompt(cfg)
	idxProj := strings.Index(sp2, "TRUSTED_MARKER_XYZ")
	idxEnv := strings.Index(sp2, "<environment>")
	if idxProj < 0 || idxEnv < 0 || !(idxProj < idxEnv) {
		t.Fatalf("unexpected prompt cache ordering: proj=%d env=%d", idxProj, idxEnv)
	}
	if strings.Contains(sp2, "MEM_MARKER_ABC") || strings.Contains(sp2, "<persistent-memory>") {
		t.Fatal("persistent *.md memory must not be injected unconditionally into BuildSystemPrompt")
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

func TestSystemPromptDateFrozenAtEngineInit(t *testing.T) {
	prev := promptClock
	defer func() {
		promptClock = prev
		freezePromptDateAt(prev())
	}()
	day1 := time.Date(2026, 12, 17, 23, 59, 10, 0, time.UTC)
	day2 := time.Date(2026, 12, 18, 0, 0, 10, 0, time.UTC)
	promptClock = func() time.Time { return day1 }

	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(dataDir, 0o700)
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, Yes: true})

	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()
	sp1 := BuildSystemPrompt(eng.Cfg)
	if !strings.Contains(sp1, "Date: 2026-12-17") {
		t.Fatalf("expected init date in system prompt")
	}
	if !strings.Contains(sp1, PromptVersion) || strings.Count(sp1, "Date: ") != 1 {
		t.Fatalf("unexpected system prompt date layout")
	}

	// Crossing midnight must not change the prompt built for the same session.
	promptClock = func() time.Time { return day2 }
	if err := eng.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}
	sp2 := BuildSystemPrompt(eng.Cfg)
	if sp1 != sp2 {
		t.Fatalf("system prompt bytes changed across midnight rebuild: len %d -> %d", len(sp1), len(sp2))
	}
	if !strings.Contains(sp2, "Date: 2026-12-17") {
		t.Fatalf("midnight rebuild busted frozen date: %q", sp2[strings.Index(sp2, "<environment>"):])
	}

	// A fresh Engine/Session initialized after midnight picks up the new date.
	eng2, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatalf("NewEngine after midnight: %v", err)
	}
	defer eng2.Close()
	sp3 := BuildSystemPrompt(eng2.Cfg)
	if !strings.Contains(sp3, "Date: 2026-12-18") {
		t.Fatalf("expected new session to capture new date")
	}
}

func TestPromptPrefixBytesStableAcrossOpenAIAndAnthropic(t *testing.T) {
	prev := promptClock
	defer func() {
		promptClock = prev
		freezePromptDateAt(prev())
	}()
	promptClock = func() time.Time { return time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC) }
	freezePromptDateNow()

	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(dataDir, 0o700)
	baseCfg := config.Config{
		Cwd:           cwd,
		DataDir:       dataDir,
		Mode:          config.ModeBuild,
		ContextLength: 128000,
	}
	sysPrompt := BuildSystemPrompt(baseCfg)
	if again := BuildSystemPrompt(baseCfg); again != sysPrompt {
		t.Fatal("system prompt bytes are not stable across repeated builds")
	}
	if !strings.Contains(sysPrompt, "Date: 2026-12-17") {
		t.Fatal("system prompt missing frozen date")
	}

	defs := config.ToolDefinitionsFromRegistry([]map[string]any{
		{"type": "function", "function": map[string]any{
			"name": "z_read", "description": "z", "parameters": map[string]any{"type": "object"},
		}},
		{"type": "function", "function": map[string]any{
			"name": "a_edit", "description": "a", "parameters": map[string]any{"type": "object"},
		}},
	})

	type capture struct {
		mu     sync.Mutex
		bodies []map[string]any
	}
	mustJSON := func(v any) []byte {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return raw
	}

	protocols := []string{"openai", "anthropic"}
	for _, protocol := range protocols {
		t.Run(protocol, func(t *testing.T) {
			cap := &capture{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode request: %v", err)
				}
				cap.mu.Lock()
				cap.bodies = append(cap.bodies, body)
				cap.mu.Unlock()
				w.Header().Set("Content-Type", "text/event-stream")
				if protocol == "openai" {
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\n")
					fmt.Fprint(w, "data: [DONE]\n\n")
					return
				}
				fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10}}}\n\n")
				fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n")
				fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n")
				fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			}))
			defer srv.Close()

			cfg := baseCfg
			cfg.Provider = protocol
			if protocol == "openai" {
				cfg.BaseURL = srv.URL + "/v1"
				cfg.APIKey = "sk-test"
				cfg.Model = "gpt-4o-mini"
			} else {
				cfg.BaseURL = srv.URL
				cfg.APIKey = "sk-ant-test"
				cfg.Model = "claude-sonnet-4-5"
			}
			provider, err := config.BuildProvider(cfg)
			if err != nil {
				t.Fatalf("BuildProvider: %v", err)
			}
			if sp, ok := provider.(interface {
				SetToolDefinitions([]synth.ToolDefinition)
			}); ok {
				sp.SetToolDefinitions(defs)
			}

			msgsA := []synth.ChatMessage{
				{Role: "system", Content: sysPrompt},
				{Role: "user", Content: "first question"},
			}
			msgsB := append(append([]synth.ChatMessage(nil), msgsA...),
				synth.ChatMessage{Role: "assistant", Content: "ok"},
				synth.ChatMessage{Role: "user", Content: "second question"},
			)
			for i, msgs := range [][]synth.ChatMessage{msgsA, msgsB} {
				ch, err := provider.Stream(context.Background(), &synth.CompletionRequest{Messages: msgs})
				if err != nil {
					t.Fatalf("Stream %d: %v", i, err)
				}
				var got strings.Builder
				for c := range ch {
					if c.Error != "" {
						t.Fatalf("Stream %d error: %s", i, c.Error)
					}
					got.WriteString(c.Content)
				}
				if got.String() != "ok" {
					t.Fatalf("Stream %d content = %q", i, got.String())
				}
			}

			cap.mu.Lock()
			defer cap.mu.Unlock()
			if len(cap.bodies) != 2 {
				t.Fatalf("captured %d requests, want 2", len(cap.bodies))
			}
			first, second := cap.bodies[0], cap.bodies[1]
			if protocol == "openai" {
				am, _ := first["messages"].([]any)
				bm, _ := second["messages"].([]any)
				if len(am) != 2 || len(bm) != 4 {
					t.Fatalf("unexpected messages lengths: %d/%d", len(am), len(bm))
				}
				if !bytes.Equal(mustJSON(am[:2]), mustJSON(bm[:2])) {
					t.Fatalf("openai message prefix drifted:\nA=%s\nB=%s", mustJSON(am[:2]), mustJSON(bm[:2]))
				}
				if !bytes.Equal(mustJSON(first["tools"]), mustJSON(second["tools"])) {
					t.Fatal("openai tool schema prefix is not byte-stable")
				}
				sysMsg, _ := am[0].(map[string]any)
				if sysMsg["content"] != sysPrompt {
					t.Fatal("openai system message does not match frozen system prompt")
				}
				toolsArr, _ := first["tools"].([]any)
				if len(toolsArr) != 2 {
					t.Fatalf("openai tools = %v", first["tools"])
				}
				firstName := toolsArr[0].(map[string]any)["function"].(map[string]any)["name"]
				secondName := toolsArr[1].(map[string]any)["function"].(map[string]any)["name"]
				if firstName != "a_edit" || secondName != "z_read" {
					t.Fatalf("openai tool schemas not sorted: %v, %v", firstName, secondName)
				}
				return
			}
			if !bytes.Equal(mustJSON(first["system"]), mustJSON(second["system"])) {
				t.Fatal("anthropic system blocks are not byte-stable")
			}
			if !bytes.Equal(mustJSON(first["tools"]), mustJSON(second["tools"])) {
				t.Fatal("anthropic tool schema prefix is not byte-stable")
			}
			am, _ := first["messages"].([]any)
			bm, _ := second["messages"].([]any)
			if len(am) != 1 || len(bm) != 3 {
				t.Fatalf("unexpected anthropic message lengths: %d/%d", len(am), len(bm))
			}
			if !bytes.Equal(mustJSON(am[0]), mustJSON(bm[0])) {
				t.Fatalf("anthropic message prefix drifted:\nA=%s\nB=%s", mustJSON(am[0]), mustJSON(bm[0]))
			}
			var sysText strings.Builder
			blocks, _ := first["system"].([]any)
			for _, b := range blocks {
				bm, _ := b.(map[string]any)
				txt, _ := bm["text"].(string)
				sysText.WriteString(txt)
			}
			if !strings.Contains(sysText.String(), "Date: 2026-12-17") {
				t.Fatal("anthropic system blocks lost frozen date")
			}
		})
	}
}
