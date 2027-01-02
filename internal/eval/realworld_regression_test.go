package eval

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestRealworldRegressionSuite(t *testing.T) {
	cases := RealworldRegressionSuite()
	if len(cases) < 3 || len(cases) > 4 {
		t.Fatalf("expected 3-4 offline regressions, got %d", len(cases))
	}
	docs := readSelfBootstrapDoc(t)
	seen := map[string]bool{}
	for _, tc := range cases {
		if tc.ID == "" || !strings.HasPrefix(tc.ID, "regression-") {
			t.Fatalf("invalid regression ID %q", tc.ID)
		}
		if seen[tc.ID] {
			t.Fatalf("duplicate regression ID %q", tc.ID)
		}
		seen[tc.ID] = true
		if tc.Title == "" || tc.Run == nil {
			t.Fatalf("incomplete regression %+v", tc)
		}
		if !strings.Contains(docs, tc.ID) {
			t.Fatalf("%s is not documented in docs/self-bootstrap.md", tc.ID)
		}
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.ID, func(t *testing.T) {
			if tc.OnlyOS != "" && goruntime.GOOS != tc.OnlyOS {
				t.Skipf("%s only runs on %s", tc.ID, tc.OnlyOS)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if err := tc.Run(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestRealworldRegressionSuiteP25Guards distills the Phase 2 offline guards
// into deterministic regressions. The name keeps it inside the default L0 gate
// selection (`-run 'TestRealworldRegressionSuite|...'`) without altering the
// documented four-case self-bootstrap suite above.
func TestRealworldRegressionSuiteP25Guards(t *testing.T) {
	t.Run("p2-5-intra-turn-observation-masking", testP25ObservationMasking)
	t.Run("p2-5-mid-turn-zero-edit-checkpoint", testP25ZeroEditCheckpoint)
	t.Run("p2-5-task-output-long-wait", testP25TaskOutputLongWait)
	t.Run("p2-5-live-observation-not-duplicate-blocked", testP25LiveObservationDuplicateGuard)
	t.Run("p2-5-tool-arg-self-heal", testP25ToolArgSelfHeal)
	t.Run("p2-5-independent-verifier-rework", testP25VerifierRework)
	t.Run("p2-5-openai-cache-reasoning-accounting", testP25OpenAICacheReasoning)
}

func readSelfBootstrapDoc(t *testing.T) string {
	t.Helper()
	path := filepath.Join("..", "..", "docs", "self-bootstrap.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v (regressions must stay documented)", path, err)
	}
	return string(raw)
}

type p25ScriptRound struct {
	calls   []synth.FunctionCall
	content string
}

// p25ScriptProvider is the eval-side scripted provider: main and clean-context
// verifier rounds are scripted independently and keyed by the verifier system
// prompt, mirroring the runtime verifier tests without touching the network.
type p25ScriptProvider struct {
	mu            sync.Mutex
	main          []p25ScriptRound
	mainStep      int
	verifier      []p25ScriptRound
	verifierStep  int
	mainReqs      [][]synth.ChatMessage
	verifierReqs  [][]synth.ChatMessage
	verifierTools [][]string
}

func p25IsVerifierMessages(msgs []synth.ChatMessage) bool {
	return len(msgs) > 0 && msgs[0].Role == "system" &&
		strings.Contains(msgs[0].Content, "clean-context verifier")
}

func p25CloneMessages(msgs []synth.ChatMessage) []synth.ChatMessage {
	return append([]synth.ChatMessage(nil), msgs...)
}

func (p *p25ScriptProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "done"}, nil
}

func (p *p25ScriptProvider) Stream(_ context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	p.mu.Lock()
	var round p25ScriptRound
	if p25IsVerifierMessages(req.Messages) {
		p.verifierReqs = append(p.verifierReqs, p25CloneMessages(req.Messages))
		if p.verifierStep < len(p.verifier) {
			round = p.verifier[p.verifierStep]
		}
	} else {
		p.mainReqs = append(p.mainReqs, p25CloneMessages(req.Messages))
		if p.mainStep < len(p.main) {
			round = p.main[p.mainStep]
		}
	}
	p.mu.Unlock()
	content := "working"
	if len(round.calls) == 0 && round.content != "" {
		content = round.content
	}
	ch := make(chan synth.Chunk, 2)
	ch <- synth.Chunk{Content: content}
	ch <- synth.Chunk{Done: true}
	close(ch)
	return ch, nil
}

func (p *p25ScriptProvider) CallTools(_ context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p25IsVerifierMessages(req.Messages) {
		names := make([]string, 0, len(req.Tools))
		for _, def := range req.Tools {
			names = append(names, def.Function.Name)
		}
		p.verifierTools = append(p.verifierTools, names)
		if p.verifierStep >= len(p.verifier) {
			return &synth.ToolCallResponse{Content: "VERDICT: PASS\nREASON: scripted default"}, nil
		}
		round := p.verifier[p.verifierStep]
		p.verifierStep++
		if len(round.calls) > 0 {
			return &synth.ToolCallResponse{ToolCalls: round.calls}, nil
		}
		return &synth.ToolCallResponse{Content: round.content}, nil
	}
	if p.mainStep >= len(p.main) {
		return &synth.ToolCallResponse{Content: "done"}, nil
	}
	round := p.main[p.mainStep]
	p.mainStep++
	if len(round.calls) > 0 {
		return &synth.ToolCallResponse{ToolCalls: round.calls}, nil
	}
	return &synth.ToolCallResponse{Content: round.content}, nil
}

func (p *p25ScriptProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "p2-5-scripted", Provider: "mock"}
}

func (p *p25ScriptProvider) mainRequests() [][]synth.ChatMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([][]synth.ChatMessage, len(p.mainReqs))
	for i, req := range p.mainReqs {
		out[i] = p25CloneMessages(req)
	}
	return out
}

func (p *p25ScriptProvider) verifierRequests() [][]synth.ChatMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([][]synth.ChatMessage, len(p.verifierReqs))
	for i, req := range p.verifierReqs {
		out[i] = p25CloneMessages(req)
	}
	return out
}

func p25ReadCall(id, path string) synth.FunctionCall {
	args, _ := json.Marshal(map[string]string{"path": path})
	return synth.FunctionCall{ID: id, Name: "read_file", Arguments: string(args)}
}

func p25WriteCall(id, path, content string) synth.FunctionCall {
	args, _ := json.Marshal(map[string]string{"path": path, "content": content})
	return synth.FunctionCall{ID: id, Name: "write_file", Arguments: string(args)}
}

// newP25Engine boots the real runtime engine with a demo config and replaces
// its provider with the scripted one so every guard runs fully offline.
func newP25Engine(t *testing.T, provider synth.Provider, configure func(*config.Config)) (*runtime.Engine, string, string) {
	t.Helper()
	for _, kv := range [][2]string{
		{"FORGE_VERIFY", ""},
		{"FORGE_AUTO_VERIFY", ""},
		{"FORGE_GOAL_CONTINUATIONS", ""},
	} {
		t.Setenv(kv[0], kv[1])
	}
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{
		Provider: "demo",
		Cwd:      cwd,
		DataDir:  dataDir,
		Mode:     config.ModeBuild,
		Yes:      true,
		MaxTurns: 128,
	})
	cfg.AutoMemory = false
	cfg.AutoVerify = config.VerifyOff
	if configure != nil {
		configure(&cfg)
	}
	eng, err := runtime.NewEngine(context.Background(), cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	t.Cleanup(eng.Close)
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}
	return eng, cwd, dataDir
}

func p25ToolMessages(msgs []synth.ChatMessage) []string {
	var out []string
	for _, m := range msgs {
		if m.Role == "tool" {
			out = append(out, m.Content)
		}
	}
	return out
}

func p25HasSystemTag(msgs []synth.ChatMessage, tag string) int {
	n := 0
	for _, m := range msgs {
		if m.Role == "system" && strings.Contains(m.Content, tag) {
			n++
		}
	}
	return n
}

func testP25ObservationMasking(t *testing.T) {
	t.Setenv("FORGE_OBS_MASK", "1")
	t.Setenv("FORGE_OBS_KEEP_RECENT", "5")
	t.Setenv("FORGE_OBS_MASK_BATCH", "8")
	t.Setenv("FORGE_OBS_FOLD_CHARS", "1500")

	const rounds = 12
	script := make([]p25ScriptRound, 0, rounds+1)
	for i := 1; i <= rounds; i++ {
		script = append(script, p25ScriptRound{
			calls: []synth.FunctionCall{p25ReadCall(fmt.Sprintf("obs-%02d", i), fmt.Sprintf("file-%02d.txt", i))},
		})
	}
	script = append(script, p25ScriptRound{content: "done"})
	provider := &p25ScriptProvider{main: script}
	eng, cwd, _ := newP25Engine(t, provider, nil)
	for i := 1; i <= rounds; i++ {
		body := fmt.Sprintf("file-%02d marker unique-round-%02d\n", i, i) +
			strings.Repeat(fmt.Sprintf("padding line %02d abcdefghijklmnopqrstuvwxyz0123456789\n", i), 80)
		if err := os.WriteFile(filepath.Join(cwd, fmt.Sprintf("file-%02d.txt", i)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := eng.RunTurn(context.Background(), "read all files", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if out.Truncated {
		t.Fatalf("turn unexpectedly truncated: %s", out.Reason)
	}

	reqs := provider.mainRequests()
	if len(reqs) < rounds+1 {
		t.Fatalf("main requests = %d, want at least %d", len(reqs), rounds+1)
	}
	first, last := reqs[0], reqs[len(reqs)-1]
	if len(first) == 0 || first[0].Role != "system" {
		t.Fatalf("first request missing system prefix: %+v", first)
	}
	if len(last) == 0 || last[0].Role != "system" || last[0].Content != first[0].Content {
		t.Fatal("observation masking changed the static system prompt prefix bytes")
	}
	// Before the masking watermark (8-round batch) the same conversation still
	// carries the full early output, proving masking is a request-time fold.
	if len(reqs) < 5 {
		t.Fatalf("expected a request after 4 tool rounds, got %d requests", len(reqs))
	}
	fourthTools := p25ToolMessages(reqs[4])
	if len(fourthTools) != 4 {
		t.Fatalf("request after 4 rounds has %d tool messages, want 4", len(fourthTools))
	}
	if strings.Contains(fourthTools[0], "[obs-masked]") || !strings.Contains(fourthTools[0], "unique-round-01") {
		t.Fatalf("round 1 output masked before the batch watermark: %q", fourthTools[0])
	}

	finalTools := p25ToolMessages(last)
	if len(finalTools) != rounds {
		t.Fatalf("final projected tool messages = %d, want %d (folding must not drop messages)", len(finalTools), rounds)
	}
	for i := 0; i < 3; i++ {
		got := finalTools[i]
		for _, want := range []string{"[obs-masked]", "tool=read_file", "output_id=", "read_tool_output"} {
			if !strings.Contains(got, want) {
				t.Fatalf("round %d was not folded with %q: %q", i+1, want, got)
			}
		}
		if strings.Contains(got, fmt.Sprintf("unique-round-%02d", i+1)) {
			t.Fatalf("round %d folded summary still carries the full raw output: %q", i+1, got)
		}
	}
	for i := 3; i < rounds; i++ {
		got := finalTools[i]
		if strings.Contains(got, "[obs-masked]") {
			t.Fatalf("round %d inside keep-recent window was masked: %q", i+1, got)
		}
		if !strings.Contains(got, fmt.Sprintf("unique-round-%02d", i+1)) {
			t.Fatalf("round %d lost its raw observation content", i+1)
		}
	}
	for i := rounds - 5; i < rounds; i++ {
		if len([]rune(finalTools[i])) <= 1500 {
			t.Fatalf("recent round %d is shorter than fold threshold (%d runes)", i+1, len([]rune(finalTools[i])))
		}
	}
}

func testP25ZeroEditCheckpoint(t *testing.T) {
	script := make([]p25ScriptRound, 0, 10)
	for i := 1; i <= 7; i++ {
		script = append(script, p25ScriptRound{
			calls: []synth.FunctionCall{p25ReadCall(fmt.Sprintf("cp-%d", i), fmt.Sprintf("probe-%d.txt", i))},
		})
	}
	script = append(script, p25ScriptRound{
		calls: []synth.FunctionCall{p25WriteCall("fix-1", "fix.txt", "patched\n")},
	})
	script = append(script, p25ScriptRound{content: "done"})
	provider := &p25ScriptProvider{main: script}
	eng, cwd, _ := newP25Engine(t, provider, nil)
	for i := 1; i <= 7; i++ {
		if err := os.WriteFile(filepath.Join(cwd, fmt.Sprintf("probe-%d.txt", i)), []byte("probe\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := eng.RunTurn(context.Background(), "explore then fix", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if out.Truncated {
		t.Fatalf("turn unexpectedly truncated: %s", out.Reason)
	}
	reqs := provider.mainRequests()
	if len(reqs) < 9 {
		t.Fatalf("main requests = %d, want at least 9", len(reqs))
	}
	checkpointTotal := 0
	for i, req := range reqs {
		got := p25HasSystemTag(req, "<edit-checkpoint>")
		if i == 6 {
			if got != 1 {
				t.Fatalf("request %d edit-checkpoint tags = %d, want 1 after 6 read-only rounds", i+1, got)
			}
			last := req[len(req)-1]
			if last.Role != "system" || !strings.Contains(last.Content, "<edit-checkpoint>") {
				t.Fatalf("edit-checkpoint must be appended as a trailing system message, got %+v", last)
			}
			if !strings.Contains(last.Content, "no file edits yet") {
				t.Fatalf("edit-checkpoint text missing zero-edit wording: %q", last.Content)
			}
		} else if got != 0 {
			t.Fatalf("request %d edit-checkpoint tags = %d, want 0", i+1, got)
		}
		if got := p25HasSystemTag(req, "<verify-before-finish>"); i == 8 && got != 1 {
			t.Fatalf("request %d verify-before-finish tags = %d, want 1 after the first edit", i+1, got)
		}
		checkpointTotal += got
	}
	if checkpointTotal != 1 {
		t.Fatalf("edit-checkpoint fired %d times, want once per turn", checkpointTotal)
	}
	raw, err := os.ReadFile(filepath.Join(cwd, "fix.txt"))
	if err != nil {
		t.Fatalf("checkpoint reminder did not lead to the edit landing: %v", err)
	}
	if strings.TrimSpace(string(raw)) != "patched" {
		t.Fatalf("fix.txt = %q, want patched", string(raw))
	}
}

func newP25ToolHarness(t *testing.T) (*config.Config, *tools.Guard, *synth.ToolRegistry) {
	t.Helper()
	t.Setenv("FORGE_DUP_GUARD", "readonly")
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{
		Provider: "demo",
		Cwd:      cwd,
		DataDir:  dataDir,
		Mode:     config.ModeBuild,
		Yes:      true,
	})
	guard := &tools.Guard{
		Cfg:     &cfg,
		Policy:  security.NewPolicy(cfg.Approval),
		Locks:   synth.NewFileLockManager(),
		Tasks:   tools.NewTaskManager(),
		Outputs: tools.NewOutputStore(dataDir),
		Files:   tools.NewFileReadTracker(),
	}
	guard.ResetLastSnapshot()
	t.Cleanup(guard.Tasks.KillAll)
	reg, err := tools.RegisterAll(&cfg, guard, nil, nil)
	if err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	return &cfg, guard, reg
}

func p25ExecTool(t *testing.T, reg *synth.ToolRegistry, name string, args map[string]any) *synth.ToolResult {
	t.Helper()
	tool, ok := reg.Get(name)
	if !ok {
		t.Fatalf("tool %q not registered", name)
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	res, err := tool.Execute(context.Background(), raw)
	if err != nil {
		t.Fatalf("%s Execute: %v", name, err)
	}
	return res
}

func testP25TaskOutputLongWait(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Setenv("FORGE_SHELL", "cmd")
	}
	cfg, guard, reg := newP25ToolHarness(t)
	quickCmd := "sleep 1; echo long-wait-done"
	slowCmd := "sleep 5"
	if goruntime.GOOS == "windows" {
		quickCmd = "ping -n 2 127.0.0.1 >nul & echo long-wait-done"
		slowCmd = "ping -n 6 127.0.0.1 >nul"
	}

	quick, err := guard.Tasks.Start(cfg, quickCmd, false, nil)
	if err != nil {
		t.Fatalf("start quick task: %v", err)
	}
	start := time.Now()
	res := p25ExecTool(t, reg, "task_output", map[string]any{
		"id": quick.ID, "timeout_ms": 60000, "tail": 20,
	})
	elapsed := time.Since(start)
	if res.IsError {
		t.Fatalf("task_output wait failed: %s", res.Content)
	}
	if elapsed < 300*time.Millisecond {
		t.Fatalf("default task_output wait returned before the process exited: %s", elapsed)
	}
	if elapsed > 15*time.Second {
		t.Fatalf("task_output wait overshot for a 1s task: %s", elapsed)
	}
	for _, want := range []string{"已结束", "long-wait-done"} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("task_output completed wait missing %q:\n%s", want, res.Content)
		}
	}

	slow, err := guard.Tasks.Start(cfg, slowCmd, false, nil)
	if err != nil {
		t.Fatalf("start slow task: %v", err)
	}
	start = time.Now()
	res = p25ExecTool(t, reg, "task_output", map[string]any{"id": slow.ID, "timeout_ms": 120})
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("task_output wait timeout overshot: %s", elapsed)
	}
	if res.IsError || !strings.Contains(res.Content, "仍在运行") {
		t.Fatalf("task_output timeout should report still running, got %+v", res)
	}
	res = p25ExecTool(t, reg, "task_output", map[string]any{"id": slow.ID, "timeout_ms": 120})
	if res.IsError {
		t.Fatalf("second task_output wait errored: %s", res.Content)
	}
	for _, want := range []string{"仍在运行", "连续第 2 次等待未结束", "等待建议"} {
		if !strings.Contains(res.Content, want) {
			t.Fatalf("repeated long wait missing %q:\n%s", want, res.Content)
		}
	}
}

func testP25LiveObservationDuplicateGuard(t *testing.T) {
	cfg, guard, reg := newP25ToolHarness(t)
	guard.ResetLastSnapshot()
	for i := 1; i <= 5; i++ {
		res := p25ExecTool(t, reg, "task_output", map[string]any{})
		if res.IsError || strings.Contains(res.Content, "已阻止本次") {
			t.Fatalf("live observation task_output call %d was blocked: %+v", i, res)
		}
	}

	if err := os.WriteFile(filepath.Join(cfg.Cwd, "note.txt"), []byte("alpha\nbeta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	guard.ResetLastSnapshot()
	var last *synth.ToolResult
	for i := 1; i <= 3; i++ {
		last = p25ExecTool(t, reg, "read_file", map[string]any{"path": "note.txt"})
		if i < 3 && last.IsError {
			t.Fatalf("read_file call %d unexpectedly failed: %+v", i, last)
		}
	}
	if last == nil || !last.IsError || !strings.Contains(last.Content, "已阻止本次 read_file") {
		t.Fatalf("control read_file repeat should be duplicate-blocked on call 3, got %+v", last)
	}
}

func testP25ToolArgSelfHeal(t *testing.T) {
	cfg, _, reg := newP25ToolHarness(t)
	note := filepath.Join(cfg.Cwd, "note.txt")
	if err := os.WriteFile(note, []byte("alpha\nbeta\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	missing := p25ExecTool(t, reg, "read_file", map[string]any{"offset": 1})
	if !missing.IsError {
		t.Fatalf("missing required path should be rejected, got %+v", missing)
	}
	for _, want := range []string{"缺少 path 参数", "执行前拦截", `{"path":"path/to/file.go"}`, "重新调用"} {
		if !strings.Contains(missing.Content, want) {
			t.Fatalf("missing-path self-heal message missing %q:\n%s", want, missing.Content)
		}
	}

	wrongType := p25ExecTool(t, reg, "read_file", map[string]any{"path": 123})
	if !wrongType.IsError {
		t.Fatalf("wrong-typed path should be rejected, got %+v", wrongType)
	}
	for _, want := range []string{`"path"`, "类型错误", "期望 string", "实际为 integer", `{"path":"path/to/file.go"}`} {
		if !strings.Contains(wrongType.Content, want) {
			t.Fatalf("wrong-type self-heal message missing %q:\n%s", want, wrongType.Content)
		}
	}

	badEnum := p25ExecTool(t, reg, "grep", map[string]any{"pattern": "alpha", "output_mode": "verbose"})
	if !badEnum.IsError {
		t.Fatalf("invalid enum should be rejected, got %+v", badEnum)
	}
	for _, want := range []string{`"output_mode"`, "取值非法", `"content"`, `"files_with_matches"`, `"count"`, `{"output_mode":"content"}`} {
		if !strings.Contains(badEnum.Content, want) {
			t.Fatalf("enum self-heal message missing %q:\n%s", want, badEnum.Content)
		}
	}

	missingNew := p25ExecTool(t, reg, "edit_file", map[string]any{"path": "note.txt", "old_str": "alpha"})
	if !missingNew.IsError {
		t.Fatalf("edit_file without new_str should be rejected, got %+v", missingNew)
	}
	for _, want := range []string{"缺少 new_str 参数", `{"new_str":"new text line"}`, "重新调用"} {
		if !strings.Contains(missingNew.Content, want) {
			t.Fatalf("edit_file self-heal message missing %q:\n%s", want, missingNew.Content)
		}
	}
	if raw, err := os.ReadFile(note); err != nil || string(raw) != "alpha\nbeta\n" {
		t.Fatalf("rejected edit_file modified the file: %q (%v)", string(raw), err)
	}

	// Applying the suggested shape lets the corrected call succeed.
	readOK := p25ExecTool(t, reg, "read_file", map[string]any{"path": "note.txt"})
	if readOK.IsError || !strings.Contains(readOK.Content, "alpha") {
		t.Fatalf("corrected read_file failed: %+v", readOK)
	}
	editOK := p25ExecTool(t, reg, "edit_file", map[string]any{
		"path": "note.txt", "old_str": "alpha", "new_str": "gamma",
	})
	if editOK.IsError {
		t.Fatalf("corrected edit_file failed: %s", editOK.Content)
	}
	if raw, err := os.ReadFile(note); err != nil || !strings.Contains(string(raw), "gamma") {
		t.Fatalf("corrected edit_file did not apply: %q (%v)", string(raw), err)
	}
}

func testP25VerifierRework(t *testing.T) {
	provider := &p25ScriptProvider{
		main: []p25ScriptRound{
			{calls: []synth.FunctionCall{
				p25ReadCall("m0", "MAIN_TRIAL_SECRET.txt"),
				p25ReadCall("m0b", "boundary.txt"),
				p25WriteCall("m1", "boundary.txt", "NORMAL\n"),
			}},
			{content: "已完成 boundary.txt"},
			{calls: []synth.FunctionCall{
				p25ReadCall("r0", "boundary.txt"),
				p25WriteCall("r1", "boundary.txt", "NORMAL\nEMPTY_BOUNDARY\n"),
			}},
			{content: "已修复空输入边界"},
		},
		verifier: []p25ScriptRound{
			{calls: []synth.FunctionCall{p25ReadCall("v1", "boundary.txt")}},
			{content: "VERDICT: FAIL\nREASON: missing empty-input boundary\nUNMET:\n- boundary.txt must contain EMPTY_BOUNDARY\nEVIDENCE:\n- read_file boundary.txt shows only NORMAL"},
			{content: "VERDICT: PASS\nREASON: boundary marker present and requirements match"},
		},
	}
	eng, cwd, _ := newP25Engine(t, provider, func(cfg *config.Config) {
		cfg.AutoVerify = config.VerifyAlways
	})
	for name, content := range map[string]string{
		"MAIN_TRIAL_SECRET.txt": "main-only-history-marker",
		"boundary.txt":          "placeholder\n",
	} {
		if err := os.WriteFile(filepath.Join(cwd, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var thoughts strings.Builder
	out, err := eng.RunTurn(context.Background(),
		"Make boundary.txt contain NORMAL and handle the EMPTY_BOUNDARY case.",
		nil, nil, func(s string) { thoughts.WriteString(s) }, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if out.Truncated {
		t.Fatalf("turn unexpectedly truncated: %s", out.Reason)
	}
	raw, err := os.ReadFile(filepath.Join(cwd, "boundary.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "EMPTY_BOUNDARY") {
		t.Fatalf("verifier-driven rework did not fix boundary.txt: %q", string(raw))
	}

	vReqs := provider.verifierRequests()
	if len(vReqs) < 3 {
		t.Fatalf("verifier requests = %d, want at least 3 (inspect+FAIL+PASS)", len(vReqs))
	}
	for i, req := range vReqs {
		if len(req) < 2 || req[0].Role != "system" || req[1].Role != "user" {
			t.Fatalf("verifier request %d is not a clean system+user context (%d messages)", i, len(req))
		}
		for _, m := range req {
			if strings.Contains(m.Content, "MAIN_TRIAL_SECRET") || strings.Contains(m.Content, "main-only-history-marker") {
				t.Fatalf("verifier request %d leaked main-agent history", i)
			}
		}
	}
	verifierTools := provider.verifierTools
	if len(verifierTools) == 0 {
		t.Fatal("verifier tool definitions were not captured")
	}
	hasRead, hasCommand, hasWrite, hasBash := false, false, false, false
	for _, name := range verifierTools[0] {
		switch name {
		case "read_file":
			hasRead = true
		case "verify_command":
			hasCommand = true
		case "write_file", "edit_file", "apply_patch":
			hasWrite = true
		case "bash":
			hasBash = true
		}
	}
	if !hasRead || !hasCommand || hasWrite || hasBash {
		t.Fatalf("verifier tools = %v, want read_file+verify_command and no write/bash", verifierTools[0])
	}

	feedback := ""
	for _, req := range provider.mainRequests() {
		for i := len(req) - 1; i >= 0; i-- {
			if req[i].Role != "user" {
				continue
			}
			if strings.Contains(req[i].Content, "<independent-verifier-feedback>") {
				feedback = req[i].Content
			}
			break
		}
		if feedback != "" {
			break
		}
	}
	if feedback == "" {
		t.Fatal("FAIL verdict did not inject <independent-verifier-feedback> into the rework turn")
	}
	for _, want := range []string{
		"<independent-verifier-feedback>", "EMPTY_BOUNDARY", "UNMET:", "EVIDENCE:",
		"返工第 1/2 轮", "</independent-verifier-feedback>",
	} {
		if !strings.Contains(feedback, want) {
			t.Fatalf("verifier feedback missing %q:\n%s", want, feedback)
		}
	}
	if got := thoughts.String(); !strings.Contains(got, "[独立验收]") || !strings.Contains(got, "通过") {
		t.Fatalf("verifier retry did not record PASS notice in thoughts:\n%s", got)
	}
}

func testP25OpenAICacheReasoning(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_REASONING_STRATEGY", "")
	t.Setenv("FORGE_REASONING_REPLAY", "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"plan \"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning\":\"details\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":5,\"total_tokens\":25,\"prompt_tokens_details\":{\"cached_tokens\":8}}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cfg := config.Config{
		Provider:      "openai",
		BaseURL:       srv.URL + "/v1",
		APIKey:        "sk-test",
		Model:         "gpt-4o-mini",
		ContextLength: 32000,
		Cwd:           t.TempDir(),
		DataDir:       t.TempDir(),
		Approval:      config.ApprovalNever,
		MaxTurns:      2,
	}
	var mu sync.Mutex
	var thoughts strings.Builder
	eng, err := runtime.NewEngine(context.Background(), cfg, runtime.EngineOptions{
		OnThought: func(delta string) {
			mu.Lock()
			thoughts.WriteString(delta)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	out, err := eng.RunTurn(context.Background(), "hello", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if out == nil || out.Answer != "answer" {
		t.Fatalf("TurnOutput = %+v", out)
	}
	mu.Lock()
	gotThoughts := thoughts.String()
	mu.Unlock()
	if gotThoughts != "plan details" {
		t.Fatalf("OnThought deltas = %q, want %q", gotThoughts, "plan details")
	}
	if got := eng.ProviderReasoning(); got != "plan details" {
		t.Fatalf("ProviderReasoning = %q, want %q", got, "plan details")
	}
	usage := eng.UsageSnapshot()
	if usage.CacheReadTokens != 8 || usage.CacheCreationTokens != 0 {
		t.Fatalf("UsageSnapshot cache = %+v, want read=8 creation=0", usage)
	}
	if got := eng.CacheMissTokens(); got != 12 {
		t.Fatalf("CacheMissTokens = %d, want 12", got)
	}
	if got := eng.TakeProviderReasoning(); got != "plan details" {
		t.Fatalf("TakeProviderReasoning = %q", got)
	}
	if got := eng.ProviderReasoning(); got != "" {
		t.Fatalf("ProviderReasoning not cleared after take: %q", got)
	}
}

// TestRealworldRegressionSuiteSPlusGuards distills the v1.2 S+ pillars into
// deterministic, fully offline L0 regressions. The name keeps it inside the
// default gate selection (`-run 'TestRealworldRegressionSuite|...'`) without
// altering the documented four-case self-bootstrap suite above.
func TestRealworldRegressionSuiteSPlusGuards(t *testing.T) {
	cases := []struct {
		id  string
		run func(context.Context, *testing.T)
	}{
		{"regression-progress-ledger-multi-session", testSPlusProgressLedgerMultiSession},
		{"regression-memory-fts-cjk-hybrid", testSPlusMemoryFTSCJKHybrid},
		{"regression-native-loop-steer-and-time-budget", testSPlusNativeLoopSteerAndTimeBudget},
	}
	docs := readEvalGateDoc(t)
	for _, tc := range cases {
		if !strings.Contains(docs, tc.id) {
			t.Fatalf("%s is not documented in docs/eval.md", tc.id)
		}
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.id, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			tc.run(ctx, t)
		})
	}
}

func readEvalGateDoc(t *testing.T) string {
	t.Helper()
	path := filepath.Join("..", "..", "docs", "eval.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v (S+ guards must stay documented)", path, err)
	}
	return string(raw)
}

// ---------------------------------------------------------------------------
// regression-progress-ledger-multi-session
// ---------------------------------------------------------------------------

func splusClearProgressEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		session.ProgressEnvHeadless, session.ProgressEnvEval, session.ProgressEnvHarbor,
		session.ProgressUsageJSONEnv, session.ProgressEvalModeEnv, session.ProgressHarborTaskEnv,
		session.ProgressModeEnv, "FORGE_PROGRESS_MIRROR",
		"FORGE_VERIFY", "FORGE_AUTO_VERIFY", "FORGE_GOAL_CONTINUATIONS",
	} {
		t.Setenv(key, "")
	}
}

func newSPlusProgressEngine(t *testing.T, cwd, dataDir string) *runtime.Engine {
	t.Helper()
	cfg := config.Load(config.Overrides{
		Provider: "demo",
		Cwd:      cwd,
		DataDir:  dataDir,
		Yes:      true,
		MaxTurns: 32,
	})
	cfg.AutoMemory = false
	cfg.AutoVerify = config.VerifyOff
	eng, err := runtime.NewEngine(context.Background(), cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	t.Cleanup(eng.Close)
	return eng
}

func splusExecEngineTool(t *testing.T, eng *runtime.Engine, name string, args map[string]any) *synth.ToolResult {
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
		t.Fatalf("marshal %s args: %v", name, err)
	}
	res, err := tool.Execute(context.Background(), raw)
	if err != nil {
		t.Fatalf("execute %s: %v", name, err)
	}
	if res == nil {
		t.Fatalf("execute %s returned nil", name)
	}
	return res
}

// splusClearSessionState wipes everything under dataDir except the workspace
// progress ledger directory, simulating a brand-new process with an empty
// session tree and in-memory state.
func splusClearSessionState(t *testing.T, dataDir string) {
	t.Helper()
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatalf("read data dir: %v", err)
	}
	for _, entry := range entries {
		if entry.Name() == "workspaces" {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dataDir, entry.Name())); err != nil {
			t.Fatalf("clear session state %s: %v", entry.Name(), err)
		}
	}
}

func splusTranscript(requests [][]synth.ChatMessage) string {
	var sb strings.Builder
	for _, req := range requests {
		for _, m := range req {
			sb.WriteString(m.Content)
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

func testSPlusProgressLedgerMultiSession(ctx context.Context, t *testing.T) {
	splusClearProgressEnv(t)
	dataDir := filepath.Join(t.TempDir(), "data")
	cwd := filepath.Join(t.TempDir(), "work")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := "sk" + "-proj-" + strings.Repeat("A", 24)
	goalText := "S4-1 三会话接力验收：完成离线进度账本"

	// ---- Session 1: initialize goal, todos, findings and next action ----
	eng1 := newSPlusProgressEngine(t, cwd, dataDir)
	if info, ok := eng1.ProgressResumeInfo(); ok {
		t.Fatalf("session 1 should not see a resume banner: %+v", info)
	}
	if res := splusExecEngineTool(t, eng1, "todo_write", map[string]any{"items": []any{
		map[string]any{"id": "t1", "content": "调研进度账本接口", "status": "done"},
		map[string]any{"id": "t2", "content": "实现四合一联动", "status": "in_progress"},
		map[string]any{"id": "t3", "content": "补充三会话守卫", "status": "pending"},
		map[string]any{"id": "t4", "content": "归档并验证干净会话", "status": "pending"},
	}}); res.IsError {
		t.Fatalf("todo_write failed: %s", res.Content)
	}
	if res := splusExecEngineTool(t, eng1, "goal", map[string]any{"action": "set", "text": goalText}); res.IsError {
		t.Fatalf("goal set failed: %s", res.Content)
	}
	if res := splusExecEngineTool(t, eng1, "progress_note", map[string]any{
		"action":       "checkpoint",
		"summary":      "会话1完成账本初始化",
		"add_findings": []any{"敏感信息 " + secret, "关键发现：进度账本持久化在 workspaces/<projectKey>/progress.md"},
		"add_blockers": []any{"下一步：会话2清空会话树后恢复目标与待办"},
	}); res.IsError {
		t.Fatalf("progress_note checkpoint failed: %s", res.Content)
	}
	activePath, _ := session.ProgressPaths(dataDir, cwd)
	raw, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatalf("session 1 ledger missing: %v", err)
	}
	if strings.Contains(string(raw), secret) || !strings.Contains(string(raw), "[REDACTED") {
		t.Fatalf("session 1 ledger secret handling failed:\n%s", raw)
	}
	eng1.Close()
	splusClearSessionState(t, dataDir)

	// ---- Session 2: fresh memory + empty session tree, recover from ledger ----
	eng2 := newSPlusProgressEngine(t, cwd, dataDir)
	info2, ok := eng2.ProgressResumeInfo()
	if !ok {
		t.Fatal("session 2 did not detect an active progress ledger")
	}
	if info2.Path != activePath {
		t.Fatalf("resume path = %q, want %q", info2.Path, activePath)
	}
	for _, want := range []string{goalText, "实现四合一联动", "关键发现：进度账本持久化在", "下一步：会话2清空会话树后恢复目标与待办"} {
		if !strings.Contains(info2.Summary, want) {
			t.Fatalf("resume summary missing %q:\n%s", want, info2.Summary)
		}
	}
	if strings.Contains(info2.Summary, secret) {
		t.Fatal("resume summary leaked a secret")
	}
	if eng2.Guard.Goal() != goalText {
		t.Fatalf("session 2 restored goal = %q, want %q", eng2.Guard.Goal(), goalText)
	}
	todos2 := eng2.Todos.List()
	if len(todos2) != 4 || todos2[0].Status != "done" || todos2[1].Status != "in_progress" || todos2[2].ID != "t3" {
		t.Fatalf("session 2 restored todos = %+v", todos2)
	}
	if info2.TodoCount != 4 || info2.DoneCount != 1 {
		t.Fatalf("resume banner counts = %+v", info2)
	}
	cp2 := &p25ScriptProvider{main: []p25ScriptRound{{content: "acknowledged"}}}
	eng2.Provider = cp2
	if err := eng2.RebuildAgent(); err != nil {
		t.Fatalf("session 2 RebuildAgent: %v", err)
	}
	if _, err := eng2.RunTurn(ctx, "继续上次任务", nil, nil, nil, nil); err != nil {
		t.Fatalf("session 2 RunTurn: %v", err)
	}
	transcript2 := splusTranscript(cp2.mainRequests())
	for _, want := range []string{"<workspace-progress-resume>", goalText, activePath} {
		if !strings.Contains(transcript2, want) {
			t.Fatalf("session 2 first-turn prompt missing %q:\n%s", want, transcript2)
		}
	}
	if strings.Contains(transcript2, "- [x] (t1) 调研进度账本接口") {
		t.Fatalf("resume hint must be a lightweight summary, not the full ledger:\n%s", transcript2)
	}
	if _, ok := eng2.ProgressResumeInfo(); ok {
		t.Fatal("resume banner must hide after the first turn consumes the hint")
	}
	if res := splusExecEngineTool(t, eng2, "todo_write", map[string]any{"items": []any{
		map[string]any{"id": "t1", "content": "调研进度账本接口", "status": "done"},
		map[string]any{"id": "t2", "content": "实现四合一联动", "status": "done"},
		map[string]any{"id": "t3", "content": "补充三会话守卫", "status": "in_progress"},
		map[string]any{"id": "t4", "content": "归档并验证干净会话", "status": "pending"},
	}}); res.IsError {
		t.Fatalf("session 2 todo_write failed: %s", res.Content)
	}
	if res := splusExecEngineTool(t, eng2, "progress_note", map[string]any{
		"action":       "checkpoint",
		"summary":      "会话2推进四合一联动",
		"add_findings": []any{"会话2新发现：todo 同步保留未完成项"},
		"add_blockers": []any{"下一步：会话3验收并归档"},
	}); res.IsError {
		t.Fatalf("session 2 progress_note failed: %s", res.Content)
	}
	eng2.Close()
	splusClearSessionState(t, dataDir)

	// ---- Session 3: fresh session verifies, accepts and archives ----
	eng3 := newSPlusProgressEngine(t, cwd, dataDir)
	info3, ok := eng3.ProgressResumeInfo()
	if !ok {
		t.Fatal("session 3 did not detect an active progress ledger")
	}
	for _, want := range []string{goalText, "会话2新发现：todo 同步保留未完成项", "下一步：会话3验收并归档"} {
		if !strings.Contains(info3.Summary, want) {
			t.Fatalf("session 3 summary missing %q:\n%s", want, info3.Summary)
		}
	}
	if eng3.Guard.Goal() != goalText {
		t.Fatalf("session 3 restored goal = %q, want %q", eng3.Guard.Goal(), goalText)
	}
	todos3 := eng3.Todos.List()
	if len(todos3) != 4 || todos3[1].Status != "done" || todos3[2].Status != "in_progress" {
		t.Fatalf("session 3 restored todos = %+v", todos3)
	}
	out, quit := runtime.ExecuteSlash(ctx, eng3, "/progress done", nil)
	if quit {
		t.Fatal("/progress done should not quit")
	}
	if !strings.Contains(out, "归档") {
		t.Fatalf("/progress done output = %q", out)
	}
	if session.ProgressExists(dataDir, cwd) {
		t.Fatal("active ledger still exists after /progress done")
	}
	archiveDir := session.ProgressArchiveDir(dataDir, cwd)
	entries, err := os.ReadDir(archiveDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("archive entries = %v (err=%v), want exactly 1", entries, err)
	}
	archiveRaw, err := os.ReadFile(filepath.Join(archiveDir, entries[0].Name()))
	if err != nil {
		t.Fatalf("read archive: %v", err)
	}
	archiveText := string(archiveRaw)
	for _, want := range []string{goalText, "Status: archived", "会话2新发现：todo 同步保留未完成项", "下一步：会话3验收并归档", "用户确认任务完成"} {
		if !strings.Contains(archiveText, want) {
			t.Fatalf("archive missing %q:\n%s", want, archiveText)
		}
	}
	if strings.Contains(archiveText, secret) {
		t.Fatal("archive leaked the redacted secret")
	}
	eng3.Close()
	splusClearSessionState(t, dataDir)

	// ---- Session 4: fresh session is completely clean after archive ----
	eng4 := newSPlusProgressEngine(t, cwd, dataDir)
	if info4, ok := eng4.ProgressResumeInfo(); ok {
		t.Fatalf("session 4 should be clean, got %+v", info4)
	}
	if eng4.Guard.Goal() != "" {
		t.Fatalf("session 4 restored stale goal %q", eng4.Guard.Goal())
	}
	if len(eng4.Todos.List()) != 0 {
		t.Fatalf("session 4 restored stale todos %+v", eng4.Todos.List())
	}
	cp4 := &p25ScriptProvider{main: []p25ScriptRound{{content: "fresh session"}}}
	eng4.Provider = cp4
	if err := eng4.RebuildAgent(); err != nil {
		t.Fatalf("session 4 RebuildAgent: %v", err)
	}
	if _, err := eng4.RunTurn(ctx, "全新任务", nil, nil, nil, nil); err != nil {
		t.Fatalf("session 4 RunTurn: %v", err)
	}
	transcript4 := splusTranscript(cp4.mainRequests())
	if strings.Contains(transcript4, "<workspace-progress-resume>") || strings.Contains(transcript4, goalText) {
		t.Fatalf("session 4 must not inject a stale resume hint:\n%s", transcript4)
	}
	if session.ProgressExists(dataDir, cwd) {
		t.Fatal("session 4 turn recreated an active ledger after archive")
	}
	entries4, err := os.ReadDir(archiveDir)
	if err != nil || len(entries4) != 1 {
		t.Fatalf("archive entries after session 4 = %v (err=%v), want 1 retained archive", entries4, err)
	}
	eng4.Close()
}

// ---------------------------------------------------------------------------
// regression-memory-fts-cjk-hybrid
// ---------------------------------------------------------------------------

func splusColumnExists(t *testing.T, db *sql.DB, table, column string) bool {
	t.Helper()
	rows, err := db.Query(fmt.Sprintf(`PRAGMA table_info(%s)`, table))
	if err != nil {
		t.Fatalf("table_info(%s): %v", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, pk int
		var name, ctype string
		var dflt any
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			t.Fatalf("scan table_info(%s): %v", table, err)
		}
		if strings.EqualFold(name, column) {
			return true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("table_info(%s): %v", table, err)
	}
	return false
}

func testSPlusMemoryFTSCJKHybrid(ctx context.Context, t *testing.T) {
	_ = ctx
	dataDir := t.TempDir()
	cwd := filepath.Join(dataDir, "proj")
	dir := filepath.Join(dataDir, "memory")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "index.db")

	type splusMemoryEntry struct{ scope, content, tags string }
	corpus := []splusMemoryEntry{
		{"global", "项目使用 PostgreSQL 连接池管理数据库连接，连接池默认最大连接数 30", "database,postgresql"},
		{"project", "数据库迁移脚本统一放在 migrations 目录，使用 goose 管理版本", "database,migrations"},
		{"global", "Redis 缓存采用 LRU 淘汰策略，缓存预热在服务启动时完成", "cache,redis"},
		{"global", "命令执行前先确认沙箱权限，沙箱只允许访问工作目录", "security,sandbox"},
		{"project", "服务配置统一通过 config.yaml 加载，生产环境配置禁止提交到仓库", "config"},
		{"project", "代码评审要求所有测试必须离线可运行", "process,review"},
		{"global", "部署策略使用蓝绿发布并配合灰度验证", "deploy,strategy"},
		{"project", "日志聚合通过 Loki 收集，保留周期 14 天", "observability,logs"},
		{"project", "前端构建产物通过 CDN 分发并启用 gzip 压缩", "frontend,build"},
		{"project", "snake_case 命名用于数据库字段与 JSON 键名", "convention,naming"},
		{"project", "Go 错误处理统一使用 errors.Is 和 errors.As 包装链路", "golang,errors"},
		{"project", "API 限流采用令牌桶算法，突发流量上限 200 QPS", "api,ratelimit"},
		{"project", "CI 流水线在合并前执行 go test -race 与静态检查", "ci,testing"},
		{"project", "文件上传超过 10MB 时自动分片并校验 SHA-256", "upload,storage"},
		{"project", "消息队列使用 Kafka，消费失败重试三次后进入死信队列", "queue,kafka"},
		{"project", "定时任务使用 cron 表达式调度，时区统一为 Asia/Shanghai", "scheduler,cron"},
		{"project", "feature_flag 开关控制新功能灰度，feature_flag 默认关闭", "feature,flag"},
		{"project", "内存缓存与 Redis 缓存双写一致性通过版本号校验保证", "cache,consistency"},
		{"project", "Grafana 监控面板跟踪请求延迟 P99 与错误率", "observability,metrics"},
		{"project", "用户口令哈希使用 bcrypt 存储，禁止明文保存", "security,auth"},
		{"project", "本地开发数据库连接健康检查每 30 秒执行一次", "database,health"},
		{"project", "发布流程需要提前通知值班同学并登记变更单", "process,release"},
		{"global", "全局偏好：回答保持中文简洁", "preference"},
	}

	// Build a real v2 index on disk: memories + content/tags FTS5 table and
	// triggers, stamped user_version=2. Opening it must migrate in place.
	legacyDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open v2 fixture: %v", err)
	}
	v2DDL := []string{
		`CREATE TABLE memories (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			scope TEXT NOT NULL,
			project_key TEXT NOT NULL DEFAULT '',
			content TEXT NOT NULL,
			norm_content TEXT NOT NULL,
			tags TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			importance REAL NOT NULL DEFAULT 1.0,
			last_used_at INTEGER NOT NULL DEFAULT 0,
			use_count INTEGER NOT NULL DEFAULT 0,
			expires_at INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE UNIQUE INDEX idx_memories_dedup ON memories(scope, project_key, norm_content);`,
		`CREATE VIRTUAL TABLE memories_fts USING fts5(content, tags, content='memories', content_rowid='id');`,
		`CREATE TRIGGER memories_ai AFTER INSERT ON memories BEGIN
			INSERT INTO memories_fts(rowid, content, tags) VALUES (new.id, new.content, new.tags);
		END;`,
		`CREATE TRIGGER memories_ad AFTER DELETE ON memories BEGIN
			INSERT INTO memories_fts(memories_fts, rowid, content, tags) VALUES('delete', old.id, old.content, old.tags);
		END;`,
		`CREATE TRIGGER memories_au AFTER UPDATE ON memories BEGIN
			INSERT INTO memories_fts(memories_fts, rowid, content, tags) VALUES('delete', old.id, old.content, old.tags);
			INSERT INTO memories_fts(rowid, content, tags) VALUES (new.id, new.content, new.tags);
		END;`,
	}
	for _, stmt := range v2DDL {
		if _, err := legacyDB.Exec(stmt); err != nil {
			t.Fatalf("v2 ddl: %v", err)
		}
	}
	now := time.Now().UnixMilli()
	seededV2 := 0
	for i, e := range corpus {
		if e.scope != "global" {
			continue
		}
		if _, err := legacyDB.Exec(
			`INSERT INTO memories(scope, project_key, content, norm_content, tags, created_at, importance, last_used_at, use_count, expires_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, 0, 0, 0)`,
			e.scope, "", e.content, e.content, e.tags, now-int64(i)*1000, 1.0,
		); err != nil {
			t.Fatalf("seed v2 memory %q: %v", e.content, err)
		}
		seededV2++
	}
	if seededV2 < 4 {
		t.Fatalf("seeded %d v2 memories, want >= 4", seededV2)
	}
	if _, err := legacyDB.Exec(`PRAGMA user_version = 2`); err != nil {
		t.Fatal(err)
	}
	if err := legacyDB.Close(); err != nil {
		t.Fatal(err)
	}

	// First open migrates v2 -> v3 in place.
	migrated, err := session.OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatalf("OpenMemoryIndex on v2 index: %v", err)
	}
	if err := migrated.Close(); err != nil {
		t.Fatal(err)
	}
	verifyDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var userVersion int
	if err := verifyDB.QueryRow(`PRAGMA user_version`).Scan(&userVersion); err != nil {
		t.Fatalf("read user_version: %v", err)
	}
	if userVersion != 3 {
		t.Fatalf("user_version = %d after migration, want 3", userVersion)
	}
	for _, col := range []string{"fts_content", "fts_tags"} {
		if !splusColumnExists(t, verifyDB, "memories", col) {
			t.Fatalf("column %s missing after v2->v3 migration", col)
		}
	}
	ftsRows, err := verifyDB.Query(`SELECT content, fts_content, fts_tags FROM memories ORDER BY id`)
	if err != nil {
		t.Fatalf("query migrated fts columns: %v", err)
	}
	migratedRows := 0
	for ftsRows.Next() {
		var content, ftsContent, ftsTags string
		if err := ftsRows.Scan(&content, &ftsContent, &ftsTags); err != nil {
			t.Fatalf("scan migrated row: %v", err)
		}
		if strings.TrimSpace(ftsContent) == "" {
			t.Fatalf("migrated row %q has empty fts_content", content)
		}
		if strings.TrimSpace(ftsTags) == "" {
			t.Fatalf("migrated row %q has empty fts_tags", content)
		}
		migratedRows++
	}
	if err := ftsRows.Err(); err != nil {
		t.Fatalf("iterate migrated rows: %v", err)
	}
	_ = ftsRows.Close()
	if migratedRows != seededV2 {
		t.Fatalf("migrated rows = %d, want %d (v2 records must survive)", migratedRows, seededV2)
	}
	if err := verifyDB.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen the v3 index and add the project-scoped corpus entries.
	idx, err := session.OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatalf("reopen migrated index: %v", err)
	}
	for _, e := range corpus {
		if e.scope == "global" {
			continue
		}
		if err := idx.Add(e.scope, cwd, e.content, e.tags); err != nil {
			t.Fatalf("seed project memory %q: %v", e.content, err)
		}
	}
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}
	verifyDB, err = sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	var stored int
	if err := verifyDB.QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&stored); err != nil {
		t.Fatalf("count memories: %v", err)
	}
	if stored != len(corpus) {
		t.Fatalf("stored %d memories, want %d (corpus entries must stay distinct)", stored, len(corpus))
	}
	if err := verifyDB.QueryRow(`PRAGMA user_version`).Scan(&userVersion); err != nil || userVersion != 3 {
		t.Fatalf("user_version after reopen = %d (err=%v), want 3", userVersion, err)
	}
	if err := verifyDB.Close(); err != nil {
		t.Fatal(err)
	}

	idx, err = session.OpenMemoryIndex(dataDir)
	if err != nil {
		t.Fatalf("open v3 index for recall: %v", err)
	}
	defer func() { _ = idx.Close() }()

	cases := []struct {
		name  string
		query string
		want  string
		beat  string
	}{
		{"mixed_postgres_pool", "帮我修 PostgreSQL 连接池", "PostgreSQL 连接池管理数据库连接", "健康检查"},
		{"mixed_postgres_timeout", "PostgreSQL 连接池超时怎么配置", "PostgreSQL 连接池", "健康检查"},
		{"two_char_cache_warmup", "缓存预热", "缓存预热在服务启动时", "双写一致性"},
		{"two_char_sandbox", "沙箱 权限", "沙箱权限", "口令哈希"},
		{"two_char_config_load", "config.yaml 配置加载", "config.yaml 加载", "定时任务"},
		{"four_char_bluegreen", "蓝绿发布", "蓝绿发布", "发布流程需要提前通知"},
		{"four_char_ratelimit", "令牌桶算法", "令牌桶算法", "发布流程"},
		{"four_char_code_review", "代码评审 离线", "代码评审要求所有测试必须离线可运行", "CI 流水线"},
		{"long_natural_migration", "请问怎么把数据库迁移脚本版本管理起来", "数据库迁移脚本统一放在 migrations 目录", "健康检查"},
		{"long_natural_error", "项目里 Go 的错误处理链路是怎么统一包装的", "errors.Is 和 errors.As 包装链路", "CI 流水线"},
		{"long_natural_sandbox", "执行命令的时候沙箱权限具体限制在什么范围", "沙箱权限", "口令哈希"},
		{"snake_case_columns", "snake_case 字段命名", "snake_case 命名用于数据库字段", "feature_flag"},
		{"snake_case_feature_flag", "feature_flag 灰度", "feature_flag 开关控制新功能灰度", "蓝绿发布"},
		{"kebab_go_test", "go test -race 静态检查", "go test -race 与静态检查", "蓝绿发布"},
		{"english_errors", "errors.Is errors.As", "errors.Is 和 errors.As", "PostgreSQL"},
		{"released_process", "发布流程", "发布流程需要提前通知", "蓝绿发布"},
		{"tag_and_content", "preference 中文简洁", "全局偏好：回答保持中文简洁", "Redis 缓存"},
		{"loki_retention", "Loki 日志保留多久", "日志聚合通过 Loki 收集", "Grafana"},
		{"kafka_retry", "Kafka 消费失败重试", "消息队列使用 Kafka", "文件上传"},
		{"cron_timezone", "定时任务时区", "时区统一为 Asia/Shanghai", "蓝绿发布"},
		{"bcrypt_auth", "口令哈希 bcrypt", "用户口令哈希使用 bcrypt", "沙箱"},
		{"cdn_gzip", "CDN gzip 压缩", "CDN 分发并启用 gzip 压缩", "灰度"},
		{"json_naming", "JSON 键名命名规范", "JSON 键名", "feature_flag"},
	}
	hits := 0
	for _, tc := range cases {
		recs, err := idx.Search(cwd, tc.query, 5)
		if err != nil {
			t.Fatalf("%s: Search(%q): %v", tc.name, tc.query, err)
		}
		pos, beatPos := -1, -1
		for i, r := range recs {
			if pos < 0 && strings.Contains(r.Content, tc.want) {
				pos = i
			}
			if beatPos < 0 && strings.Contains(r.Content, tc.beat) {
				beatPos = i
			}
		}
		if pos >= 0 {
			hits++
		} else {
			t.Errorf("%s: target %q not in top-5 for %q (got %d hits)", tc.name, tc.want, tc.query, len(recs))
		}
		if pos >= 0 && beatPos >= 0 && beatPos < pos {
			t.Errorf("%s: distractor %q ranked above target %q for %q", tc.name, tc.beat, tc.want, tc.query)
		}
	}
	recall := float64(hits) / float64(len(cases))
	if recall < 0.95 {
		t.Fatalf("Top-5 recall = %.4f (%d/%d), want >= 0.95", recall, hits, len(cases))
	}
	related, err := session.SearchPersistentMemoryRelated(dataDir, cwd, "帮我修 PostgreSQL 连接池", 5)
	if err != nil {
		t.Fatalf("SearchPersistentMemoryRelated: %v", err)
	}
	if len(related) == 0 || !strings.Contains(related[0].Content, "PostgreSQL 连接池") {
		t.Fatalf("mixed query recall missed migrated PostgreSQL pool memory: %+v", related)
	}
}

// ---------------------------------------------------------------------------
// regression-native-loop-steer-and-time-budget
// ---------------------------------------------------------------------------

type splusStreamRound struct {
	text   string
	calls  []synth.FunctionCall
	usage  *synth.Usage
	before func()
	run    func(ctx context.Context, ch chan config.TurnStreamEvent)
}

// splusStreamProvider implements NativeToolStreamer directly so the runtime
// must stay on the single-stream native loop; legacy methods fail loudly.
type splusStreamProvider struct {
	mu               sync.Mutex
	rounds           []splusStreamRound
	step             int
	requests         [][]synth.ChatMessage
	readyAt          time.Time
	cancelObservedAt time.Time
}

func (p *splusStreamProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return nil, fmt.Errorf("legacy Complete must not be called on splusStreamProvider")
}

func (p *splusStreamProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	return nil, fmt.Errorf("legacy Stream must not be called on splusStreamProvider")
}

func (p *splusStreamProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return nil, fmt.Errorf("legacy CallTools must not be called on splusStreamProvider")
}

func (p *splusStreamProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "splus-stream-script", Provider: "openai"}
}

func (p *splusStreamProvider) StreamTurn(ctx context.Context, req *config.TurnStreamRequest) (<-chan config.TurnStreamEvent, error) {
	p.mu.Lock()
	idx := p.step
	p.step++
	var msgs []synth.ChatMessage
	if req != nil {
		msgs = append([]synth.ChatMessage(nil), req.Messages...)
	}
	p.requests = append(p.requests, msgs)
	var round splusStreamRound
	if idx < len(p.rounds) {
		round = p.rounds[idx]
	}
	p.mu.Unlock()

	if round.before != nil {
		round.before()
	}
	ch := make(chan config.TurnStreamEvent, 16)
	if round.run != nil {
		go round.run(ctx, ch)
		return ch, nil
	}
	if round.text != "" {
		ch <- config.TurnStreamEvent{TextDelta: round.text}
	}
	if len(round.calls) > 0 {
		p.mu.Lock()
		p.readyAt = time.Now()
		p.mu.Unlock()
	}
	ch <- config.TurnStreamEvent{ToolCalls: round.calls, Usage: round.usage, Done: true}
	close(ch)
	return ch, nil
}

func (p *splusStreamProvider) requestMessages() [][]synth.ChatMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([][]synth.ChatMessage, len(p.requests))
	for i, msgs := range p.requests {
		out[i] = append([]synth.ChatMessage(nil), msgs...)
	}
	return out
}

func (p *splusStreamProvider) readyTime() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.readyAt
}

func (p *splusStreamProvider) cancelTime() time.Time {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cancelObservedAt
}

func (p *splusStreamProvider) setCancelTime(at time.Time) {
	p.mu.Lock()
	p.cancelObservedAt = at
	p.mu.Unlock()
}

type splusTurnResult struct {
	out *runtime.TurnOutput
	err error
}

func splusClearNativeEnv(t *testing.T) {
	t.Helper()
	for _, kv := range [][2]string{
		{"FORGE_NATIVE_LOOP", ""},
		{"FORGE_STREAM_TOOLS", ""},
		{"FORGE_AUTO_MEMORY", "0"},
		{"FORGE_VERIFY", ""},
		{"FORGE_AUTO_VERIFY", ""},
		{"FORGE_GOAL_CONTINUATIONS", ""},
		{"FORGE_TURN_TIME_BUDGET_SEC", ""},
		{"FORGE_PROGRESS_LEDGER", ""},
	} {
		t.Setenv(kv[0], kv[1])
	}
}

func newSPlusNativeEngine(t *testing.T, root string, mutate func(*config.Overrides)) *runtime.Engine {
	t.Helper()
	ov := config.Overrides{
		Provider: "openai",
		APIKey:   "sk-test",
		Model:    "gpt-4o",
		BaseURL:  "http://127.0.0.1:1/v1",
		Cwd:      root,
		DataDir:  root,
		MaxTurns: 8,
		Yes:      true,
	}
	if mutate != nil {
		mutate(&ov)
	}
	cfg := config.Load(ov)
	cfg.AutoMemory = false
	cfg.AutoVerify = config.VerifyOff
	eng, err := runtime.NewEngine(context.Background(), cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	t.Cleanup(eng.Close)
	return eng
}

func splusSleepUntil(deadline time.Time) {
	if d := time.Until(deadline); d > 0 {
		time.Sleep(d)
	}
}

func splusSameMessages(a, b []synth.ChatMessage) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Role != b[i].Role || a[i].Content != b[i].Content ||
			a[i].ToolCallID != b[i].ToolCallID || a[i].IsToolError != b[i].IsToolError ||
			len(a[i].ToolCalls) != len(b[i].ToolCalls) {
			return false
		}
		for j := range a[i].ToolCalls {
			if a[i].ToolCalls[j] != b[i].ToolCalls[j] {
				return false
			}
		}
	}
	return true
}

func splusSplitTimeBudgetTail(msgs []synth.ChatMessage) ([]synth.ChatMessage, []synth.ChatMessage) {
	end := len(msgs)
	for end > 0 && msgs[end-1].Role == "system" && strings.Contains(msgs[end-1].Content, "<time-budget-reminder>") {
		end--
	}
	base := append([]synth.ChatMessage(nil), msgs[:end]...)
	tail := append([]synth.ChatMessage(nil), msgs[end:]...)
	return base, tail
}

func testSPlusNativeLoopSteerAndTimeBudget(ctx context.Context, t *testing.T) {
	t.Run("concurrent-readonly-live-call-and-steering", func(t *testing.T) {
		splusNativeConcurrentLiveCallAndSteering(ctx, t)
	})
	t.Run("pure-text-stream-soft-preemption", func(t *testing.T) {
		splusNativeSoftPreemption(ctx, t)
	})
	t.Run("wall-clock-budget-watermarks-and-cache-prefix", func(t *testing.T) {
		splusNativeTimeBudget(ctx, t)
	})
}

func splusNativeConcurrentLiveCallAndSteering(ctx context.Context, t *testing.T) {
	splusClearNativeEnv(t)
	if goruntime.GOOS == "windows" {
		t.Setenv("FORGE_SHELL", "cmd")
	}
	root := t.TempDir()
	eng := newSPlusNativeEngine(t, root, nil)
	t.Cleanup(eng.Tasks.KillAll)

	waitCmd := "sleep 4"
	if goruntime.GOOS == "windows" {
		waitCmd = "ping -n 5 127.0.0.1 >nul"
	}
	task, err := eng.Tasks.Start(&eng.Cfg, waitCmd, false, nil)
	if err != nil {
		t.Fatalf("start background task: %v", err)
	}
	args, err := json.Marshal(map[string]any{"id": task.ID, "timeout_ms": 350, "tail": 10})
	if err != nil {
		t.Fatal(err)
	}
	provider := &splusStreamProvider{rounds: []splusStreamRound{
		{calls: []synth.FunctionCall{
			{ID: "call-1", Name: "task_output", Arguments: string(args)},
			{ID: "call-2", Name: "task_output", Arguments: string(args)},
			{ID: "call-3", Name: "task_output", Arguments: string(args)},
		}},
		{text: "steered final answer"},
	}}
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}

	type splusToolEvent struct {
		kind   string
		detail string
		at     time.Time
	}
	var mu sync.Mutex
	var events []splusToolEvent
	callCh := make(chan string, 16)
	onTool := func(kind, detail string) {
		mu.Lock()
		events = append(events, splusToolEvent{kind: kind, detail: detail, at: time.Now()})
		mu.Unlock()
		if kind == "call" {
			callCh <- detail
		}
	}

	turnCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	done := make(chan splusTurnResult, 1)
	go func() {
		out, err := eng.RunTurn(turnCtx, "inspect the background task", nil, nil, nil, onTool)
		done <- splusTurnResult{out: out, err: err}
	}()

	select {
	case name := <-callCh:
		if name != "task_output" {
			t.Fatalf("first call event = %q, want task_output", name)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no call event emitted for the concurrent read-only batch")
	}

	// Fire steering concurrently while the three read-only calls are in flight.
	steerMsgs := []string{"steer-alpha 聚焦结论", "steer-beta 先汇总", "steer-gamma 改用新方案"}
	var swg sync.WaitGroup
	start := make(chan struct{})
	for _, msg := range steerMsgs {
		msg := msg
		swg.Add(1)
		go func() {
			defer swg.Done()
			<-start
			eng.Steer(msg)
		}()
	}
	close(start)
	swg.Wait()

	var res splusTurnResult
	select {
	case res = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunTurn did not finish after steering")
	}
	if res.err != nil {
		t.Fatalf("RunTurn: %v", res.err)
	}
	if res.out == nil || res.out.ToolCalls != 3 || res.out.Answer != "steered final answer" {
		t.Fatalf("unexpected turn output: %+v", res.out)
	}

	mu.Lock()
	recorded := append([]splusToolEvent(nil), events...)
	mu.Unlock()
	var callIdx, progressIdx, resultIdx []int
	var calls, progresses, results []splusToolEvent
	for i, ev := range recorded {
		switch ev.kind {
		case "call":
			callIdx = append(callIdx, i)
			calls = append(calls, ev)
		case "progress":
			progressIdx = append(progressIdx, i)
			progresses = append(progresses, ev)
		case "result":
			resultIdx = append(resultIdx, i)
			results = append(results, ev)
		}
	}
	if len(calls) != 3 || len(progresses) != 3 || len(results) != 3 {
		t.Fatalf("events = call:%d progress:%d result:%d, want 3/3/3: %+v", len(calls), len(progresses), len(results), recorded)
	}
	if callIdx[len(callIdx)-1] > progressIdx[0] || callIdx[len(callIdx)-1] > resultIdx[0] {
		t.Fatalf("all call events must fire before the concurrent batch starts: %+v", recorded)
	}
	if progressIdx[len(progressIdx)-1] > resultIdx[0] {
		t.Fatalf("progress events must precede results: %+v", recorded)
	}
	readyAt := provider.readyTime()
	if readyAt.IsZero() {
		t.Fatal("provider never reported the tool-call round timestamp")
	}
	if lead := calls[0].at.Sub(readyAt); lead < 0 || lead > 150*time.Millisecond {
		t.Fatalf("first call event latency = %v, want 0..150ms (call events emitted before the batch runs)", lead)
	}
	for i, ev := range results {
		if !strings.Contains(ev.detail, "仍在运行") {
			t.Fatalf("result %d = %q, want still-running observation", i, ev.detail)
		}
	}

	reqs := provider.requestMessages()
	if len(reqs) != 2 {
		t.Fatalf("stream turns = %d, want 2", len(reqs))
	}
	msgs := reqs[1]
	var toolMsgs []synth.ChatMessage
	lastToolIdx, steerIdx, steerFrames := -1, -1, 0
	for i, m := range msgs {
		if m.Role == "tool" {
			toolMsgs = append(toolMsgs, m)
			lastToolIdx = i
			if strings.Contains(m.Content, "<user-steering") {
				t.Fatalf("tool result %d consumed steering in the native loop: %q", i, m.Content)
			}
			for _, sm := range steerMsgs {
				if strings.Contains(m.Content, sm) {
					t.Fatalf("steering leaked into tool result %d: %q", i, m.Content)
				}
			}
		}
		if m.Role == "user" && strings.Contains(m.Content, "<user-steering>") {
			steerFrames++
			steerIdx = i
			if got := strings.Count(m.Content, "<user-steering>"); got != 1 {
				t.Fatalf("steering frame open tags = %d, want 1: %q", got, m.Content)
			}
			if got := strings.Count(m.Content, "</user-steering>"); got != 1 {
				t.Fatalf("steering frame close tags = %d, want 1: %q", got, m.Content)
			}
			for _, sm := range steerMsgs {
				if got := strings.Count(m.Content, sm); got != 1 {
					t.Fatalf("steering frame count(%q) = %d, want 1 (no loss/duplication): %q", sm, got, m.Content)
				}
			}
		}
	}
	if len(toolMsgs) != 3 {
		t.Fatalf("tool results = %d, want 3: %+v", len(toolMsgs), msgs)
	}
	for i, wantID := range []string{"call-1", "call-2", "call-3"} {
		if toolMsgs[i].ToolCallID != wantID {
			t.Fatalf("tool result %d id = %q, want %q (deterministic call order)", i, toolMsgs[i].ToolCallID, wantID)
		}
		if !strings.Contains(toolMsgs[i].Content, "仍在运行") {
			t.Fatalf("tool result %d content = %q, want still-running observation", i, toolMsgs[i].Content)
		}
	}
	if steerFrames != 1 {
		t.Fatalf("independent steering user frames = %d, want exactly 1: %+v", steerFrames, msgs)
	}
	if steerIdx <= lastToolIdx {
		t.Fatalf("steering frame index %d must come after the last tool result (%d): %+v", steerIdx, lastToolIdx, msgs)
	}
}

func splusNativeSoftPreemption(ctx context.Context, t *testing.T) {
	splusClearNativeEnv(t)
	root := t.TempDir()
	eng := newSPlusNativeEngine(t, root, nil)
	const partial = "partial answer before steering"
	provider := &splusStreamProvider{}
	provider.rounds = []splusStreamRound{
		{run: func(runCtx context.Context, ch chan config.TurnStreamEvent) {
			defer close(ch)
			ch <- config.TurnStreamEvent{TextDelta: partial}
			select {
			case <-runCtx.Done():
				provider.setCancelTime(time.Now())
			case <-time.After(2 * time.Second):
				ch <- config.TurnStreamEvent{TextDelta: " too late"}
				ch <- config.TurnStreamEvent{Done: true}
			}
		}},
		{text: "final answer after steering", usage: &synth.Usage{PromptTokens: 12, CompletionTokens: 4, TotalTokens: 16}},
	}
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}

	tokenCh := make(chan string, 16)
	turnCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	done := make(chan splusTurnResult, 1)
	go func() {
		out, err := eng.RunTurn(turnCtx, "write a long answer", nil,
			func(tok string) { tokenCh <- tok }, nil, nil)
		done <- splusTurnResult{out: out, err: err}
	}()

	var prefix strings.Builder
	deadline := time.After(2 * time.Second)
	for !strings.Contains(prefix.String(), partial) {
		select {
		case tok := <-tokenCh:
			prefix.WriteString(tok)
		case <-deadline:
			t.Fatal("provider never streamed the partial text prefix")
		}
	}
	steerAt := time.Now()
	eng.Steer("focus on the final conclusion")

	var res splusTurnResult
	select {
	case res = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("RunTurn did not finish after pure-text soft steering")
	}
	if res.err != nil {
		t.Fatalf("pure-text soft steering must not surface as an error: %v", res.err)
	}
	if res.out == nil || res.out.Answer != "final answer after steering" {
		t.Fatalf("unexpected turn output: %+v", res.out)
	}
	canceledAt := provider.cancelTime()
	if canceledAt.IsZero() {
		t.Fatal("streaming request was never cancelled by soft preemption")
	}
	if elapsed := canceledAt.Sub(steerAt); elapsed >= 100*time.Millisecond {
		t.Fatalf("soft cancel latency = %v, want <100ms", elapsed)
	}
	reqs := provider.requestMessages()
	if len(reqs) != 2 {
		t.Fatalf("stream turns = %d, want 2", len(reqs))
	}
	msgs := reqs[1]
	assistantIdx, steerIdx := -1, -1
	for i, m := range msgs {
		if m.Role == "assistant" &&
			strings.Contains(m.Content, partial) &&
			strings.Contains(m.Content, "[interrupted by user steering]") {
			assistantIdx = i
		}
		if m.Role == "user" && strings.Contains(m.Content, "<user-steering>") {
			if steerIdx != -1 {
				t.Fatalf("duplicate steering user frames: %+v", msgs)
			}
			steerIdx = i
			if !strings.Contains(m.Content, "focus on the final conclusion") {
				t.Fatalf("steering user frame missing correction: %q", m.Content)
			}
		}
	}
	if assistantIdx == -1 {
		t.Fatalf("interrupted assistant frame with preserved prefix/marker missing: %+v", msgs)
	}
	if steerIdx == -1 || steerIdx <= assistantIdx {
		t.Fatalf("steering user frame must follow the interrupted assistant frame: %+v", msgs)
	}
}

func splusNativeTimeBudget(ctx context.Context, t *testing.T) {
	splusClearNativeEnv(t)
	root := t.TempDir()
	for i := 1; i <= 3; i++ {
		path := filepath.Join(root, fmt.Sprintf("f%d.txt", i))
		if err := os.WriteFile(path, []byte(fmt.Sprintf("budget-%d", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	eng := newSPlusNativeEngine(t, root, func(ov *config.Overrides) {
		ov.MaxTurns = 12
		ov.TurnTimeBudgetSec = 4
		ov.TurnTimeBudgetSet = true
	})

	// 4s wall-clock budget: 75% = 3.0s, 90% = 3.6s. Wait past 82% before
	// round 2 and past 93% before round 3 so each watermark is observed alone.
	var turnStart time.Time
	provider := &splusStreamProvider{rounds: []splusStreamRound{
		{calls: []synth.FunctionCall{p25ReadCall("tb-1", "f1.txt")}, before: func() {
			splusSleepUntil(turnStart.Add(3300 * time.Millisecond))
		}},
		{calls: []synth.FunctionCall{p25ReadCall("tb-2", "f2.txt")}, before: func() {
			splusSleepUntil(turnStart.Add(3750 * time.Millisecond))
		}},
		{calls: []synth.FunctionCall{p25ReadCall("tb-3", "f3.txt")}},
		{text: "time budget final answer"},
	}}
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}
	turnStart = time.Now()
	out, err := eng.RunTurn(ctx, "solve the long task", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if out == nil || out.ToolCalls != 3 || out.Answer != "time budget final answer" {
		t.Fatalf("unexpected turn output: %+v", out)
	}

	reqs := provider.requestMessages()
	if len(reqs) != 4 {
		t.Fatalf("stream turns = %d, want 4", len(reqs))
	}
	wantNotes := []int{0, 1, 1, 0}
	wantBaseLen := []int{2, 4, 6, 8}
	bases := make([][]synth.ChatMessage, len(reqs))
	notes := make([][]synth.ChatMessage, len(reqs))
	for i, msgs := range reqs {
		base, tail := splusSplitTimeBudgetTail(msgs)
		if len(base) != wantBaseLen[i] {
			t.Fatalf("round %d base messages = %d, want %d: %+v", i+1, len(base), wantBaseLen[i], msgs)
		}
		if len(tail) != wantNotes[i] {
			t.Fatalf("round %d time-budget reminders = %d, want %d (tail=%+v)", i+1, len(tail), wantNotes[i], tail)
		}
		bases[i], notes[i] = base, tail
	}
	if len(bases[0]) == 0 || bases[0][0].Role != "system" {
		t.Fatalf("round 1 request missing system prefix: %+v", bases[0])
	}
	// Every request keeps the original system+user bytes and only appends to
	// the conversation tail, so the provider cache prefix stays byte-stable.
	for i := 1; i < len(bases); i++ {
		if !splusSameMessages(bases[i][:len(bases[i-1])], bases[i-1]) {
			t.Fatalf("round %d rewrote the cached conversation prefix of round %d", i+1, i)
		}
		if bases[i][0].Role != "system" || bases[i][0].Content != bases[0][0].Content {
			t.Fatalf("round %d changed the static system prompt bytes", i+1)
		}
		if bases[i][1].Role != "user" || bases[i][1].Content != bases[0][1].Content {
			t.Fatalf("round %d changed the original user message bytes", i+1)
		}
	}
	warn75 := notes[1][0]
	if warn75.Role != "system" || !strings.Contains(warn75.Content, "<time-budget-reminder>") ||
		!strings.Contains(warn75.Content, "75%") || strings.Contains(warn75.Content, "90%") {
		t.Fatalf("round 2 reminder = %+v, want the 75%% wall-clock watermark once", warn75)
	}
	warn90 := notes[2][0]
	if warn90.Role != "system" || !strings.Contains(warn90.Content, "<time-budget-reminder>") ||
		!strings.Contains(warn90.Content, "90%") {
		t.Fatalf("round 3 reminder = %+v, want the 90%% wall-clock watermark once", warn90)
	}
	if warn75.Content == warn90.Content {
		t.Fatal("75% and 90% wall-clock reminders must be distinct")
	}
	for i, base := range bases {
		for _, m := range base {
			if m.Role == "system" && strings.Contains(m.Content, "<time-budget-reminder>") {
				t.Fatalf("round %d base conversation contains a time-budget reminder", i+1)
			}
		}
	}
}
