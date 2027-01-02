package tools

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
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func clearProgressEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		session.ProgressEnvHeadless, session.ProgressEnvEval, session.ProgressEnvHarbor,
		session.ProgressUsageJSONEnv, session.ProgressEvalModeEnv, session.ProgressHarborTaskEnv,
		session.ProgressModeEnv, "FORGE_PROGRESS_MIRROR",
	} {
		t.Setenv(key, "")
	}
}

func TestProgressNoteReadOnlySemantics(t *testing.T) {
	if !ProgressNoteReadOnly(map[string]any{}) {
		t.Fatal("omitted action must be read-only")
	}
	if !ProgressNoteReadOnly(map[string]any{"action": "read"}) {
		t.Fatal("read action must be read-only")
	}
	for _, action := range []string{"update", "checkpoint", "archive"} {
		if ProgressNoteReadOnly(map[string]any{"action": action}) {
			t.Fatalf("%s must be write-gated", action)
		}
	}
}

func TestProgressNoteToolLifecycleAndRedaction(t *testing.T) {
	clearProgressEnv(t)
	dataDir := t.TempDir()
	cwd := t.TempDir()
	cfg := &config.Config{
		Provider:                "demo",
		Cwd:                     cwd,
		DataDir:                 dataDir,
		Mode:                    config.ModeBuild,
		Approval:                config.ApprovalNever,
		Interactive:             true,
		WorkspaceProgressMirror: true,
	}
	guard := &Guard{Cfg: cfg, Policy: security.NewPolicy(config.ApprovalNever)}
	tool := newProgressNoteTool(cfg, guard)

	res := runTool(t, tool, map[string]any{"action": "read"})
	if res.isError || !strings.Contains(res.content, "没有活跃") {
		t.Fatalf("read on missing ledger = %+v", res)
	}

	openAIKey := "sk" + "-proj-" + strings.Repeat("A", 24)
	res = runTool(t, tool, map[string]any{
		"action": "update",
		"goal":   "实现跨会话进度账本",
		"checklist": []any{
			map[string]any{"id": "t1", "text": "调研现状", "status": "done"},
			map[string]any{"id": "t2", "text": "实现工具", "status": "in_progress"},
			map[string]any{"id": "t3", "text": "补充测试", "status": "pending"},
		},
		"findings": []any{"关键文件 internal/session/progress.go", "泄漏密钥 " + openAIKey},
		"blockers": []any{"下一步：补充三会话接力单测"},
		"summary":  "完成第一阶段",
	})
	if res.isError {
		t.Fatalf("update failed: %s", res.content)
	}
	if strings.Contains(res.content, openAIKey) {
		t.Fatalf("tool output leaked secret: %s", res.content)
	}

	active, mirror := session.ProgressPaths(dataDir, cwd)
	raw, err := os.ReadFile(active)
	if err != nil {
		t.Fatalf("read active ledger: %v", err)
	}
	text := string(raw)
	for _, want := range []string{
		"实现跨会话进度账本",
		"- [x] (t1) 调研现状",
		"- [~] (t2) 实现工具",
		"- [ ] (t3) 补充测试",
		"关键文件 internal/session/progress.go",
		"下一步：补充三会话接力单测",
		"完成第一阶段",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("ledger missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, openAIKey) {
		t.Fatalf("ledger leaked secret:\n%s", text)
	}
	if !strings.Contains(text, "[REDACTED") {
		t.Fatalf("expected redaction marker:\n%s", text)
	}
	mirrorRaw, err := os.ReadFile(mirror)
	if err != nil {
		t.Fatalf("mirror not written: %v", err)
	}
	if strings.Contains(string(mirrorRaw), openAIKey) || !strings.Contains(string(mirrorRaw), "实现跨会话进度账本") {
		t.Fatalf("unexpected mirror content:\n%s", mirrorRaw)
	}
	gi, err := os.ReadFile(filepath.Join(cwd, ".forge", ".gitignore"))
	if err != nil || !strings.Contains(string(gi), "progress.md") {
		t.Fatalf("mirror gitignore missing: %v %q", err, gi)
	}

	res = runTool(t, tool, map[string]any{"action": "read"})
	if res.isError || !strings.Contains(res.content, "关键文件 internal/session/progress.go") || strings.Contains(res.content, openAIKey) {
		t.Fatalf("read result = %+v", res)
	}

	res = runTool(t, tool, map[string]any{
		"action":       "checkpoint",
		"summary":      "进入第二阶段",
		"add_findings": []any{"新发现：会话锁有效"},
		"add_blockers": []any{"新阻塞：需要三会话验收"},
	})
	if res.isError {
		t.Fatalf("checkpoint failed: %s", res.content)
	}
	loaded, err := session.LoadProgress(dataDir, cwd)
	if err != nil {
		t.Fatalf("LoadProgress: %v", err)
	}
	if len(loaded.Trail) != 2 || loaded.Trail[1].Text != "进入第二阶段" {
		t.Fatalf("trail = %+v", loaded.Trail)
	}
	if !containsProgressLine(loaded.Findings, "新发现：会话锁有效") || !containsProgressLine(loaded.Blockers, "新阻塞：需要三会话验收") {
		t.Fatalf("checkpoint sections not appended: findings=%v blockers=%v", loaded.Findings, loaded.Blockers)
	}

	res = runTool(t, tool, map[string]any{"action": "archive"})
	if res.isError || !strings.Contains(res.content, "已归档") {
		t.Fatalf("archive result = %+v", res)
	}
	if session.ProgressExists(dataDir, cwd) {
		t.Fatal("active ledger still exists after archive")
	}
	if _, err := os.Stat(mirror); !os.IsNotExist(err) {
		t.Fatalf("mirror still exists after archive: %v", err)
	}
	entries, err := os.ReadDir(session.ProgressArchiveDir(dataDir, cwd))
	if err != nil || len(entries) != 1 {
		t.Fatalf("archive entries = %v err=%v", entries, err)
	}
	res = runTool(t, tool, map[string]any{"action": "read"})
	if res.isError || !strings.Contains(res.content, "没有活跃") {
		t.Fatalf("read after archive = %+v", res)
	}
}

func containsProgressLine(lines []string, want string) bool {
	for _, line := range lines {
		if line == want {
			return true
		}
	}
	return false
}

func TestProgressNoteGuardGatesReadVsWritePerAction(t *testing.T) {
	clearProgressEnv(t)
	dataDir := t.TempDir()
	cwd := t.TempDir()
	cfg := &config.Config{
		Provider:    "demo",
		Cwd:         cwd,
		DataDir:     dataDir,
		Mode:        config.ModePlan,
		Approval:    config.ApprovalWrites,
		Interactive: true,
	}
	guard := &Guard{Cfg: cfg, Policy: security.NewPolicy(config.ApprovalWrites), Locks: synth.NewFileLockManager()}
	gt := &guardedTool{inner: newProgressNoteTool(cfg, guard), readOnly: false, guard: guard}

	res, err := gt.Execute(context.Background(), json.RawMessage(`{"action":"read"}`))
	if err != nil || res == nil || res.IsError {
		t.Fatalf("read must be allowed in Plan mode: err=%v res=%+v", err, res)
	}
	res, err = gt.Execute(context.Background(), json.RawMessage(`{"action":"update","goal":"计划模式禁止写入"}`))
	if err != nil || res == nil || !res.IsError || !strings.Contains(res.Content, "Plan") {
		t.Fatalf("write must be blocked in Plan mode: err=%v res=%+v", err, res)
	}

	cfg.Mode = config.ModeBuild
	guard.Confirm = func(ApprovalPrompt) ApprovalChoice { return ChoiceNo }
	res, err = gt.Execute(context.Background(), json.RawMessage(`{"action":"update","goal":"被拒绝的写入"}`))
	if err != nil || res == nil || !res.IsError || !strings.Contains(res.Content, "拒绝") {
		t.Fatalf("write must honor approval denial: err=%v res=%+v", err, res)
	}
	if session.ProgressExists(dataDir, cwd) {
		t.Fatal("denied write created a ledger")
	}

	guard.Confirm = func(ApprovalPrompt) ApprovalChoice { return ChoiceYes }
	res, err = gt.Execute(context.Background(), json.RawMessage(`{"action":"update","goal":"批准的写入"}`))
	if err != nil || res == nil || res.IsError {
		t.Fatalf("approved write failed: err=%v res=%+v", err, res)
	}
	loaded, err := session.LoadProgress(dataDir, cwd)
	if err != nil || len(loaded.ActiveGoal) != 1 || loaded.ActiveGoal[0] != "批准的写入" {
		t.Fatalf("approved write not persisted: err=%v ledger=%+v", err, loaded)
	}
}

func TestTodoWriteSyncsProgressChecklist(t *testing.T) {
	clearProgressEnv(t)
	dataDir := t.TempDir()
	cwd := t.TempDir()
	cfg := &config.Config{
		Provider:    "demo",
		Cwd:         cwd,
		DataDir:     dataDir,
		Mode:        config.ModeBuild,
		Approval:    config.ApprovalNever,
		Interactive: true,
	}
	guard := &Guard{Cfg: cfg, Policy: security.NewPolicy(config.ApprovalNever), Todos: NewTodoStore()}
	tool := newTodoWriteTool(guard)

	runTool(t, tool, map[string]any{"items": []any{
		map[string]any{"id": "t1", "content": "一", "status": "pending"},
		map[string]any{"id": "t2", "content": "二", "status": "pending"},
	}})
	if session.ProgressExists(dataDir, cwd) {
		t.Fatal("two todo items without an active ledger must not create one")
	}

	res := runTool(t, tool, map[string]any{"items": []any{
		map[string]any{"id": "t1", "content": "已完成步骤", "status": "done"},
		map[string]any{"id": "t2", "content": "进行中步骤", "status": "in_progress"},
		map[string]any{"id": "t3", "content": "待办步骤", "status": "pending"},
	}})
	if res.isError {
		t.Fatalf("todo_write failed: %s", res.content)
	}
	loaded, err := session.LoadProgress(dataDir, cwd)
	if err != nil {
		t.Fatalf("three todo items should sync a ledger: %v", err)
	}
	if len(loaded.Checklist) != 3 {
		t.Fatalf("checklist = %+v", loaded.Checklist)
	}
	if loaded.Checklist[0].State != session.ProgressStateDone || loaded.Checklist[0].ID != "t1" || loaded.Checklist[0].Text != "已完成步骤" {
		t.Fatalf("item0 = %+v", loaded.Checklist[0])
	}
	if loaded.Checklist[1].State != session.ProgressStateDoing || loaded.Checklist[2].State != session.ProgressStateTodo {
		t.Fatalf("states = %+v", loaded.Checklist)
	}

	// With an active ledger, even a short list updates the checklist.
	runTool(t, tool, map[string]any{"items": []any{
		map[string]any{"id": "t9", "content": "只剩一步", "status": "pending"},
	}})
	loaded, err = session.LoadProgress(dataDir, cwd)
	if err != nil || len(loaded.Checklist) != 1 || loaded.Checklist[0].ID != "t9" {
		t.Fatalf("active ledger should accept short todo sync: err=%v checklist=%+v", err, loaded.Checklist)
	}
}

func TestGoalToolSyncsActiveGoal(t *testing.T) {
	clearProgressEnv(t)
	dataDir := t.TempDir()
	cwd := t.TempDir()
	cfg := &config.Config{
		Provider:    "demo",
		Cwd:         cwd,
		DataDir:     dataDir,
		Mode:        config.ModeBuild,
		Approval:    config.ApprovalNever,
		Interactive: true,
	}
	guard := &Guard{Cfg: cfg, Policy: security.NewPolicy(config.ApprovalNever)}
	tool := newGoalTool(guard)
	res := runTool(t, tool, map[string]any{"action": "set", "text": "完成进度账本联动"})
	if res.isError {
		t.Fatalf("goal set failed: %s", res.content)
	}
	loaded, err := session.LoadProgress(dataDir, cwd)
	if err != nil {
		t.Fatalf("goal set should create ledger: %v", err)
	}
	if len(loaded.ActiveGoal) != 1 || loaded.ActiveGoal[0] != "完成进度账本联动" {
		t.Fatalf("ActiveGoal = %+v", loaded.ActiveGoal)
	}

	res = runTool(t, tool, map[string]any{"action": "clear"})
	if res.isError {
		t.Fatalf("goal clear failed: %s", res.content)
	}
	loaded, err = session.LoadProgress(dataDir, cwd)
	if err != nil {
		t.Fatalf("LoadProgress: %v", err)
	}
	if len(loaded.ActiveGoal) != 0 {
		t.Fatalf("clear should empty ActiveGoal, got %+v", loaded.ActiveGoal)
	}
}

func TestProgressStatelessIsolationInTools(t *testing.T) {
	clearProgressEnv(t)
	dataDir := t.TempDir()
	cwd := t.TempDir()
	cfg := &config.Config{
		Provider:    "demo",
		Cwd:         cwd,
		DataDir:     dataDir,
		Mode:        config.ModeBuild,
		Approval:    config.ApprovalNever,
		Interactive: false,
	}
	guard := &Guard{
		Cfg:    cfg,
		Policy: security.NewPolicy(config.ApprovalNever),
		Todos:  NewTodoStore(),
	}
	// Goal linkage stays disabled.
	runTool(t, newGoalTool(guard), map[string]any{"action": "set", "text": "无状态会话"})
	// Todo linkage stays disabled even with >=3 steps.
	runTool(t, newTodoWriteTool(guard), map[string]any{"items": []any{
		map[string]any{"content": "a", "status": "pending"},
		map[string]any{"content": "b", "status": "pending"},
		map[string]any{"content": "c", "status": "pending"},
	}})
	if session.ProgressExists(dataDir, cwd) {
		t.Fatal("stateless mode must not auto-create a ledger")
	}
	// Explicit progress_note writes are disabled too.
	res := runTool(t, newProgressNoteTool(cfg, guard), map[string]any{"action": "update", "goal": "禁止"})
	if !res.isError || !strings.Contains(res.content, "无状态") {
		t.Fatalf("stateless progress_note write = %+v", res)
	}
	if session.ProgressExists(dataDir, cwd) {
		t.Fatal("stateless mode must not write a ledger from progress_note")
	}
	// FORGE_PROGRESS_LEDGER=1 explicitly overrides the stateless default.
	t.Setenv(session.ProgressModeEnv, "1")
	res = runTool(t, newProgressNoteTool(cfg, guard), map[string]any{"action": "update", "goal": "显式开启"})
	if res.isError {
		t.Fatalf("explicit override should allow write: %s", res.content)
	}
	if !session.ProgressExists(dataDir, cwd) {
		t.Fatal("explicit override did not write ledger")
	}
}

func TestProgressNoteDiscoverableViaToolSearch(t *testing.T) {
	clearProgressEnv(t)
	root := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: root, DataDir: root, Mode: config.ModeBuild, Yes: true, DeferTools: true})
	guard := &Guard{Cfg: &cfg, Policy: security.NewPolicy(config.ApprovalNever), Todos: NewTodoStore()}
	reg, err := RegisterAll(&cfg, guard, nil, nil)
	if err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	if _, ok := reg.Get(ProgressNoteToolName); !ok {
		t.Fatal("progress_note not registered")
	}
	if CoreToolName(ProgressNoteToolName) {
		t.Fatal("progress_note should stay optional (discoverable via tool_search), not core")
	}
	search, ok := reg.Get("tool_search")
	if !ok {
		t.Fatal("tool_search not registered")
	}
	for _, query := range []string{"进度", "checkpoint", "待办"} {
		raw, _ := json.Marshal(map[string]any{"query": query})
		res, err := search.Execute(context.Background(), raw)
		if err != nil || res == nil || res.IsError {
			t.Fatalf("tool_search(%q): err=%v res=%+v", query, err, res)
		}
		if !strings.Contains(res.Content, ProgressNoteToolName) {
			t.Fatalf("tool_search(%q) did not match progress_note: %s", query, res.Content)
		}
	}
	revealed := false
	for _, name := range guard.RevealedTools() {
		if name == ProgressNoteToolName {
			revealed = true
		}
	}
	if !revealed {
		t.Fatalf("tool_search did not reveal progress_note: %v", guard.RevealedTools())
	}
}

func TestProgressNoteChecklistSchemaMatchesParser(t *testing.T) {
	clearProgressEnv(t)
	root := t.TempDir()
	cfg := &config.Config{
		Provider:    "demo",
		Cwd:         root,
		DataDir:     root,
		Mode:        config.ModeBuild,
		Approval:    config.ApprovalNever,
		Interactive: true,
	}
	tool := newProgressNoteTool(cfg, &Guard{Cfg: cfg, Policy: security.NewPolicy(config.ApprovalNever)})
	var schema struct {
		Properties struct {
			Checklist struct {
				Items struct {
					OneOf []json.RawMessage `json:"oneOf"`
				} `json:"items"`
			} `json:"checklist"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.Parameters(), &schema); err != nil {
		t.Fatalf("parse parameters: %v", err)
	}
	if len(schema.Properties.Checklist.Items.OneOf) != 2 {
		t.Fatalf("checklist.items must declare oneOf string|object, got %d alternatives", len(schema.Properties.Checklist.Items.OneOf))
	}
	valid := map[string]any{
		"action": "update",
		"checklist": []any{
			"纯字符串项",
			map[string]any{"id": "t2", "text": "对象项", "status": "doing"},
		},
	}
	if msg := validateToolArguments(ProgressNoteToolName, tool.Parameters(), valid); msg != "" {
		t.Fatalf("schema rejected string/object checklist that the parser supports: %s", msg)
	}
	invalid := map[string]any{"action": "update", "checklist": []any{42}}
	if msg := validateToolArguments(ProgressNoteToolName, tool.Parameters(), invalid); msg == "" {
		t.Fatal("schema should reject non-string/non-object checklist items")
	}

	guard := &Guard{Cfg: cfg, Policy: security.NewPolicy(config.ApprovalNever)}
	gt := &guardedTool{inner: newProgressNoteTool(cfg, guard), readOnly: false, guard: guard}
	raw, _ := json.Marshal(valid)
	res, err := gt.Execute(context.Background(), raw)
	if err != nil || res == nil || res.IsError {
		t.Fatalf("mixed checklist update failed: err=%v res=%+v", err, res)
	}
	loaded, err := session.LoadProgress(root, root)
	if err != nil {
		t.Fatalf("LoadProgress: %v", err)
	}
	if len(loaded.Checklist) != 2 {
		t.Fatalf("checklist = %+v", loaded.Checklist)
	}
	if loaded.Checklist[0].Text != "纯字符串项" || loaded.Checklist[0].State != session.ProgressStateTodo {
		t.Fatalf("string item = %+v", loaded.Checklist[0])
	}
	if loaded.Checklist[1].ID != "t2" || loaded.Checklist[1].State != session.ProgressStateDoing {
		t.Fatalf("object item = %+v", loaded.Checklist[1])
	}
}

func TestProgressNotePTCBridgeRegistration(t *testing.T) {
	clearProgressEnv(t)
	root := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: root, DataDir: root, Mode: config.ModeBuild, Yes: true})
	guard := &Guard{Cfg: &cfg, Policy: security.NewPolicy(config.ApprovalNever), Locks: synth.NewFileLockManager()}
	exec := newPTCExecutor(&cfg, guard)
	found := false
	for _, name := range exec.Names() {
		if name == ProgressNoteToolName {
			found = true
		}
	}
	if !found {
		t.Fatalf("progress_note missing from PTC bridge: %v", exec.Names())
	}
	if exec.ReadOnly(ProgressNoteToolName) {
		t.Fatal("progress_note mutates the ledger and must not enter tools.parallel")
	}
	res := exec.Execute(context.Background(), ProgressNoteToolName, map[string]any{"action": "update", "goal": "PTC 进度桥接"})
	if res.IsError {
		t.Fatalf("PTC progress_note update failed: %+v", res)
	}
	loaded, err := session.LoadProgress(root, root)
	if err != nil || len(loaded.ActiveGoal) != 1 || loaded.ActiveGoal[0] != "PTC 进度桥接" {
		t.Fatalf("PTC progress_note did not persist: err=%v ledger=%+v", err, loaded)
	}
	read := exec.Execute(context.Background(), ProgressNoteToolName, map[string]any{"action": "read"})
	if read.IsError || !strings.Contains(read.Content, "PTC 进度桥接") {
		t.Fatalf("PTC progress_note read: %+v", read)
	}
}
