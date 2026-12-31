package runtime

import (
	"context"
	"encoding/json"
	"os"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
)

func clearRuntimeProgressEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		session.ProgressEnvHeadless, session.ProgressEnvEval, session.ProgressEnvHarbor,
		session.ProgressUsageJSONEnv, session.ProgressEvalModeEnv, session.ProgressHarborTaskEnv,
		session.ProgressModeEnv, "FORGE_PROGRESS_MIRROR",
	} {
		t.Setenv(key, "")
	}
}

func newProgressTestEngine(t *testing.T, cfg config.Config) *Engine {
	t.Helper()
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	t.Cleanup(eng.Close)
	return eng
}

func execRegistryTool(t *testing.T, eng *Engine, name string, args map[string]any) string {
	t.Helper()
	if eng.Registry == nil {
		t.Fatal("engine registry is nil")
	}
	tool, ok := eng.Registry.Get(name)
	if !ok {
		t.Fatalf("tool %s not registered", name)
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	res, err := tool.Execute(context.Background(), raw)
	if err != nil {
		t.Fatalf("execute %s: %v", name, err)
	}
	if res == nil {
		t.Fatalf("execute %s returned nil", name)
	}
	if res.IsError {
		t.Fatalf("execute %s failed: %s", name, res.Content)
	}
	return res.Content
}

// TestProgressLedgerThreeSessionRelayAndCleanFourth is the S1-2 acceptance
// regression: three completely independent Engine instances sharing only
// dataDir+cwd relay goal/todos/findings/next action, archive atomically, and a
// fourth fresh session starts completely clean.
func TestProgressLedgerThreeSessionRelayAndCleanFourth(t *testing.T) {
	clearRuntimeProgressEnv(t)
	ctx := context.Background()
	dataDir := t.TempDir()
	cwd := t.TempDir()
	newCFG := func() config.Config {
		return config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, Yes: true})
	}
	openAIKey := "sk" + "-proj-" + strings.Repeat("A", 24)
	goalText := "完成 M8 三会话接力验收"

	// ---- Session 1: write goal, todos, findings and next action ----
	eng1 := newProgressTestEngine(t, newCFG())
	if _, ok := eng1.ProgressResumeInfo(); ok {
		t.Fatal("session 1 should not see a resume banner")
	}
	execRegistryTool(t, eng1, "todo_write", map[string]any{"items": []any{
		map[string]any{"id": "t1", "content": "调研进度账本接口", "status": "done"},
		map[string]any{"id": "t2", "content": "实现四合一联动", "status": "in_progress"},
		map[string]any{"id": "t3", "content": "补充三会话单测", "status": "pending"},
		map[string]any{"id": "t4", "content": "归档并验证干净会话", "status": "pending"},
	}})
	execRegistryTool(t, eng1, "goal", map[string]any{"action": "set", "text": goalText})
	execRegistryTool(t, eng1, "progress_note", map[string]any{
		"action":       "checkpoint",
		"summary":      "会话1完成账本初始化",
		"add_findings": []any{"敏感信息 " + openAIKey, "关键发现：账本位于 workspaces/<projectKey>/progress.md"},
		"add_blockers": []any{"下一步：会话2恢复目标与待办"},
	})
	activePath, _ := session.ProgressPaths(dataDir, cwd)
	raw, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatalf("session 1 ledger missing: %v", err)
	}
	if strings.Contains(string(raw), openAIKey) || !strings.Contains(string(raw), "[REDACTED") {
		t.Fatalf("session 1 ledger secret handling failed:\n%s", raw)
	}
	eng1.Close()

	// ---- Session 2: fresh Engine recovers state and injects resume hint ----
	eng2 := newProgressTestEngine(t, newCFG())
	info, ok := eng2.ProgressResumeInfo()
	if !ok {
		t.Fatal("session 2 did not detect active ledger")
	}
	if info.Path != activePath {
		t.Fatalf("resume path = %q, want %q", info.Path, activePath)
	}
	for _, want := range []string{goalText, "实现四合一联动", "关键发现：账本位于", "下一步：会话2恢复目标与待办"} {
		if !strings.Contains(info.Summary, want) {
			t.Fatalf("resume summary missing %q:\n%s", want, info.Summary)
		}
	}
	if strings.Contains(info.Summary, openAIKey) {
		t.Fatal("resume summary leaked a secret")
	}
	if eng2.Guard.Goal() != goalText {
		t.Fatalf("session 2 restored goal = %q, want %q", eng2.Guard.Goal(), goalText)
	}
	todos := eng2.Todos.List()
	if len(todos) != 4 || todos[0].Status != "done" || todos[1].Status != "in_progress" || todos[2].ID != "t3" {
		t.Fatalf("session 2 restored todos = %+v", todos)
	}
	if info.TodoCount != 4 || info.DoneCount != 1 {
		t.Fatalf("resume banner counts = %+v", info)
	}

	cp1 := &captureProvider{}
	eng2.Provider = cp1
	if err := eng2.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}
	if _, err := eng2.RunTurn(ctx, "继续上次任务", nil, nil, nil, nil); err != nil {
		t.Fatalf("session 2 RunTurn: %v", err)
	}
	transcript := cp1.transcript()
	for _, want := range []string{"<workspace-progress-resume>", goalText, activePath} {
		if !strings.Contains(transcript, want) {
			t.Fatalf("first-turn prompt missing %q:\n%s", want, transcript)
		}
	}
	if strings.Contains(transcript, "- [x] (t1) 调研进度账本接口") {
		t.Fatalf("resume hint must be lightweight summary only, not full ledger:\n%s", transcript)
	}
	if _, ok := eng2.ProgressResumeInfo(); ok {
		t.Fatal("banner must hide after first turn consumes the hint")
	}

	cp2 := &captureProvider{}
	eng2.Provider = cp2
	if err := eng2.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}
	if _, err := eng2.RunTurn(ctx, "第二轮普通消息", nil, nil, nil, nil); err != nil {
		t.Fatalf("session 2 second RunTurn: %v", err)
	}
	if got := strings.Count(cp2.transcript(), "<workspace-progress-resume>"); got != 1 {
		t.Fatalf("resume hint must only inject once (history keeps the original), count=%d:\n%s", got, cp2.transcript())
	}

	execRegistryTool(t, eng2, "todo_write", map[string]any{"items": []any{
		map[string]any{"id": "t1", "content": "调研进度账本接口", "status": "done"},
		map[string]any{"id": "t2", "content": "实现四合一联动", "status": "done"},
		map[string]any{"id": "t3", "content": "补充三会话单测", "status": "in_progress"},
		map[string]any{"id": "t4", "content": "归档并验证干净会话", "status": "pending"},
	}})
	execRegistryTool(t, eng2, "progress_note", map[string]any{
		"action":       "checkpoint",
		"summary":      "会话2推进联动",
		"add_findings": []any{"会话2新发现：todo 同步保留未完成项"},
		"add_blockers": []any{"下一步：会话3完成并归档"},
	})
	eng2.Close()

	// ---- Session 3: fresh Engine sees session 2 progress, completes + archives ----
	eng3 := newProgressTestEngine(t, newCFG())
	info3, ok := eng3.ProgressResumeInfo()
	if !ok {
		t.Fatal("session 3 did not detect active ledger")
	}
	for _, want := range []string{goalText, "会话2新发现", "下一步：会话3完成并归档"} {
		if !strings.Contains(info3.Summary, want) {
			t.Fatalf("session 3 summary missing %q:\n%s", want, info3.Summary)
		}
	}
	if eng3.Guard.Goal() != goalText {
		t.Fatalf("session 3 restored goal = %q", eng3.Guard.Goal())
	}
	todos3 := eng3.Todos.List()
	if len(todos3) != 4 || todos3[1].Status != "done" || todos3[2].Status != "in_progress" {
		t.Fatalf("session 3 restored todos = %+v", todos3)
	}

	out, quit := ExecuteSlash(ctx, eng3, "/progress done", nil)
	if quit {
		t.Fatal("/progress done should not quit")
	}
	if !strings.Contains(out, "归档") {
		t.Fatalf("/progress done output = %q", out)
	}
	if session.ProgressExists(dataDir, cwd) {
		t.Fatal("active ledger still exists after /progress done")
	}
	entries, err := os.ReadDir(session.ProgressArchiveDir(dataDir, cwd))
	if err != nil || len(entries) != 1 {
		t.Fatalf("archive entries = %v err=%v", entries, err)
	}
	archiveRaw, err := os.ReadFile(session.ProgressArchiveDir(dataDir, cwd) + string(os.PathSeparator) + entries[0].Name())
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	archiveText := string(archiveRaw)
	for _, want := range []string{goalText, "Status: archived", "会话2新发现", "用户确认任务完成"} {
		if !strings.Contains(archiveText, want) {
			t.Fatalf("archive missing %q:\n%s", want, archiveText)
		}
	}
	eng3.Close()

	// ---- Session 4: fresh Engine is clean after archive ----
	eng4 := newProgressTestEngine(t, newCFG())
	if info4, ok := eng4.ProgressResumeInfo(); ok {
		t.Fatalf("session 4 should be clean, got %+v", info4)
	}
	if eng4.Guard.Goal() != "" {
		t.Fatalf("session 4 restored stale goal %q", eng4.Guard.Goal())
	}
	if len(eng4.Todos.List()) != 0 {
		t.Fatalf("session 4 restored stale todos %+v", eng4.Todos.List())
	}
	cp4 := &captureProvider{}
	eng4.Provider = cp4
	if err := eng4.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}
	if _, err := eng4.RunTurn(ctx, "全新任务", nil, nil, nil, nil); err != nil {
		t.Fatalf("session 4 RunTurn: %v", err)
	}
	if strings.Contains(cp4.transcript(), "<workspace-progress-resume>") {
		t.Fatalf("session 4 must not inject a resume hint:\n%s", cp4.transcript())
	}
	eng4.Close()
}

func TestProgressResumeBannerActionsAndCompactionCheckpoint(t *testing.T) {
	clearRuntimeProgressEnv(t)
	dataDir := t.TempDir()
	cwd := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, Yes: true})
	if !cfg.Interactive {
		t.Fatal("config.Load default should be interactive when not print/eval")
	}
	if _, err := session.UpdateProgress(dataDir, cwd, session.ProgressPatch{
		ActiveGoal: strPtr("验证 TUI 横幅动作"),
		Checklist:  []session.ProgressChecklistItem{{State: session.ProgressStateTodo, ID: "t1", Text: "继续步骤"}},
		Blockers:   []string{"下一步：选择继续/归档/忽略"},
		Session:    "seed",
		Trail:      "seed ledger",
		Findings:   []string{"seed finding"},
	}, session.ProgressOptions{}); err != nil {
		t.Fatalf("seed ledger: %v", err)
	}

	// Ignore: hides banner, suppresses hint, keeps the file.
	engIgnore := newProgressTestEngine(t, cfg)
	if _, ok := engIgnore.ProgressResumeInfo(); !ok {
		t.Fatal("banner should be visible")
	}
	engIgnore.IgnoreProgressResume()
	if _, ok := engIgnore.ProgressResumeInfo(); ok {
		t.Fatal("ignore should hide banner")
	}
	if engIgnore.Guard.Goal() != "" || len(engIgnore.Todos.List()) != 0 {
		t.Fatalf("ignore should clear restored state: goal=%q todos=%+v", engIgnore.Guard.Goal(), engIgnore.Todos.List())
	}
	if !session.ProgressExists(dataDir, cwd) {
		t.Fatal("ignore must keep the ledger file")
	}
	if hint := engIgnore.takeProgressResumeHint(); hint != "" {
		t.Fatalf("ignore must suppress hint, got %q", hint)
	}
	engIgnore.Close()

	// Continue: hides banner but arms the one-time hint.
	engAccept := newProgressTestEngine(t, cfg)
	if summary := engAccept.AcceptProgressResume(); !strings.Contains(summary, "验证 TUI 横幅动作") {
		t.Fatalf("accept summary = %q", summary)
	}
	if _, ok := engAccept.ProgressResumeInfo(); ok {
		t.Fatal("accept should hide banner")
	}
	if hint := engAccept.takeProgressResumeHint(); !strings.Contains(hint, "<workspace-progress-resume>") || !strings.Contains(hint, "验证 TUI 横幅动作") {
		t.Fatalf("accept hint = %q", hint)
	}
	if hint := engAccept.takeProgressResumeHint(); hint != "" {
		t.Fatalf("hint must be one-shot, got %q", hint)
	}
	engAccept.Close()

	// /resume sessions must not inject a resume hint.
	savedTree := session.NewTree(cwd)
	savedTree.Append("user", "prior session", "", 0)
	if err := savedTree.Save(dataDir); err != nil {
		t.Fatalf("save prior session: %v", err)
	}
	resumeCfg := cfg
	resumeCfg.ResumeSession = savedTree.ID
	engResume := newProgressTestEngine(t, resumeCfg)
	if _, ok := engResume.ProgressResumeInfo(); ok {
		t.Fatal("resumed session must not show the fresh-session banner")
	}
	engResume.Close()

	// Compact deposits modified files / decisions / verified results / steps.
	compactCfg := config.Load(config.Overrides{
		Provider: "openai", BaseURL: "http://127.0.0.1:1/v1", APIKey: "k", Model: "gpt-4o-mini",
		Cwd: cwd, DataDir: dataDir, Yes: true,
	})
	engCompact := newProgressTestEngine(t, compactCfg)
	for i := 0; i < 8; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		engCompact.Tree.Append(role, strings.Repeat("上下文内容 ", 400), "", 0)
	}
	engCompact.Tree.Append("assistant", "## 架构决策\n- 采用统一账本\n\n## 已验证测试结果\n- go test ./internal/runtime 通过", "", 0)
	engCompact.Provider = &scriptedCompactionProvider{summary: "## 当前目标\n- 继续推进\n\n## 已修改文件与关键符号\n- internal/tools/progress.go — progress_note\n\n## 架构决策\n- 采用统一进度账本\n\n## 已验证测试结果\n- go test ./internal/runtime 通过\n\n## 未完成 TODO 与阻塞项\n- 补充 TUI 冒烟测试"}
	if err := engCompact.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}
	if _, _, _, err := engCompact.Compact(context.Background(), "进度账本"); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	loaded, err := session.LoadProgress(dataDir, cwd)
	if err != nil {
		t.Fatalf("LoadProgress after compact: %v", err)
	}
	if !anyProgressLineContains(loaded.Findings, "已改文件") || !anyProgressLineContains(loaded.Findings, "采用统一进度账本") || !anyProgressLineContains(loaded.Findings, "go test ./internal/runtime 通过") {
		t.Fatalf("compact findings = %+v", loaded.Findings)
	}
	if !anyProgressLineContains(loaded.Blockers, "补充 TUI 冒烟测试") {
		t.Fatalf("compact blockers = %+v", loaded.Blockers)
	}
	if len(loaded.Trail) == 0 || !strings.Contains(loaded.Trail[len(loaded.Trail)-1].Text, "compact") {
		t.Fatalf("compact trail = %+v", loaded.Trail)
	}
	engCompact.Close()
}

func TestProgressStatelessEngineIsolation(t *testing.T) {
	clearRuntimeProgressEnv(t)
	dataDir := t.TempDir()
	cwd := t.TempDir()
	// Seed a ledger as if from a previous interactive session.
	if _, err := session.UpdateProgress(dataDir, cwd, session.ProgressPatch{
		ActiveGoal: strPtr("不应污染无状态任务"),
		Checklist:  []session.ProgressChecklistItem{{State: session.ProgressStateTodo, ID: "t1", Text: "不要注入"}},
		Trail:      "seed",
		Session:    "seed",
	}, session.ProgressOptions{}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	printCfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, Yes: true, PrintMode: true})
	if printCfg.Interactive {
		t.Fatal("print mode must not be interactive")
	}
	eng := newProgressTestEngine(t, printCfg)
	defer eng.Close()
	if _, ok := eng.ProgressResumeInfo(); ok {
		t.Fatal("headless/print session must not offer resume banner")
	}
	if eng.Guard.Goal() != "" || len(eng.Todos.List()) != 0 {
		t.Fatalf("headless session must not restore state: goal=%q todos=%+v", eng.Guard.Goal(), eng.Todos.List())
	}
	// Auto linkages stay disabled.
	execRegistryTool(t, eng, "todo_write", map[string]any{"items": []any{
		map[string]any{"content": "a", "status": "pending"},
		map[string]any{"content": "b", "status": "pending"},
		map[string]any{"content": "c", "status": "pending"},
	}})
	execRegistryTool(t, eng, "goal", map[string]any{"action": "set", "text": "新目标"})
	loaded, err := session.LoadProgress(dataDir, cwd)
	if err != nil {
		t.Fatalf("LoadProgress: %v", err)
	}
	if len(loaded.ActiveGoal) != 1 || loaded.ActiveGoal[0] != "不应污染无状态任务" {
		t.Fatalf("headless auto-sync overwrote ledger goal: %+v", loaded.ActiveGoal)
	}
	if len(loaded.Checklist) != 1 || loaded.Checklist[0].Text != "不要注入" {
		t.Fatalf("headless todo_write overwrote ledger checklist: %+v", loaded.Checklist)
	}
	cp := &captureProvider{}
	eng.Provider = cp
	if err := eng.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}
	if _, err := eng.RunTurn(context.Background(), "无状态任务", nil, nil, nil, nil); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if strings.Contains(cp.transcript(), "<workspace-progress-resume>") {
		t.Fatalf("headless RunTurn injected resume hint:\n%s", cp.transcript())
	}
	// Explicit override enables the ledger even in non-interactive runs.
	t.Setenv(session.ProgressModeEnv, "1")
	engOverride := newProgressTestEngine(t, printCfg)
	defer engOverride.Close()
	if _, ok := engOverride.ProgressResumeInfo(); !ok {
		t.Fatal("FORGE_PROGRESS_LEDGER=1 should explicitly enable resume detection")
	}
}

func strPtr(s string) *string { return &s }

func anyProgressLineContains(lines []string, substr string) bool {
	for _, line := range lines {
		if strings.Contains(line, substr) {
			return true
		}
	}
	return false
}

func TestProgressCheckpointFromHandoff(t *testing.T) {
	clearRuntimeProgressEnv(t)
	dataDir := t.TempDir()
	cwd := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, Yes: true})
	eng := newProgressTestEngine(t, cfg)
	eng.Tree.Append("user", "旧问题", "", 0)
	eng.Tree.Append("assistant", "旧回答", "", 0)
	summary := `<turn-checkpoint-handoff>
回合检查点交接摘要（handoff 1/2）

## 原始目标
- 完成能力迁移

## 已修改文件清单
- ` + "`internal/tools/progress.go`" + `

## 已确认事实
- ` + "`edit_file`" + ` internal/tools/progress.go 成功：done

## 剩余步骤
- [pending] 补充交接单测
</turn-checkpoint-handoff>`
	cont, err := eng.applyTurnHandoff(context.Background(), summary, 1)
	if err != nil {
		t.Fatalf("applyTurnHandoff: %v", err)
	}
	if !strings.Contains(cont, "<turn-handoff-continuation>") {
		t.Fatalf("continuation prompt = %q", cont)
	}
	loaded, err := session.LoadProgress(dataDir, cwd)
	if err != nil {
		t.Fatalf("LoadProgress after handoff: %v", err)
	}
	if len(loaded.ActiveGoal) != 1 || loaded.ActiveGoal[0] != "完成能力迁移" {
		t.Fatalf("handoff ActiveGoal = %+v", loaded.ActiveGoal)
	}
	if !anyProgressLineContains(loaded.Findings, "已改文件") || !anyProgressLineContains(loaded.Findings, "internal/tools/progress.go") {
		t.Fatalf("handoff findings = %+v", loaded.Findings)
	}
	if !anyProgressLineContains(loaded.Findings, "edit_file") {
		t.Fatalf("handoff facts missing: %+v", loaded.Findings)
	}
	if !anyProgressLineContains(loaded.Blockers, "补充交接单测") {
		t.Fatalf("handoff blockers = %+v", loaded.Blockers)
	}
	if len(loaded.Trail) == 0 || !strings.Contains(loaded.Trail[len(loaded.Trail)-1].Text, "handoff #1") {
		t.Fatalf("handoff trail = %+v", loaded.Trail)
	}
}

func TestRunOncePipedOneShotIsStateless(t *testing.T) {
	clearRuntimeProgressEnv(t)
	dataDir := t.TempDir()
	cwd := t.TempDir()
	if _, err := session.UpdateProgress(dataDir, cwd, session.ProgressPatch{
		ActiveGoal: strPtr("管道单次任务不应恢复"),
		Checklist: []session.ProgressChecklistItem{{
			State: session.ProgressStateTodo, ID: "t1", Text: "不应恢复到一次性会话",
		}},
		Trail:   "seed",
		Session: "seed",
	}, session.ProgressOptions{}); err != nil {
		t.Fatalf("seed ledger: %v", err)
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, Yes: true})
	if !cfg.Interactive {
		t.Fatal("precondition: config.Load default should be interactive")
	}
	if code := RunOnce(context.Background(), cfg, "piped one-shot prompt", nil); code != 0 {
		t.Fatalf("RunOnce returned %d", code)
	}
	tree, err := session.LatestSession(dataDir, cwd)
	if err != nil {
		t.Fatalf("LatestSession: %v", err)
	}
	if st, ok := tree.GetState(); ok && len(st.Todos) > 0 {
		t.Fatalf("piped one-shot RunOnce restored progress ledger todos (stateless isolation missing): %+v", st.Todos)
	}
}

func TestProgressEditSlashLaunchesEditorAndFallsBackToPathHint(t *testing.T) {
	clearRuntimeProgressEnv(t)
	dataDir := t.TempDir()
	cwd := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, Yes: true})
	eng := newProgressTestEngine(t, cfg)

	// Without a surface launcher (Tern/TUI own the raw terminal), /progress
	// edit creates the ledger and returns an explicit manual-open path hint.
	out, _ := ExecuteSlash(context.Background(), eng, "/progress edit", nil)
	path, _ := session.ProgressPaths(dataDir, cwd)
	if !strings.Contains(out, path) || !strings.Contains(out, "手动编辑") {
		t.Fatalf("/progress edit fallback = %q", out)
	}
	if !session.ProgressExists(dataDir, cwd) {
		t.Fatal("/progress edit should ensure the active ledger exists")
	}

	// With the line-mode launcher installed, /progress edit invokes the editor.
	var gotPath string
	eng.SetProgressEditLauncher(func(_ context.Context, p string) (bool, error) {
		gotPath = p
		f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return true, err
		}
		defer f.Close()
		_, err = f.WriteString("- 编辑器补充的发现\n")
		return true, err
	})
	out, _ = ExecuteSlash(context.Background(), eng, "/progress edit", nil)
	if gotPath != path || !strings.Contains(out, "已通过") {
		t.Fatalf("/progress edit launcher path=%q out=%q", gotPath, out)
	}
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), "编辑器补充的发现") {
		t.Fatalf("editor modification not present: err=%v content=%s", err, raw)
	}

	// $VISUAL/$EDITOR resolution: VISUAL wins, no editor declines, configured
	// editor launches.
	prevInteractive := progressEditorInteractive
	progressEditorInteractive = func() bool { return true }
	t.Cleanup(func() { progressEditorInteractive = prevInteractive })
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "")
	if resolveProgressEditor() != "" {
		t.Fatal("no VISUAL/EDITOR should resolve to empty")
	}
	if launched, lerr := launchProgressEditor(context.Background(), path); launched || lerr != nil {
		t.Fatalf("missing editor should decline without error: launched=%v err=%v", launched, lerr)
	}
	t.Setenv("EDITOR", "editor-fallback")
	t.Setenv("VISUAL", "editor-preferred")
	if got := resolveProgressEditor(); got != "editor-preferred" {
		t.Fatalf("resolveProgressEditor = %q, want VISUAL precedence", got)
	}
	editorCmd := "true"
	if goruntime.GOOS == "windows" {
		editorCmd = "cmd /c exit 0"
	}
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", editorCmd)
	launched, lerr := launchProgressEditor(context.Background(), path)
	if lerr != nil || !launched {
		t.Fatalf("configured $EDITOR should launch: launched=%v err=%v", launched, lerr)
	}
}

func TestProgressResumeAutoRevealsProgressNoteInNativeModeOnly(t *testing.T) {
	clearRuntimeProgressEnv(t)
	seedLedger := func(t *testing.T, dataDir, cwd string) {
		t.Helper()
		goal := "续接测试目标"
		_, err := session.UpdateProgress(dataDir, cwd, session.ProgressPatch{
			ActiveGoal: &goal,
			Status:     session.ProgressStatusActive,
			Trail:      "上次会话写入进度",
		}, session.ProgressOptions{})
		if err != nil {
			t.Fatalf("seed ledger: %v", err)
		}
	}
	hasRevealed := func(list []string, target string) bool {
		for _, name := range list {
			if name == target {
				return true
			}
		}
		return false
	}

	t.Run("native mode reveals progress_note", func(t *testing.T) {
		dataDir, cwd := t.TempDir(), t.TempDir()
		seedLedger(t, dataDir, cwd)
		cfg := config.Load(config.Overrides{
			Provider:       "demo",
			Cwd:            cwd,
			DataDir:        dataDir,
			Yes:            true,
			DeferTools:     true,
			ToolSearchMode: config.ToolSearchModeNative,
		})
		eng := newProgressTestEngine(t, cfg)
		hint := eng.takeProgressResumeHint()
		if !strings.Contains(hint, "<workspace-progress-resume>") {
			t.Fatalf("expected resume hint, got %q", hint)
		}
		if !hasRevealed(eng.Guard.RevealedTools(), "progress_note") {
			t.Fatalf("expected progress_note revealed in native mode, got %v", eng.Guard.RevealedTools())
		}
	})

	t.Run("ignored banner does not reveal progress_note", func(t *testing.T) {
		dataDir, cwd := t.TempDir(), t.TempDir()
		seedLedger(t, dataDir, cwd)
		cfg := config.Load(config.Overrides{
			Provider:       "demo",
			Cwd:            cwd,
			DataDir:        dataDir,
			Yes:            true,
			DeferTools:     true,
			ToolSearchMode: config.ToolSearchModeNative,
		})
		eng := newProgressTestEngine(t, cfg)
		eng.IgnoreProgressResume()
		hint := eng.takeProgressResumeHint()
		if hint != "" {
			t.Fatalf("expected empty hint after ignore, got %q", hint)
		}
		if hasRevealed(eng.Guard.RevealedTools(), "progress_note") {
			t.Fatalf("expected progress_note not revealed after ignore, got %v", eng.Guard.RevealedTools())
		}
	})

	t.Run("proxy mode does not reveal progress_note", func(t *testing.T) {
		dataDir, cwd := t.TempDir(), t.TempDir()
		seedLedger(t, dataDir, cwd)
		cfg := config.Load(config.Overrides{
			Provider:       "demo",
			Cwd:            cwd,
			DataDir:        dataDir,
			Yes:            true,
			DeferTools:     true,
			ToolSearchMode: config.ToolSearchModeProxy,
		})
		eng := newProgressTestEngine(t, cfg)
		hint := eng.takeProgressResumeHint()
		if !strings.Contains(hint, "<workspace-progress-resume>") {
			t.Fatalf("expected resume hint in proxy mode, got %q", hint)
		}
		if hasRevealed(eng.Guard.RevealedTools(), "progress_note") {
			t.Fatalf("expected progress_note NOT revealed in proxy mode, got %v", eng.Guard.RevealedTools())
		}
	})
}

func TestProgressTurnEndAutoCheckpointsTouchedFiles(t *testing.T) {
	clearRuntimeProgressEnv(t)
	dataDir, cwd := t.TempDir(), t.TempDir()
	goal := "跟踪改动文件"
	if _, err := session.UpdateProgress(dataDir, cwd, session.ProgressPatch{
		ActiveGoal: &goal,
		Status:     session.ProgressStatusActive,
	}, session.ProgressOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, Yes: true})
	eng := newProgressTestEngine(t, cfg)
	eng.checkpointProgressFromTurnFiles([]string{"internal/a.go", "internal/b.go"})
	ledger, err := session.LoadProgress(dataDir, cwd)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(ledger.Findings, "\n")
	if !strings.Contains(joined, "internal/a.go") || !strings.Contains(joined, "internal/b.go") {
		t.Fatalf("expected touched files in ledger findings, got %+v", ledger.Findings)
	}
	// Duplicate call should not append a second identical entry.
	trailCount := len(ledger.Trail)
	eng.checkpointProgressFromTurnFiles([]string{"internal/a.go", "internal/b.go"})
	ledger2, _ := session.LoadProgress(dataDir, cwd)
	if len(ledger2.Trail) != trailCount {
		t.Fatalf("duplicate turn files should not add redundant trail entry: %d -> %d", trailCount, len(ledger2.Trail))
	}
}
