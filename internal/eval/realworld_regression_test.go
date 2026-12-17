package eval

import (
	"context"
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
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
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
			if strings.Contains(last.Content, "尚未产生任何文件修改") == false {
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
