package runtime

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// handoffTestProvider is a deterministic offline provider whose stream/tool
// behavior is driven by call-number callbacks so a test can script "N tool
// calls then window overflow, then complete on the clean continuation".
type handoffTestProvider struct {
	mu             sync.Mutex
	streamCalls    int
	callToolsCalls int
	toolCalls      int
	completeCalls  int
	streams        [][]synth.ChatMessage
	onStream       func(streamCall int) (content string, errMsg string)
	onCallTools    func(toolCall int) *synth.ToolCallResponse
}

func (p *handoffTestProvider) Stream(_ context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	p.mu.Lock()
	p.streamCalls++
	call := p.streamCalls
	if req != nil {
		p.streams = append(p.streams, append([]synth.ChatMessage(nil), req.Messages...))
	} else {
		p.streams = append(p.streams, nil)
	}
	content, errMsg := "", ""
	if p.onStream != nil {
		content, errMsg = p.onStream(call)
	}
	p.mu.Unlock()

	ch := make(chan synth.Chunk, 2)
	if errMsg != "" {
		ch <- synth.Chunk{Error: errMsg}
		close(ch)
		return ch, nil
	}
	if content != "" {
		ch <- synth.Chunk{Content: content}
	}
	ch <- synth.Chunk{Done: true}
	close(ch)
	return ch, nil
}

func (p *handoffTestProvider) CallTools(_ context.Context, _ *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.mu.Lock()
	p.callToolsCalls++
	call := p.callToolsCalls
	var resp *synth.ToolCallResponse
	if p.onCallTools != nil {
		resp = p.onCallTools(call)
	}
	if resp != nil && len(resp.ToolCalls) > 0 {
		p.toolCalls++
	}
	p.mu.Unlock()
	if resp == nil {
		return &synth.ToolCallResponse{}, nil
	}
	return resp, nil
}

func (p *handoffTestProvider) Complete(_ context.Context, _ *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	p.mu.Lock()
	p.completeCalls++
	p.mu.Unlock()
	return &synth.CompletionResponse{Content: "handoff-complete-fallback"}, nil
}

func (p *handoffTestProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "handoff-scripted", SupportsTools: true}
}

func (p *handoffTestProvider) snapshot() (streams [][]synth.ChatMessage, streamCalls, toolCalls int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	cp := make([][]synth.ChatMessage, len(p.streams))
	for i := range p.streams {
		cp[i] = append([]synth.ChatMessage(nil), p.streams[i]...)
	}
	return cp, p.streamCalls, p.toolCalls
}

func writeFileResponse(call int) *synth.ToolCallResponse {
	return &synth.ToolCallResponse{
		ToolCalls: []synth.FunctionCall{{
			ID:        fmt.Sprintf("call-%d", call),
			Name:      "write_file",
			Arguments: fmt.Sprintf(`{"path":"handoff-%d.txt","content":"created by tool call %d"}`, call, call),
		}},
	}
}

func readFileResponse(call int, path string) *synth.ToolCallResponse {
	return &synth.ToolCallResponse{
		ToolCalls: []synth.FunctionCall{{
			ID:        fmt.Sprintf("call-%d", call),
			Name:      "read_file",
			Arguments: fmt.Sprintf(`{"path":%q}`, path),
		}},
	}
}

func newHandoffTestEngine(t *testing.T, provider synth.Provider, configure func(*config.Config)) (*Engine, string) {
	t.Helper()
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{
		Provider:   "demo",
		Model:      "gpt-4o-mini",
		Cwd:        cwd,
		DataDir:    home,
		Mode:       config.ModeBuild,
		Approval:   config.ApprovalNever,
		Yes:        true,
		MaxTurns:   64,
		AutoVerify: config.VerifyOff,
	})
	cfg.AutoMemory = false
	if configure != nil {
		configure(&cfg)
	}
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	return eng, cwd
}

func containsMessageContent(messages []synth.ChatMessage, needle string) bool {
	for _, m := range messages {
		if strings.Contains(m.Content, needle) {
			return true
		}
	}
	return false
}

func hasToolRole(messages []synth.ChatMessage) bool {
	for _, m := range messages {
		if m.Role == "tool" {
			return true
		}
	}
	return false
}

// TestRunTurnOverflowHandoffAfterFiveToolCallsCompletesTask covers the P2-4
// DoD: five tool calls execute, the sixth model request overflows the context
// window (HTTP 413 / context_length_exceeded), a structured checkpoint handoff
// is written, and the remaining turn continues in a clean context to complete
// the task losslessly.
func TestRunTurnOverflowHandoffAfterFiveToolCallsCompletesTask(t *testing.T) {
	const goal = "P2-4 原始目标：创建 5 个交接测试文件并验证"
	provider := &handoffTestProvider{
		onStream: func(call int) (string, string) {
			if call == 6 {
				return "", "provider stream HTTP 413: context_length_exceeded"
			}
			if call >= 7 {
				return "任务完成：5 个文件已写入并通过验证", ""
			}
			return fmt.Sprintf("next round %d", call), ""
		},
		onCallTools: func(call int) *synth.ToolCallResponse {
			if call <= 5 {
				return writeFileResponse(call)
			}
			return &synth.ToolCallResponse{}
		},
	}
	eng, cwd := newHandoffTestEngine(t, provider, nil)

	// Seed older session history that must be archived by the handoff and must
	// not remain in the clean continuation context.
	for i := 0; i < 3; i++ {
		eng.Tree.Append("user", fmt.Sprintf("OLD_PRE_HANDOFF_HISTORY %d %s", i, strings.Repeat("历史细节 ", 30)), "", 0)
		eng.Tree.Append("assistant", fmt.Sprintf("OLD_PRE_HANDOFF_HISTORY reply %d", i), "", 0)
	}
	if err := eng.SyncMemoryFromTree(context.Background()); err != nil {
		t.Fatal(err)
	}

	var thoughts strings.Builder
	var toolNames []string
	out, err := eng.RunTurn(context.Background(), goal, nil, nil, func(s string) {
		thoughts.WriteString(s)
	}, func(kind, detail string) {
		if kind == "call" {
			toolNames = append(toolNames, detail)
		}
	})
	if err != nil {
		t.Fatalf("RunTurn should complete after lossless handoff, got %v", err)
	}
	if out == nil {
		t.Fatal("nil TurnOutput")
	}
	if !strings.Contains(out.Answer, "任务完成") {
		t.Fatalf("answer = %q, want continuation final answer", out.Answer)
	}
	if out.ToolCalls != 5 {
		t.Fatalf("TurnOutput.ToolCalls = %d, want 5 cumulative tool calls", out.ToolCalls)
	}
	if len(toolNames) < 5 {
		t.Fatalf("observed tool calls = %v, want at least 5", toolNames)
	}
	for i := 1; i <= 5; i++ {
		path := filepath.Join(cwd, fmt.Sprintf("handoff-%d.txt", i))
		if data, rerr := os.ReadFile(path); rerr != nil || !strings.Contains(string(data), fmt.Sprintf("tool call %d", i)) {
			t.Fatalf("tool side effect %s missing: data=%q err=%v", path, string(data), rerr)
		}
	}
	if !strings.Contains(thoughts.String(), "上下文交接") || !strings.Contains(thoughts.String(), "1/2") {
		t.Fatalf("missing handoff notice: %q", thoughts.String())
	}

	streams, streamCalls, toolCalls := provider.snapshot()
	if streamCalls != 7 {
		t.Fatalf("stream calls = %d, want 7 (5 tool rounds + overflow + continuation)", streamCalls)
	}
	if toolCalls != 5 {
		t.Fatalf("tool executions = %d, want 5 (no replay after handoff)", toolCalls)
	}
	if len(streams) != 7 {
		t.Fatalf("captured stream requests = %d, want 7", len(streams))
	}
	if !containsMessageContent(streams[0], "OLD_PRE_HANDOFF_HISTORY") {
		t.Fatal("precondition: seeded history should be visible before handoff")
	}

	// The continuation request must be clean: no raw tool-role history, no old
	// archived turns, but the structured checkpoint summary and continuation
	// instructions are present.
	contReq := streams[6]
	if hasToolRole(contReq) {
		t.Fatalf("continuation request still carries tool-role messages (not a clean context)")
	}
	if containsMessageContent(contReq, "OLD_PRE_HANDOFF_HISTORY") {
		t.Fatalf("continuation request leaked archived history")
	}
	for _, want := range []string{
		handoffSummaryTag,
		"## 原始目标",
		goal,
		"## 已修改文件清单",
		"handoff-1.txt",
		"handoff-5.txt",
		"## 已确认事实",
		"write_file",
		"成功",
		"## 剩余步骤",
		handoffContinuationTag,
	} {
		if !containsMessageContent(contReq, want) {
			t.Fatalf("continuation request missing %q:\n%s", want, dumpMessages(contReq))
		}
	}

	// Tree state reflects the clean summary handoff, not the aborted attempt.
	path := eng.Tree.ActiveContextPath()
	if len(path) != 3 {
		t.Fatalf("active context path nodes = %d, want 3 (summary + continuation + answer): %v", len(path), nodeRoles(path))
	}
	if path[0].Role != "summary" {
		t.Fatalf("path[0].Role = %q, want summary", path[0].Role)
	}
	for _, want := range []string{"## 原始目标", "## 已修改文件清单", "handoff-3.txt", "## 已确认事实", "## 剩余步骤"} {
		if !strings.Contains(path[0].Content, want) {
			t.Fatalf("handoff summary missing %q:\n%s", want, path[0].Content)
		}
	}
	if strings.Contains(path[0].Content, "OLD_PRE_HANDOFF_HISTORY") {
		t.Fatalf("handoff summary leaked archived history:\n%s", path[0].Content)
	}
	if path[1].Role != "user" || !strings.Contains(path[1].Content, handoffContinuationTag) {
		t.Fatalf("path[1] should be the handoff continuation prompt, got role=%q content=%.120s", path[1].Role, path[1].Content)
	}
	if path[2].Role != "assistant" || !strings.Contains(path[2].Content, "任务完成") {
		t.Fatalf("path[2] should be the final answer, got %+v", path[2])
	}
}

// TestRunTurnRedlineTriggersHandoffAt90Percent proves the proactive >90%
// context-window redline path: after one tool result pushes the next request
// over 90% of the configured window, the loop hands off before the provider is
// called and continues in a clean context.
func TestRunTurnRedlineTriggersHandoffAt90Percent(t *testing.T) {
	provider := &handoffTestProvider{
		onStream: func(call int) (string, string) {
			if call >= 2 {
				return "redline handoff done", ""
			}
			return "reading large file", ""
		},
		onCallTools: func(call int) *synth.ToolCallResponse {
			if call == 1 {
				return readFileResponse(call, "big.txt")
			}
			return &synth.ToolCallResponse{}
		},
	}
	eng, cwd := newHandoffTestEngine(t, provider, func(cfg *config.Config) {
		cfg.ContextLength = 1200
	})
	if err := os.WriteFile(filepath.Join(cwd, "big.txt"), []byte(strings.Repeat("large tool output ", 500)), 0o644); err != nil {
		t.Fatal(err)
	}

	var thoughts strings.Builder
	out, err := eng.RunTurn(context.Background(), "读取大文件摘要", nil, nil, func(s string) {
		thoughts.WriteString(s)
	}, nil)
	if err != nil {
		t.Fatalf("RunTurn should recover from 90%% redline via handoff: %v", err)
	}
	if !strings.Contains(out.Answer, "redline handoff done") {
		t.Fatalf("answer = %q", out.Answer)
	}
	if out.ToolCalls != 1 {
		t.Fatalf("ToolCalls = %d, want 1", out.ToolCalls)
	}
	if !strings.Contains(thoughts.String(), "上下文交接") {
		t.Fatalf("missing handoff notice: %q", thoughts.String())
	}
	streams, streamCalls, toolCalls := provider.snapshot()
	if streamCalls != 2 {
		t.Fatalf("stream calls = %d, want 2 (initial + continuation; redline request never reached provider)", streamCalls)
	}
	if toolCalls != 1 {
		t.Fatalf("tool calls = %d, want 1", toolCalls)
	}
	if len(streams) != 2 {
		t.Fatalf("captured streams = %d, want 2", len(streams))
	}
	contReq := streams[1]
	for _, want := range []string{handoffSummaryTag, "## 原始目标", "## 已修改文件清单", "## 已确认事实", "## 剩余步骤", handoffContinuationTag} {
		if !containsMessageContent(contReq, want) {
			t.Fatalf("continuation request missing %q:\n%s", want, dumpMessages(contReq))
		}
	}
	if hasToolRole(contReq) {
		t.Fatal("continuation request after redline handoff should not contain raw tool messages")
	}
	path := eng.Tree.ActiveContextPath()
	if len(path) == 0 || path[0].Role != "summary" {
		t.Fatalf("expected summary checkpoint at path head, got %v", nodeRoles(path))
	}
}

// TestRunTurnHandoffBudgetStopsAfterTwoHandoffs enforces the per-turn handoff
// cap: after two successful handoffs, a third mid-turn overflow surfaces as an
// error instead of handing off indefinitely.
func TestRunTurnHandoffBudgetStopsAfterTwoHandoffs(t *testing.T) {
	provider := &handoffTestProvider{
		onStream: func(call int) (string, string) {
			if call%2 == 0 {
				return "", "provider stream HTTP 413: context_length_exceeded"
			}
			return "working step", ""
		},
		onCallTools: func(call int) *synth.ToolCallResponse {
			return writeFileResponse(call)
		},
	}
	eng, _ := newHandoffTestEngine(t, provider, nil)

	var thoughts strings.Builder
	out, err := eng.RunTurn(context.Background(), "持续超限任务", nil, nil, func(s string) {
		thoughts.WriteString(s)
	}, nil)
	if err == nil {
		t.Fatal("expected third overflow to surface as an error once handoff budget is exhausted")
	}
	if out == nil || !out.Truncated {
		t.Fatalf("expected truncated TurnOutput on exhausted handoffs, got %+v", out)
	}
	if got := strings.Count(thoughts.String(), "上下文交接"); got != maxTurnHandoffs {
		t.Fatalf("handoff notices = %d, want %d; thoughts=%q", got, maxTurnHandoffs, thoughts.String())
	}
	_, streamCalls, toolCalls := provider.snapshot()
	if streamCalls != 6 {
		t.Fatalf("stream calls = %d, want 6 (3 attempts x 2 streams)", streamCalls)
	}
	if toolCalls != 3 {
		t.Fatalf("tool calls = %d, want 3 (one per attempt, no replay)", toolCalls)
	}
}

func dumpMessages(messages []synth.ChatMessage) string {
	var b strings.Builder
	for i, m := range messages {
		fmt.Fprintf(&b, "[%d] %s: %.200s\n", i, m.Role, m.Content)
	}
	return b.String()
}

func nodeRoles(nodes []*session.Node) []string {
	roles := make([]string, 0, len(nodes))
	for _, n := range nodes {
		roles = append(roles, n.Role)
	}
	return roles
}
