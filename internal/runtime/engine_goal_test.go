package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

type goalAuditProvider struct {
	mu        sync.Mutex
	verdicts  []string
	judgeReqs []*synth.CompletionRequest
	agentReqs []*synth.CompletionRequest
	streams   int
	onStream  func(int)
}

func cloneCompletionRequest(req *synth.CompletionRequest) *synth.CompletionRequest {
	cp := *req
	cp.Messages = append([]synth.ChatMessage(nil), req.Messages...)
	return &cp
}

func (p *goalAuditProvider) Complete(_ context.Context, req *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(req.Messages) > 0 && strings.Contains(req.Messages[0].Content, "completion evaluator") {
		p.judgeReqs = append(p.judgeReqs, cloneCompletionRequest(req))
		idx := len(p.judgeReqs) - 1
		verdict := "NOT_DONE missing work"
		if len(p.verdicts) > 0 {
			if idx < len(p.verdicts) {
				verdict = p.verdicts[idx]
			} else {
				verdict = p.verdicts[len(p.verdicts)-1]
			}
		}
		return &synth.CompletionResponse{Content: verdict}, nil
	}
	p.agentReqs = append(p.agentReqs, cloneCompletionRequest(req))
	return &synth.CompletionResponse{Content: "agent"}, nil
}

func (p *goalAuditProvider) Stream(_ context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	p.mu.Lock()
	p.streams++
	n := p.streams
	p.agentReqs = append(p.agentReqs, cloneCompletionRequest(req))
	hook := p.onStream
	p.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	ch := make(chan synth.Chunk, 2)
	ch <- synth.Chunk{Content: fmt.Sprintf("step%d", n), Done: true}
	close(ch)
	return ch, nil
}

func (p *goalAuditProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return &synth.ToolCallResponse{}, nil
}

func (p *goalAuditProvider) Info() synth.ModelInfo { return synth.ModelInfo{Name: "goal-audit"} }

func (p *goalAuditProvider) counts() (streams, judges int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.streams, len(p.judgeReqs)
}

func (p *goalAuditProvider) agentRequest(i int) *synth.CompletionRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i < 0 || i >= len(p.agentReqs) {
		return nil
	}
	return p.agentReqs[i]
}

func (p *goalAuditProvider) judgeRequest(i int) *synth.CompletionRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i < 0 || i >= len(p.judgeReqs) {
		return nil
	}
	return p.judgeReqs[i]
}

func newGoalAuditEngine(t *testing.T, continuations int, goal string) (*Engine, *goalAuditProvider) {
	t.Helper()
	root := t.TempDir()
	cwd, home := filepath.Join(root, "work"), filepath.Join(root, "home")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{
		Provider: "openai", BaseURL: "http://127.0.0.1:1/v1", APIKey: "k",
		Model: "gpt-4o-mini", Cwd: cwd, DataDir: home, Mode: config.ModeBuild, Yes: true,
		GoalContinuations: continuations,
	})
	cfg.AutoMemory = false
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{
		AllowUnconfigured: true,
		Confirm:           func(tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceYes },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { eng.Close() })
	p := &goalAuditProvider{}
	eng.Provider = p
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	if goal != "" {
		eng.Guard.SetGoal(goal)
	}
	return eng, p
}

func lastUserMessage(req *synth.CompletionRequest) string {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == "user" {
			return req.Messages[i].Content
		}
	}
	return ""
}

func TestJudgeGoalInjectsWorkspaceEvidence(t *testing.T) {
	eng, p := newGoalAuditEngine(t, 0, "")
	eng.Guard.RecordCommandObservation(tools.CommandObservation{
		Command: "go test ./...", ExitCode: 1, OutputTail: "--- FAIL: TestX (0.01s)",
	})
	if err := os.WriteFile(filepath.Join(eng.Cfg.Cwd, "report.md"), []byte("draft"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.verdicts = []string{"DONE report exists"}
	done, reason, err := eng.judgeGoal(context.Background(), "write report")
	if err != nil || !done || !strings.Contains(reason, "report exists") {
		t.Fatalf("done=%v reason=%q err=%v", done, reason, err)
	}
	req := p.judgeRequest(0)
	if req == nil {
		t.Fatal("evaluator was not called")
	}
	system, user := req.Messages[0].Content, lastUserMessage(req)
	for _, want := range []string{"VERIFY", "read_file", "grep", "list_dir", "cannot write files", "untrusted"} {
		if !strings.Contains(system, want) {
			t.Errorf("system prompt missing %q:\n%s", want, system)
		}
	}
	for _, want := range []string{
		"OBJECTIVE WORKSPACE EVIDENCE", "<workspace-evidence", "git status --porcelain",
		"git diff --stat", "changed files", "go test ./...", "exit 1", "--- FAIL: TestX", "write report",
	} {
		if !strings.Contains(user, want) {
			t.Errorf("evaluator prompt missing %q:\n%s", want, user)
		}
	}
	start := strings.Index(user, "<workspace-evidence")
	end := strings.Index(user, "</workspace-evidence>")
	if start < 0 || end < start {
		t.Fatal("workspace evidence block is not well formed")
	}
	if size := end - start; size > goalEvidenceMaxBytes+64 {
		t.Fatalf("evidence bundle = %d bytes, want <= %d", size, goalEvidenceMaxBytes)
	}
}

func TestJudgeGoalEvidenceShowsRealGitChange(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	eng, p := newGoalAuditEngine(t, 0, "")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = eng.Cfg.Cwd
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("config", "user.email", "test@example.com")
	git("config", "user.name", "test")
	tracked := filepath.Join(eng.Cfg.Cwd, "tracked.txt")
	if err := os.WriteFile(tracked, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "tracked.txt")
	git("commit", "-qm", "init")
	if err := os.WriteFile(tracked, []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.verdicts = []string{"DONE checked"}
	if _, _, err := eng.judgeGoal(context.Background(), "update tracked.txt"); err != nil {
		t.Fatal(err)
	}
	user := lastUserMessage(p.judgeRequest(0))
	if !strings.Contains(user, "modified:") && !strings.Contains(user, "M tracked.txt") && !strings.Contains(user, "tracked.txt") {
		t.Fatalf("git change missing from evidence:\n%s", user)
	}
	if !strings.Contains(user, "1 file changed") {
		t.Fatalf("git diff --stat missing from evidence:\n%s", user)
	}
}

func TestJudgeGoalReadOnlyVerifyLoop(t *testing.T) {
	eng, p := newGoalAuditEngine(t, 0, "")
	if err := os.WriteFile(filepath.Join(eng.Cfg.Cwd, "report.md"), []byte("all green"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.verdicts = []string{
		`VERIFY read_file {"path":"report.md"}`,
		"DONE report verified and tests pass",
	}
	done, reason, err := eng.judgeGoal(context.Background(), "write report")
	if err != nil || !done {
		t.Fatalf("done=%v reason=%q err=%v", done, reason, err)
	}
	streams, judges := p.counts()
	if streams != 0 || judges != 2 {
		t.Fatalf("streams=%d judges=%d, want 0/2", streams, judges)
	}
	second := lastUserMessage(p.judgeRequest(1))
	if !strings.Contains(second, "VERIFY RESULT (read_file)") || !strings.Contains(second, "all green") {
		t.Fatalf("second evaluator prompt missing verification result:\n%s", second)
	}
}

func TestJudgeGoalRefusesCommandAndWriteVerification(t *testing.T) {
	eng, p := newGoalAuditEngine(t, 0, "")
	p.verdicts = []string{`VERIFY bash {"command":"echo pwned"}`, "DONE should not be reached"}
	done, reason, err := eng.judgeGoal(context.Background(), "ship it")
	if err != nil || done {
		t.Fatalf("done=%v reason=%q err=%v", done, reason, err)
	}
	if !strings.Contains(reason, "查证失败") || !strings.Contains(reason, "bash") {
		t.Fatalf("reason = %q", reason)
	}
	if _, judges := p.counts(); judges != 1 {
		t.Fatalf("forbidden verification must not loop, judges=%d", judges)
	}

	p.verdicts = []string{`VERIFY write_file {"path":"pwned.txt","content":"x"}`}
	done, _, err = eng.judgeGoal(context.Background(), "ship it")
	if err != nil || done {
		t.Fatalf("write verify: done=%v err=%v", done, err)
	}
	if _, statErr := os.Stat(filepath.Join(eng.Cfg.Cwd, "pwned.txt")); !os.IsNotExist(statErr) {
		t.Fatal("evaluator verification must never write files")
	}
}

func TestJudgeGoalVerifyStepLimit(t *testing.T) {
	eng, p := newGoalAuditEngine(t, 0, "")
	var verdicts []string
	for i := 0; i < 5; i++ {
		name := fmt.Sprintf("file%d.txt", i)
		if err := os.WriteFile(filepath.Join(eng.Cfg.Cwd, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		verdicts = append(verdicts, fmt.Sprintf(`VERIFY read_file {"path":%q}`, name))
	}
	p.verdicts = verdicts
	done, reason, err := eng.judgeGoal(context.Background(), "ship it")
	if err != nil || done {
		t.Fatalf("done=%v reason=%q err=%v", done, reason, err)
	}
	if !strings.Contains(reason, "查证步数已用尽") {
		t.Fatalf("reason = %q", reason)
	}
	if _, judges := p.counts(); judges != maxGoalVerifySteps+1 {
		t.Fatalf("judges = %d, want %d", judges, maxGoalVerifySteps+1)
	}
}

func TestGoalContinuationPromptCarriesFidelityRules(t *testing.T) {
	eng, p := newGoalAuditEngine(t, 3, "ship report and tests")
	p.verdicts = []string{"NOT_DONE missing summary", "DONE finished"}
	if _, err := eng.RunTurn(context.Background(), "start", nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	streams, judges := p.counts()
	if streams != 2 || judges != 2 {
		t.Fatalf("streams=%d judges=%d, want 2/2", streams, judges)
	}
	req := p.agentRequest(1)
	if req == nil {
		t.Fatal("continuation turn missing")
	}
	prompt := lastUserMessage(req)
	for _, want := range []string{"FIDELITY RULES", "Never shrink", "Do not lower verification standards", "BUDGET:", "ship report and tests", "missing summary"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("continuation prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestGoalRoundBudgetStopsContinuation(t *testing.T) {
	eng, p := newGoalAuditEngine(t, 5, "最多 2 轮：write report")
	p.verdicts = []string{"NOT_DONE still missing"}
	if _, err := eng.RunTurn(context.Background(), "start", nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	streams, judges := p.counts()
	if streams != 2 || judges != 1 {
		t.Fatalf("streams=%d judges=%d, want 2/1 (budget checked before judging)", streams, judges)
	}
	if blocked, _ := eng.Guard.GoalBlocked(); blocked {
		t.Fatal("budget exhaustion must stop quietly, not mark the goal blocked")
	}
}

func TestGoalBudgetExhaustionChecks(t *testing.T) {
	eng := &Engine{}
	eng.goalLoop = goalLoopState{budget: tools.GoalBudget{MaxRounds: 3}, rounds: 3}
	if _, over := eng.goalBudgetExhausted(); !over {
		t.Fatal("round budget should be exhausted at the limit")
	}
	eng.goalLoop = goalLoopState{budget: tools.GoalBudget{MaxToolCalls: 5}, toolCalls: 5}
	if _, over := eng.goalBudgetExhausted(); !over {
		t.Fatal("tool-call budget should be exhausted at the limit")
	}
	eng.goalLoop = goalLoopState{budget: tools.GoalBudget{MaxMinutes: 5}, start: time.Now().Add(-6 * time.Minute)}
	if _, over := eng.goalBudgetExhausted(); !over {
		t.Fatal("time budget should be exhausted past the limit")
	}
	eng.goalLoop = goalLoopState{budget: tools.GoalBudget{MaxRounds: 4}, rounds: 3}
	if _, over := eng.goalBudgetExhausted(); over {
		t.Fatal("budget under the limit must not stop the loop")
	}
}

func TestGoalBlocksAfterRepeatedBlocker(t *testing.T) {
	eng, p := newGoalAuditEngine(t, 10, "finish the task")
	p.verdicts = []string{"NOT_DONE same blocker: integration tests fail"}
	p.onStream = func(n int) {
		eng.Guard.RecordCommandObservation(tools.CommandObservation{
			Command: "go test ./...", ExitCode: 1, OutputTail: fmt.Sprintf("attempt %d", n),
		})
	}
	if _, err := eng.RunTurn(context.Background(), "start", nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	streams, judges := p.counts()
	if streams != 3 || judges != 3 {
		t.Fatalf("streams=%d judges=%d, want 3/3", streams, judges)
	}
	blocked, reason := eng.Guard.GoalBlocked()
	if !blocked || !strings.Contains(reason, "同一阻塞") {
		t.Fatalf("blocked=%v reason=%q", blocked, reason)
	}
}

func TestGoalBlocksAfterThreeStagnantRounds(t *testing.T) {
	eng, p := newGoalAuditEngine(t, 10, "finish the task")
	p.verdicts = []string{
		"NOT_DONE missing body",
		"NOT_DONE missing tests",
		"NOT_DONE missing docs",
	}
	if _, err := eng.RunTurn(context.Background(), "start", nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	streams, judges := p.counts()
	if streams != 3 || judges != 3 {
		t.Fatalf("streams=%d judges=%d, want 3/3", streams, judges)
	}
	blocked, reason := eng.Guard.GoalBlocked()
	if !blocked || !strings.Contains(reason, "无实质进展") {
		t.Fatalf("blocked=%v reason=%q", blocked, reason)
	}
}

func TestGoalProgressPreventsStagnationBlock(t *testing.T) {
	eng, p := newGoalAuditEngine(t, 5, "finish the task")
	p.verdicts = []string{
		"NOT_DONE missing part 1", "NOT_DONE missing part 2", "NOT_DONE missing part 3",
		"NOT_DONE missing part 4", "NOT_DONE missing part 5", "NOT_DONE missing part 6",
	}
	p.onStream = func(n int) {
		eng.Guard.RecordCommandObservation(tools.CommandObservation{
			Command: "go test ./...", ExitCode: 1, OutputTail: fmt.Sprintf("new failure %d", n),
		})
	}
	if _, err := eng.RunTurn(context.Background(), "start", nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	streams, judges := p.counts()
	if streams != 6 || judges != 5 {
		t.Fatalf("streams=%d judges=%d, want 6/5 (GoalContinuations bound)", streams, judges)
	}
	if blocked, reason := eng.Guard.GoalBlocked(); blocked {
		t.Fatalf("changing evidence must not block the goal, reason=%q", reason)
	}
}

func TestGoalBlockedStopsFutureContinuation(t *testing.T) {
	eng, p := newGoalAuditEngine(t, 10, "finish the task")
	eng.Guard.SetGoalBlocked("same blocker repeated")
	p.verdicts = []string{"NOT_DONE missing work"}
	if _, err := eng.RunTurn(context.Background(), "start", nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	streams, judges := p.counts()
	if streams != 1 || judges != 0 {
		t.Fatalf("streams=%d judges=%d, want 1/0", streams, judges)
	}
}

func TestRPCAskUserBridgeRoutesStructuredResponse(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	x := newRPCAskIO(inR, outW)
	defer func() {
		_ = inW.Close()
		_ = outW.Close()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type askResult struct {
		resp tools.AskUserResponse
		err  error
	}
	resCh := make(chan askResult, 1)
	go func() {
		resp, err := x.ask(ctx, tools.AskUserRequest{
			Question:      "选择路线",
			Options:       []tools.AskUserOption{{Label: "A"}, {Label: "B"}},
			AllowFreeText: false,
		})
		resCh <- askResult{resp: resp, err: err}
	}()

	br := bufio.NewReader(outR)
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read ask request: %v", err)
	}
	var frame rpcFrame
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &frame); err != nil {
		t.Fatalf("decode ask request: %v", err)
	}
	if frame.Method != "ask_user/request" || frame.ID == nil {
		t.Fatalf("frame = %+v", frame)
	}
	var params struct {
		Question      string                `json:"question"`
		Options       []tools.AskUserOption `json:"options"`
		AllowFreeText bool                  `json:"allowFreeText"`
	}
	if err := json.Unmarshal(frame.Params, &params); err != nil {
		t.Fatalf("decode params: %v", err)
	}
	if params.Question != "选择路线" || len(params.Options) != 2 || params.Options[1].Label != "B" || params.AllowFreeText {
		t.Fatalf("params = %+v", params)
	}

	respLine := fmt.Sprintf(`{"jsonrpc":"2.0","id":"%v","result":{"answer":"B","selectedIndex":1,"freeText":false}}`+"\n", frame.ID)
	if _, err := io.WriteString(inW, respLine); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-resCh:
		if got.err != nil {
			t.Fatalf("ask error: %v", got.err)
		}
		if got.resp.Answer != "B" || got.resp.SelectedIndex != 1 || got.resp.FreeText {
			t.Fatalf("response = %+v", got.resp)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ask did not resume after the RPC response")
	}

	// Non-ask frames must be forwarded untouched to the RPC server loop.
	plain := `{"jsonrpc":"2.0","id":7,"method":"status"}` + "\n"
	if _, err := io.WriteString(inW, plain); err != nil {
		t.Fatal(err)
	}
	serverBR := bufio.NewReader(x.reader)
	forwarded, err := serverBR.ReadString('\n')
	if err != nil {
		t.Fatalf("read forwarded frame: %v", err)
	}
	if strings.TrimSpace(forwarded) != strings.TrimSpace(plain) {
		t.Fatalf("forwarded = %q", forwarded)
	}
}

func TestRPCAskUserBridgeDisconnectFails(t *testing.T) {
	inR, inW := io.Pipe()
	x := newRPCAskIO(inR, io.Discard)
	defer func() { _ = outClose(x) }()
	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = inW.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := x.ask(ctx, tools.AskUserRequest{Question: "q", AllowFreeText: true})
	if err == nil || !strings.Contains(err.Error(), "断开") {
		t.Fatalf("err = %v", err)
	}
}

func outClose(x *rpcAskIO) error {
	x.close()
	return x.reader.Close()
}
