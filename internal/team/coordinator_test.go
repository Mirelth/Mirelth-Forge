package team

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

type scriptedTool struct {
	name   string
	params json.RawMessage
	run    func(ctx context.Context, args map[string]any) (*synth.ToolResult, error)
}

func (t scriptedTool) Name() string        { return t.name }
func (t scriptedTool) Description() string { return t.name }
func (t scriptedTool) Parameters() json.RawMessage {
	if t.params != nil {
		return t.params
	}
	return json.RawMessage(`{"type":"object"}`)
}
func (t scriptedTool) Execute(ctx context.Context, raw json.RawMessage) (*synth.ToolResult, error) {
	args := map[string]any{}
	if len(strings.TrimSpace(string(raw))) > 0 {
		_ = json.Unmarshal(raw, &args)
	}
	if t.run != nil {
		return t.run(ctx, args)
	}
	return synth.NewToolResult(t.name + " result"), nil
}

// guardedScriptedTool mimics a guarded tool that exposes the same
// ParallelReadOnlyAllowed redline method as tools.guardedTool.
type guardedScriptedTool struct {
	scriptedTool
	readOnly bool
}

func (g guardedScriptedTool) ParallelReadOnlyAllowed(json.RawMessage) bool { return g.readOnly }

// ParallelReadOnlyForTest exposes the coordinator's parallel classifier to the
// external guarded-tool test package (which imports internal/tools).
func ParallelReadOnlyForTest(c *Coordinator, tool synth.Tool, raw json.RawMessage) bool {
	if c == nil {
		c = &Coordinator{}
	}
	return c.parallelReadOnlyAllowed(tool, raw)
}

type concurrencyTracker struct {
	mu        sync.Mutex
	active    int
	maxActive int
}

func (c *concurrencyTracker) enter() {
	c.mu.Lock()
	c.active++
	if c.active > c.maxActive {
		c.maxActive = c.active
	}
	c.mu.Unlock()
}

func (c *concurrencyTracker) leave() {
	c.mu.Lock()
	c.active--
	c.mu.Unlock()
}

func (c *concurrencyTracker) peak() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.maxActive
}

type parallelScriptedProvider struct {
	mu               sync.Mutex
	callNames        []string
	toolCalls        int
	recordedMessages [][]synth.ChatMessage
}

func (p *parallelScriptedProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "ok"}, nil
}
func (p *parallelScriptedProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "parallel-fake", SupportsTools: true}
}

func (p *parallelScriptedProvider) Stream(_ context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	hasToolResults := false
	for _, m := range req.Messages {
		if m.Role == "tool" {
			hasToolResults = true
			break
		}
	}
	ch := make(chan synth.Chunk, 2)
	if hasToolResults {
		ch <- synth.Chunk{Content: "all done"}
	}
	ch <- synth.Chunk{Done: true}
	close(ch)
	return ch, nil
}

func (p *parallelScriptedProvider) CallTools(_ context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.toolCalls++
	cp := append([]synth.ChatMessage(nil), req.Messages...)
	p.recordedMessages = append(p.recordedMessages, cp)
	lastRole := ""
	if len(req.Messages) > 0 {
		lastRole = req.Messages[len(req.Messages)-1].Role
	}
	if lastRole != "user" {
		return &synth.ToolCallResponse{}, nil
	}
	calls := make([]synth.FunctionCall, 0, len(p.callNames))
	for i, name := range p.callNames {
		calls = append(calls, synth.FunctionCall{
			ID:        fmt.Sprintf("c-%d", i),
			Name:      name,
			Arguments: fmt.Sprintf(`{"path":"f%d"}`, i),
		})
	}
	return &synth.ToolCallResponse{ToolCalls: calls}, nil
}

func TestSubagentNativeLoopRunsReadOnlyToolsConcurrently(t *testing.T) {
	tracker := &concurrencyTracker{}
	delay := map[string]time.Duration{"read_a": 80 * time.Millisecond, "read_b": 15 * time.Millisecond, "read_c": 40 * time.Millisecond}
	makeTools := func() []synth.Tool {
		var out []synth.Tool
		for _, name := range []string{"read_a", "read_b", "read_c"} {
			name := name
			d := delay[name]
			out = append(out, guardedScriptedTool{readOnly: true, scriptedTool: scriptedTool{name: name, run: func(ctx context.Context, _ map[string]any) (*synth.ToolResult, error) {
				tracker.enter()
				defer tracker.leave()
				select {
				case <-time.After(d):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return synth.NewToolResult(name + "-result"), nil
			}}})
		}
		return out
	}
	provider := &parallelScriptedProvider{callNames: []string{"read_a", "read_b", "read_c"}}
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild, Yes: true})
	coord := &Coordinator{
		Cfg:        cfg,
		Provider:   provider,
		Board:      NewBoard(),
		BuildTools: func(string, bool) []synth.Tool { return makeTools() },
	}
	res, err := coord.DispatchSubagents(context.Background(), "explore", []SubagentTask{{
		Name: "explorer-1", Role: "explorer", Task: "定位核心代码",
	}}, false)
	if err != nil || len(res) != 1 || res[0].Err != nil {
		t.Fatalf("DispatchSubagents failed: res=%+v err=%v", res, err)
	}
	if strings.TrimSpace(res[0].Output) != "all done" {
		t.Fatalf("unexpected output: %q", res[0].Output)
	}
	if peak := tracker.peak(); peak < 2 {
		t.Fatalf("read-only tool batch did not run concurrently, peak=%d", peak)
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	if len(provider.recordedMessages) < 2 {
		t.Fatalf("expected at least 2 CallTools rounds, got %d", len(provider.recordedMessages))
	}
	var toolResults []string
	for _, m := range provider.recordedMessages[1] {
		if m.Role == "tool" {
			toolResults = append(toolResults, m.Content)
		}
	}
	want := []string{"read_a-result", "read_b-result", "read_c-result"}
	if len(toolResults) != len(want) {
		t.Fatalf("tool results = %v, want %v", toolResults, want)
	}
	for i := range want {
		if toolResults[i] != want[i] {
			t.Fatalf("tool result order = %v, want %v", toolResults, want)
		}
	}
}

func TestSubagentNativeLoopKeepsMutatingCallsSerial(t *testing.T) {
	tracker := &concurrencyTracker{}
	makeTools := func() []synth.Tool {
		return []synth.Tool{
			guardedScriptedTool{readOnly: true, scriptedTool: scriptedTool{name: "read_file", run: func(context.Context, map[string]any) (*synth.ToolResult, error) {
				tracker.enter()
				defer tracker.leave()
				time.Sleep(40 * time.Millisecond)
				return synth.NewToolResult("read_file result"), nil
			}}},
			guardedScriptedTool{readOnly: false, scriptedTool: scriptedTool{name: "edit_file", run: func(context.Context, map[string]any) (*synth.ToolResult, error) {
				tracker.enter()
				defer tracker.leave()
				time.Sleep(40 * time.Millisecond)
				return synth.NewToolResult("edit_file result"), nil
			}}},
		}
	}
	provider := &parallelScriptedProvider{callNames: []string{"read_file", "edit_file"}}
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild, Yes: true})
	noWT := false
	coord := &Coordinator{
		Cfg:        cfg,
		Provider:   provider,
		Board:      NewBoard(),
		BuildTools: func(string, bool) []synth.Tool { return makeTools() },
	}
	res, err := coord.DispatchSubagents(context.Background(), "edit", []SubagentTask{{
		Name: "coder-1", Role: "coder", Task: "改代码", Worktree: &noWT,
	}}, false)
	if err != nil || len(res) != 1 || res[0].Err != nil {
		t.Fatalf("DispatchSubagents failed: res=%+v err=%v", res, err)
	}
	if peak := tracker.peak(); peak != 1 {
		t.Fatalf("mutating calls must stay serial, peak=%d", peak)
	}
}

func TestSubagentNativeLoopSerializesUnderApprovalAll(t *testing.T) {
	tracker := &concurrencyTracker{}
	makeTools := func() []synth.Tool {
		return []synth.Tool{
			guardedScriptedTool{readOnly: true, scriptedTool: scriptedTool{name: "read_a", run: func(context.Context, map[string]any) (*synth.ToolResult, error) {
				tracker.enter()
				defer tracker.leave()
				time.Sleep(30 * time.Millisecond)
				return synth.NewToolResult("read_a result"), nil
			}}},
			guardedScriptedTool{readOnly: true, scriptedTool: scriptedTool{name: "read_b", run: func(context.Context, map[string]any) (*synth.ToolResult, error) {
				tracker.enter()
				defer tracker.leave()
				time.Sleep(30 * time.Millisecond)
				return synth.NewToolResult("read_b result"), nil
			}}},
		}
	}
	provider := &parallelScriptedProvider{callNames: []string{"read_a", "read_b"}}
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild, Yes: true})
	cfg.Approval = config.ApprovalAll
	coord := &Coordinator{
		Cfg:        cfg,
		Provider:   provider,
		Board:      NewBoard(),
		BuildTools: func(string, bool) []synth.Tool { return makeTools() },
	}
	res, err := coord.DispatchSubagents(context.Background(), "explore", []SubagentTask{{
		Name: "explorer-1", Role: "explorer", Task: "定位核心代码",
	}}, false)
	if err != nil || len(res) != 1 || res[0].Err != nil {
		t.Fatalf("DispatchSubagents failed: res=%+v err=%v", res, err)
	}
	if peak := tracker.peak(); peak != 1 {
		t.Fatalf("ApprovalAll must keep tool calls serial, peak=%d", peak)
	}
}

func TestSubagentNativeLoopTreatsUnguardedToolsSerial(t *testing.T) {
	tracker := &concurrencyTracker{}
	makeTools := func() []synth.Tool {
		return []synth.Tool{
			scriptedTool{name: "read_a", run: func(context.Context, map[string]any) (*synth.ToolResult, error) {
				tracker.enter()
				defer tracker.leave()
				time.Sleep(30 * time.Millisecond)
				return synth.NewToolResult("read_a result"), nil
			}},
			scriptedTool{name: "read_b", run: func(context.Context, map[string]any) (*synth.ToolResult, error) {
				tracker.enter()
				defer tracker.leave()
				time.Sleep(30 * time.Millisecond)
				return synth.NewToolResult("read_b result"), nil
			}},
		}
	}
	provider := &parallelScriptedProvider{callNames: []string{"read_a", "read_b"}}
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild, Yes: true})
	coord := &Coordinator{
		Cfg:        cfg,
		Provider:   provider,
		Board:      NewBoard(),
		BuildTools: func(string, bool) []synth.Tool { return makeTools() },
	}
	res, err := coord.DispatchSubagents(context.Background(), "explore", []SubagentTask{{
		Name: "explorer-1", Role: "explorer", Task: "定位核心代码",
	}}, false)
	if err != nil || len(res) != 1 || res[0].Err != nil {
		t.Fatalf("DispatchSubagents failed: res=%+v err=%v", res, err)
	}
	if peak := tracker.peak(); peak != 1 {
		t.Fatalf("unguarded tools must stay serial, peak=%d", peak)
	}
}

func TestParallelClassifierUnwrapsSteeringWrapper(t *testing.T) {
	c := &Coordinator{}
	board := NewBoard()
	ro := steeringTool{inner: guardedScriptedTool{readOnly: true, scriptedTool: scriptedTool{name: "read_a"}}, board: board, workerID: "w"}
	rw := steeringTool{inner: guardedScriptedTool{readOnly: false, scriptedTool: scriptedTool{name: "edit_file"}}, board: board, workerID: "w"}
	if !c.parallelReadOnlyAllowed(ro, json.RawMessage(`{}`)) {
		t.Fatalf("guarded read-only tool wrapped in steeringTool should be parallel-safe")
	}
	if c.parallelReadOnlyAllowed(rw, json.RawMessage(`{}`)) {
		t.Fatalf("guarded mutating tool wrapped in steeringTool must stay serial")
	}
	if c.parallelReadOnlyAllowed(scriptedTool{name: "read_a"}, json.RawMessage(`{}`)) {
		t.Fatalf("unguarded tool must stay serial")
	}
}

type recordingTurnStreamer struct {
	mu   sync.Mutex
	reqs []*TurnStreamRequest
}

func (r *recordingTurnStreamer) StreamTurn(_ context.Context, req *TurnStreamRequest) (<-chan TurnStreamEvent, error) {
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	r.mu.Unlock()
	ch := make(chan TurnStreamEvent, 2)
	ch <- TurnStreamEvent{TextDelta: "native stream output"}
	ch <- TurnStreamEvent{Done: true}
	close(ch)
	return ch, nil
}

func TestSubagentsUsePluggableNativeTurnStreamer(t *testing.T) {
	rec := &recordingTurnStreamer{}
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModePlan, Yes: true})
	coord := &Coordinator{
		Cfg:   cfg,
		Board: NewBoard(),
		TurnStreamer: func(synth.Provider) NativeTurnStreamer {
			return rec
		},
	}
	res, err := coord.DispatchSubagents(context.Background(), "explore", []SubagentTask{{
		Name: "explorer-1", Role: "explorer", Task: "find x",
	}}, false)
	if err != nil || len(res) != 1 || res[0].Err != nil {
		t.Fatalf("DispatchSubagents failed: res=%+v err=%v", res, err)
	}
	if res[0].Output != "native stream output" {
		t.Fatalf("unexpected output %q", res[0].Output)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.reqs) != 1 {
		t.Fatalf("expected 1 native round, got %d", len(rec.reqs))
	}
	req := rec.reqs[0]
	if req.Model != cfg.Model || len(req.Messages) < 2 || req.Messages[0].Role != "system" || !strings.Contains(req.Messages[1].Content, "find x") {
		t.Fatalf("unexpected turn request: %+v", req)
	}
}

type configNativeOnlyProvider struct {
	t           *testing.T
	mu          sync.Mutex
	turnCalls   int
	legacyCalls int
}

func (p *configNativeOnlyProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "config-native-only", SupportsTools: true}
}

func (p *configNativeOnlyProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	p.mu.Lock()
	p.legacyCalls++
	p.mu.Unlock()
	p.t.Errorf("unexpected legacy Complete call on config.NativeToolStreamer provider")
	return nil, fmt.Errorf("unexpected legacy Complete call")
}

func (p *configNativeOnlyProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	p.mu.Lock()
	p.legacyCalls++
	p.mu.Unlock()
	p.t.Errorf("unexpected legacy Stream call on config.NativeToolStreamer provider")
	return nil, fmt.Errorf("unexpected legacy Stream call")
}

func (p *configNativeOnlyProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.mu.Lock()
	p.legacyCalls++
	p.mu.Unlock()
	p.t.Errorf("unexpected legacy CallTools call on config.NativeToolStreamer provider")
	return nil, fmt.Errorf("unexpected legacy CallTools call")
}

func (p *configNativeOnlyProvider) StreamTurn(_ context.Context, _ *config.TurnStreamRequest) (<-chan config.TurnStreamEvent, error) {
	p.mu.Lock()
	p.turnCalls++
	round := p.turnCalls
	p.mu.Unlock()

	ch := make(chan config.TurnStreamEvent, 3)
	if round == 1 {
		ch <- config.TurnStreamEvent{
			ToolCalls: []synth.FunctionCall{{ID: "tc-1", Name: "read_a", Arguments: `{}`}},
			Usage:     &synth.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
			Done:      true,
		}
	} else {
		ch <- config.TurnStreamEvent{TextDelta: "done via config StreamTurn"}
		ch <- config.TurnStreamEvent{
			Usage: &synth.Usage{PromptTokens: 20, CompletionTokens: 8, TotalTokens: 28},
			Done:  true,
		}
	}
	close(ch)
	return ch, nil
}

func TestSubagentUsesConfigNativeToolStreamerByDefault(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModePlan, Yes: true})
	prov := &configNativeOnlyProvider{t: t}
	coord := &Coordinator{
		Cfg:      cfg,
		Provider: prov,
		Board:    NewBoard(),
		BuildTools: func(_ string, _ bool) []synth.Tool {
			return []synth.Tool{scriptedTool{
				name: "read_a",
				run: func(context.Context, map[string]any) (*synth.ToolResult, error) {
					return synth.NewToolResult("tool-a-ok"), nil
				},
			}}
		},
	}
	res, err := coord.DispatchSubagents(context.Background(), "explore", []SubagentTask{{
		Name: "explorer-native", Role: "explorer", Task: "inspect a",
	}}, false)
	if err != nil || len(res) != 1 || res[0].Err != nil {
		t.Fatalf("DispatchSubagents failed: res=%+v err=%v", res, err)
	}
	if res[0].Output != "done via config StreamTurn" {
		t.Fatalf("unexpected output %q", res[0].Output)
	}
	prov.mu.Lock()
	defer prov.mu.Unlock()
	if prov.turnCalls != 2 {
		t.Fatalf("expected 2 StreamTurn rounds, got %d", prov.turnCalls)
	}
	if prov.legacyCalls != 0 {
		t.Fatalf("expected 0 legacy calls, got %d", prov.legacyCalls)
	}
}

type scriptedRetryProvider struct {
	mu             sync.Mutex
	streamCalls    int
	toolCalls      int
	userMessages   []string
	onUserToolCall func(messages []synth.ChatMessage)
}

func (p *scriptedRetryProvider) setOnUserToolCall(fn func([]synth.ChatMessage)) {
	p.mu.Lock()
	p.onUserToolCall = fn
	p.mu.Unlock()
}

func (p *scriptedRetryProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "ok"}, nil
}
func (p *scriptedRetryProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "retry-fake", SupportsTools: true}
}

func messagesContain(messages []synth.ChatMessage, needle string) bool {
	for _, m := range messages {
		if strings.Contains(m.Content, needle) {
			return true
		}
	}
	return false
}

func assistantCalledTools(messages []synth.ChatMessage) bool {
	for _, m := range messages {
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			return true
		}
	}
	return false
}

func (p *scriptedRetryProvider) record(messages []synth.ChatMessage) {
	for _, m := range messages {
		if m.Role == "user" {
			p.userMessages = append(p.userMessages, m.Content)
		}
	}
}

func (p *scriptedRetryProvider) Stream(_ context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	p.mu.Lock()
	p.streamCalls++
	p.record(req.Messages)
	retry := messagesContain(req.Messages, "<previous-worker-context")
	round2 := assistantCalledTools(req.Messages)
	p.mu.Unlock()
	ch := make(chan synth.Chunk, 4)
	go func() {
		defer close(ch)
		if !round2 {
			ch <- synth.Chunk{Done: true}
			return
		}
		if retry {
			ch <- synth.Chunk{Content: "retry finished"}
			ch <- synth.Chunk{Done: true}
			return
		}
		ch <- synth.Chunk{Content: "partial progress"}
		ch <- synth.Chunk{Error: "simulated failure"}
	}()
	return ch, nil
}

func (p *scriptedRetryProvider) CallTools(ctx context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.toolCalls++
	p.record(req.Messages)
	lastRole := ""
	if len(req.Messages) > 0 {
		lastRole = req.Messages[len(req.Messages)-1].Role
	}
	callID := p.toolCalls
	retry := messagesContain(req.Messages, "<previous-worker-context")
	hook := p.onUserToolCall
	p.mu.Unlock()
	if lastRole != "user" {
		return &synth.ToolCallResponse{}, nil
	}
	if hook != nil {
		hook(req.Messages)
	}
	content := "part1\n"
	if retry {
		content = "part2\n"
	}
	return &synth.ToolCallResponse{ToolCalls: []synth.FunctionCall{{
		ID:        fmt.Sprintf("call-%d", callID),
		Name:      "edit_file",
		Arguments: fmt.Sprintf(`{"path":"note.txt","content":%q}`, content),
	}}}, nil
}

func (p *scriptedRetryProvider) snapshotUserMessages() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.userMessages...)
}

func TestWritableSubagentFailureSavesCheckpointAndRetryResumesInPlace(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "hello.txt"), "hello\n")
	commitAll(t, repo, "init")

	provider := &scriptedRetryProvider{}
	var targetMu sync.Mutex
	var targetCwds []string
	buildTools := func(targetCwd string, readOnly bool) []synth.Tool {
		targetMu.Lock()
		targetCwds = append(targetCwds, targetCwd)
		targetMu.Unlock()
		if readOnly {
			return nil
		}
		return []synth.Tool{scriptedTool{name: "edit_file", run: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			rel, _ := args["path"].(string)
			content, _ := args["content"].(string)
			if rel == "" {
				return synth.NewToolErrorResult("missing path"), nil
			}
			full := filepath.Join(targetCwd, rel)
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			f, err := os.OpenFile(full, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			defer f.Close()
			if _, err := f.WriteString(content); err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult("wrote " + rel), nil
		}}}
	}

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: repo, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	coord := &Coordinator{
		Cfg:        cfg,
		Provider:   provider,
		Board:      NewBoard(),
		BuildTools: buildTools,
		AutoGate:   true,
		Gate:       GateOptions{VerifyCommands: []string{"git diff --check"}, Timeout: time.Minute},
		Reviewer: func(context.Context, string) (string, error) {
			return "CONFIDENCE: 0.95\n改动符合要求。\nVERDICT: PASS", nil
		},
	}

	results, err := coord.DispatchSubagents(context.Background(), "实现功能", []SubagentTask{{
		Name: "coder-1", Role: "coder", Task: "创建 note.txt",
	}}, false)
	if err != nil || len(results) != 1 {
		t.Fatalf("DispatchSubagents: res=%+v err=%v", results, err)
	}
	first := results[0]
	if first.Err == nil {
		t.Fatalf("expected first attempt to fail")
	}
	if first.WorktreePath == "" || first.Branch == "" || first.ResumeID == "" || first.MissionID == "" {
		t.Fatalf("failure result missing checkpoint metadata: %+v", first)
	}

	// The worktree must be preserved with the change made before the failure.
	if st, statErr := os.Stat(first.WorktreePath); statErr != nil || !st.IsDir() {
		t.Fatalf("failed writable subagent worktree was not preserved: %v", statErr)
	}
	raw, rerr := os.ReadFile(filepath.Join(first.WorktreePath, "note.txt"))
	if norm := strings.ReplaceAll(string(raw), "\r\n", "\n"); rerr != nil || norm != "part1\n" {
		t.Fatalf("worktree change was lost: content=%q err=%v", string(raw), rerr)
	}

	store := NewMissionStore(dataDir)
	rec, lerr := store.Load(first.MissionID)
	if lerr != nil || rec == nil {
		t.Fatalf("mission record not saved: %v", lerr)
	}
	if rec.Status != MissionFailed || rec.CheckpointState != MissionCheckpointFailed {
		t.Fatalf("unexpected mission state: %+v", rec)
	}
	if rec.ResumeID != first.ResumeID || !strings.HasSuffix(rec.ResumeID, "-a1") {
		t.Fatalf("unexpected ResumeID: %q (result %q)", rec.ResumeID, first.ResumeID)
	}
	if rec.Attempts != 1 || rec.Task != "创建 note.txt" || !strings.Contains(rec.PartialOutput, "partial progress") {
		t.Fatalf("checkpoint payload incomplete: %+v", rec)
	}
	if rec.WorktreePath != first.WorktreePath || rec.Branch != first.Branch {
		t.Fatalf("checkpoint worktree/branch mismatch: %+v", rec)
	}
	if len(rec.ChangedFiles) != 1 || rec.ChangedFiles[0] != "note.txt" {
		t.Fatalf("checkpoint changed files = %v, want [note.txt]", rec.ChangedFiles)
	}
	if !rec.Retryable() {
		t.Fatalf("failed worktree mission should be retryable")
	}

	// Crash durability: while retry is in flight the previous checkpoint,
	// ResumeID, partial output and error must remain persisted so a hard
	// interruption cannot turn the record into a non-retryable running state.
	retryStarted := make(chan struct{})
	retryRelease := make(chan struct{})
	provider.setOnUserToolCall(func(messages []synth.ChatMessage) {
		if !messagesContain(messages, "<previous-worker-context") {
			return
		}
		close(retryStarted)
		<-retryRelease
	})
	type retryOutcome struct {
		res SubagentResult
		err error
	}
	retryDone := make(chan retryOutcome, 1)
	go func() {
		r, e := coord.RetryWorker(context.Background(), "coder-1")
		retryDone <- retryOutcome{res: r, err: e}
	}()
	select {
	case <-retryStarted:
	case <-time.After(5 * time.Second):
		t.Fatalf("retry did not start")
	}
	inflight, ierr := store.Load(rec.ID)
	if ierr != nil || inflight == nil {
		t.Fatalf("load in-flight mission: %v", ierr)
	}
	if inflight.Status != MissionRunning {
		t.Fatalf("in-flight retry status = %q, want %q", inflight.Status, MissionRunning)
	}
	if inflight.CheckpointState != rec.CheckpointState || inflight.ResumeID != rec.ResumeID {
		t.Fatalf("retry erased checkpoint/ResumeID before success: %+v", inflight)
	}
	if inflight.PartialOutput == "" || inflight.Error == "" {
		t.Fatalf("retry erased partial output/error before success: %+v", inflight)
	}
	if inflight.WorktreePath != first.WorktreePath {
		t.Fatalf("in-flight retry lost worktree path: %+v", inflight)
	}
	if rawMid, merr := os.ReadFile(filepath.Join(first.WorktreePath, "note.txt")); merr != nil || strings.ReplaceAll(string(rawMid), "\r\n", "\n") != "part1\n" {
		t.Fatalf("in-flight retry lost preserved worktree changes: %q err=%v", string(rawMid), merr)
	}
	if !inflight.Retryable() {
		t.Fatalf("stale running record with retained checkpoint must stay retryable: %+v", inflight)
	}
	close(retryRelease)
	retryRes := <-retryDone
	if retryRes.err != nil {
		t.Fatalf("RetryWorker: %v", retryRes.err)
	}
	retried := retryRes.res
	if retried.Err != nil {
		t.Fatalf("retried worker failed: %v", retried.Err)
	}
	if retried.MissionID != rec.ID || retried.MergeStatus != MissionMerged || retried.ReviewStatus != ReviewPassed {
		t.Fatalf("unexpected retry result: %+v", retried)
	}
	if !strings.Contains(retried.Output, "retry finished") {
		t.Fatalf("unexpected retry output: %q", retried.Output)
	}
	mainRaw, merr := os.ReadFile(filepath.Join(repo, "note.txt"))
	if norm := strings.ReplaceAll(string(mainRaw), "\r\n", "\n"); merr != nil || norm != "part1\npart2\n" {
		t.Fatalf("existing worktree change was not preserved across retry+merge: %q err=%v", string(mainRaw), merr)
	}

	targetMu.Lock()
	targets := append([]string(nil), targetCwds...)
	targetMu.Unlock()
	if len(targets) < 2 || targets[0] != first.WorktreePath || targets[1] != first.WorktreePath {
		t.Fatalf("retry did not run in the preserved worktree: targets=%v want=%s", targets, first.WorktreePath)
	}

	userMsgs := provider.snapshotUserMessages()
	foundResume := false
	for _, msg := range userMsgs {
		if strings.Contains(msg, "<previous-worker-context") &&
			strings.Contains(msg, rec.ResumeID) &&
			strings.Contains(msg, "partial progress") &&
			strings.Contains(msg, first.WorktreePath) {
			foundResume = true
		}
	}
	if !foundResume {
		t.Fatalf("retry prompt did not carry ResumeID/checkpoint context: %v", userMsgs)
	}

	updated, lerr := store.Load(rec.ID)
	if lerr != nil || updated == nil {
		t.Fatalf("reload mission: %v", lerr)
	}
	if updated.Status != MissionMerged || updated.ReviewStatus != ReviewPassed {
		t.Fatalf("retried mission not finalized as merged: %+v", updated)
	}
	if updated.Attempts != 2 || updated.CheckpointState != "" || updated.ResumeID != rec.ResumeID {
		t.Fatalf("unexpected resumed mission metadata: %+v", updated)
	}
	if updated.PartialOutput != "" || updated.Error != "" {
		t.Fatalf("successful retry should clear partial output/error: %+v", updated)
	}
	if _, statErr := os.Stat(first.WorktreePath); statErr == nil {
		t.Fatalf("merged retry should clean up the worktree")
	}
	if got := gitOutput(t, repo, "rev-parse", "--verify", "refs/heads/"+first.Branch); got == "" {
		t.Fatalf("named branch %s should be retained", first.Branch)
	}
	snap := coord.Board.Snapshot()
	if len(snap.Workers) != 1 || snap.Workers[0].Name != "coder-1" || snap.Workers[0].Status != StatusCompleted {
		t.Fatalf("retry should update the existing board worker, got %+v", snap.Workers)
	}
}

type timeoutProvider struct{}

func (timeoutProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "ok"}, nil
}
func (timeoutProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	return nil, fmt.Errorf("上游超时：%w", context.DeadlineExceeded)
}
func (timeoutProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return &synth.ToolCallResponse{}, nil
}
func (timeoutProvider) Info() synth.ModelInfo { return synth.ModelInfo{Name: "timeout-fake"} }

func TestWritableSubagentTimeoutSavesRetryableCheckpoint(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "hello.txt"), "hello\n")
	commitAll(t, repo, "init")

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: repo, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	coord := &Coordinator{
		Cfg:      cfg,
		Provider: timeoutProvider{},
		Board:    NewBoard(),
		AutoGate: true,
	}
	results, err := coord.DispatchSubagents(context.Background(), "实现功能", []SubagentTask{{
		Name: "coder-timeout", Role: "coder", Task: "创建并测试 note.txt",
	}}, false)
	if err != nil || len(results) != 1 {
		t.Fatalf("DispatchSubagents: res=%+v err=%v", results, err)
	}
	res := results[0]
	if res.Err == nil {
		t.Fatalf("expected timeout failure")
	}
	if res.WorktreePath == "" || res.ResumeID == "" {
		t.Fatalf("timeout result missing checkpoint metadata: %+v", res)
	}
	rec, lerr := NewMissionStore(dataDir).Load(res.MissionID)
	if lerr != nil || rec == nil {
		t.Fatalf("mission record not saved: %v", lerr)
	}
	if rec.Status != MissionFailed || rec.CheckpointState != MissionCheckpointTimeout || !rec.Retryable() {
		t.Fatalf("timeout checkpoint state mismatch: %+v", rec)
	}
	if rec.WorktreePath != res.WorktreePath || rec.Branch != res.Branch || rec.Task != "创建并测试 note.txt" {
		t.Fatalf("timeout checkpoint worktree/task mismatch: %+v", rec)
	}
	if _, statErr := os.Stat(res.WorktreePath); statErr != nil {
		t.Fatalf("timed-out worktree should be preserved: %v", statErr)
	}
}

func TestRetryWorkerRejectsMissingOrNonRetryableMembers(t *testing.T) {
	dataDir := t.TempDir()
	store := NewMissionStore(dataDir)
	if err := store.Save(&MissionRecord{
		ID:           "m-done",
		Worker:       "coder-done",
		Role:         "coder",
		Branch:       "forge/w-1-coder-done",
		WorktreePath: filepath.Join(dataDir, "worktrees", "w-1-coder-done"),
		Status:       MissionMerged,
	}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: dataDir, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	coord := &Coordinator{
		Cfg:      cfg,
		Provider: timeoutProvider{},
		Board:    NewBoard(),
		Missions: store,
	}
	if _, err := coord.RetryWorker(context.Background(), ""); err == nil {
		t.Fatalf("empty member should fail")
	}
	if _, err := coord.RetryWorker(context.Background(), "nobody"); err == nil || !strings.Contains(err.Error(), "未找到") {
		t.Fatalf("unknown member error = %v", err)
	}
	if _, err := coord.RetryWorker(context.Background(), "coder-done"); err == nil || !strings.Contains(err.Error(), "没有可续跑") {
		t.Fatalf("merged member should not be retryable, got %v", err)
	}
}

type staticOutputProvider struct{ text string }

func (p staticOutputProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: p.text}, nil
}
func (p staticOutputProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk, 2)
	ch <- synth.Chunk{Content: p.text}
	ch <- synth.Chunk{Done: true}
	close(ch)
	return ch, nil
}
func (p staticOutputProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return &synth.ToolCallResponse{}, nil
}
func (p staticOutputProvider) Info() synth.ModelInfo { return synth.ModelInfo{Name: "static"} }

type errorTextTurnStreamer struct{ text string }

func (e errorTextTurnStreamer) StreamTurn(context.Context, *TurnStreamRequest) (<-chan TurnStreamEvent, error) {
	ch := make(chan TurnStreamEvent, 1)
	ch <- TurnStreamEvent{Error: e.text, Done: true}
	close(ch)
	return ch, nil
}

func TestSubagentStreamErrorTextClassifiesContextState(t *testing.T) {
	cases := []struct {
		name    string
		errText string
		want    string
	}{
		{"timeout", context.DeadlineExceeded.Error(), MissionCheckpointTimeout},
		{"cancelled", context.Canceled.Error(), MissionCheckpointCancelled},
		{"failed", "upstream crashed", MissionCheckpointFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			repo := filepath.Join(root, "repo")
			dataDir := filepath.Join(root, "data")
			initGitRepo(t, repo)
			writeFile(t, filepath.Join(repo, "hello.txt"), "hello\n")
			commitAll(t, repo, "init")

			cfg := config.Load(config.Overrides{Provider: "demo", Cwd: repo, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
			coord := &Coordinator{
				Cfg:      cfg,
				Provider: timeoutProvider{},
				Board:    NewBoard(),
				AutoGate: true,
				TurnStreamer: func(synth.Provider) NativeTurnStreamer {
					return errorTextTurnStreamer{text: tc.errText}
				},
			}
			results, err := coord.DispatchSubagents(context.Background(), "实现功能", []SubagentTask{{
				Name: "coder-err", Role: "coder", Task: "执行任务",
			}}, false)
			if err != nil || len(results) != 1 || results[0].Err == nil {
				t.Fatalf("expected failed worker, res=%+v err=%v", results, err)
			}
			rec, lerr := NewMissionStore(dataDir).Load(results[0].MissionID)
			if lerr != nil || rec == nil {
				t.Fatalf("mission record not saved: %v", lerr)
			}
			if rec.CheckpointState != tc.want {
				t.Fatalf("checkpoint state = %q, want %q (%+v)", rec.CheckpointState, tc.want, rec)
			}
			if !rec.Retryable() {
				t.Fatalf("failed checkpoint should be retryable: %+v", rec)
			}
		})
	}
}

func TestRetryWorkerRejectsReadOnlyModes(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "hello.txt"), "hello\n")
	commitAll(t, repo, "init")

	wt, err := CreateWorktree(repo, dataDir, "w-1-coder-ro")
	if err != nil || wt == nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	defer func() { _ = wt.CleanupWorktree(true) }()
	writeFile(t, filepath.Join(wt.Path, "note.txt"), "preserved\n")

	store := NewMissionStore(dataDir)
	rec := &MissionRecord{
		ID:              "team-ro-w-1-coder-ro",
		TeamID:          "team-ro",
		Worker:          "coder-ro",
		WorkerID:        "w-1-coder-ro",
		Role:            "coder",
		Goal:            "实现功能",
		Task:            "保留 note.txt",
		Branch:          wt.Branch,
		WorktreePath:    wt.Path,
		Status:          MissionFailed,
		CheckpointState: MissionCheckpointFailed,
		ResumeID:        "team-ro-w-1-coder-ro-a1",
		Attempts:        1,
		PartialOutput:   "partial",
	}
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}

	for _, mode := range []config.Mode{config.ModePlan, config.ModeAsk} {
		cfg := config.Load(config.Overrides{Provider: "demo", Cwd: repo, DataDir: dataDir, Mode: mode, Yes: true})
		board := NewBoard()
		coord := &Coordinator{Cfg: cfg, Provider: timeoutProvider{}, Board: board, Missions: store}
		_, rerr := coord.RetryWorker(context.Background(), "coder-ro")
		if rerr == nil || !strings.Contains(rerr.Error(), "只读") {
			t.Fatalf("mode %s: RetryWorker error = %v, want clear read-only rejection", mode, rerr)
		}
		if snap := board.Snapshot(); len(snap.Workers) != 0 {
			t.Fatalf("mode %s: rejected retry must not start a board worker: %+v", mode, snap.Workers)
		}
		unchanged, lerr := store.Load(rec.ID)
		if lerr != nil || unchanged == nil || unchanged.Status != MissionFailed || unchanged.CheckpointState != rec.CheckpointState || unchanged.ResumeID != rec.ResumeID {
			t.Fatalf("mode %s: rejected retry mutated mission record: %+v err=%v", mode, unchanged, lerr)
		}
	}

	// Even a direct ResumeID dispatch in Plan mode must attach to the preserved
	// worktree (read-only tools) instead of silently running in the main checkout.
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: repo, DataDir: dataDir, Mode: config.ModePlan, Yes: true})
	var targetCwd string
	var sawBuildTools bool
	var readOnly bool
	coord := &Coordinator{
		Cfg:      cfg,
		Provider: staticOutputProvider{text: "done"},
		Board:    NewBoard(),
		Missions: store,
		BuildTools: func(cwd string, ro bool) []synth.Tool {
			sawBuildTools = true
			targetCwd = cwd
			readOnly = ro
			return nil
		},
	}
	res, derr := coord.DispatchSubagents(context.Background(), rec.Goal, []SubagentTask{{
		Name: "coder-ro", Role: "coder", Task: rec.Task, ResumeID: rec.ResumeID,
	}}, true)
	if derr != nil || len(res) != 1 || res[0].Err != nil {
		t.Fatalf("direct plan-mode resume failed: res=%+v err=%v", res, derr)
	}
	if !sawBuildTools || targetCwd != wt.Path {
		t.Fatalf("plan-mode resume ran in %q, want preserved worktree %q", targetCwd, wt.Path)
	}
	if !readOnly {
		t.Fatalf("plan-mode resume must keep tools read-only")
	}
	if _, statErr := os.Stat(wt.Path); statErr != nil {
		t.Fatalf("resumed worktree should not be cleaned up: %v", statErr)
	}
}

func TestRetryWorkerRecoversStaleRunningMission(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "hello.txt"), "hello\n")
	commitAll(t, repo, "init")

	wt, err := CreateWorktree(repo, dataDir, "w-1-coder-crashed")
	if err != nil || wt == nil {
		t.Fatalf("CreateWorktree: %v", err)
	}
	writeFile(t, filepath.Join(wt.Path, "note.txt"), "from before crash\n")

	store := NewMissionStore(dataDir)
	rec := &MissionRecord{
		ID:              "team-stale-w-1-coder-crashed",
		TeamID:          "team-stale",
		Worker:          "coder-crashed",
		WorkerID:        "w-1-coder-crashed",
		Role:            "coder",
		Goal:            "实现功能",
		Task:            "完成任务",
		Branch:          wt.Branch,
		WorktreePath:    wt.Path,
		Status:          MissionRunning, // simulated crash mid-retry
		CheckpointState: MissionCheckpointTimeout,
		ResumeID:        "team-stale-w-1-coder-crashed-a1",
		Attempts:        1,
		PartialOutput:   "half",
	}
	if err := store.Save(rec); err != nil {
		t.Fatal(err)
	}

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: repo, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	coord := &Coordinator{
		Cfg:      cfg,
		Provider: staticOutputProvider{text: "recovered"},
		Board:    NewBoard(),
		Missions: store,
		Gate:     GateOptions{VerifyCommands: []string{"git diff --check"}, Timeout: time.Minute},
		Reviewer: func(context.Context, string) (string, error) {
			return "CONFIDENCE: 0.95\nVERDICT: PASS", nil
		},
	}
	res, rerr := coord.RetryWorker(context.Background(), "coder-crashed")
	if rerr != nil {
		t.Fatalf("stale running mission should be retryable: %v", rerr)
	}
	if res.Err != nil || res.MergeStatus != MissionMerged {
		t.Fatalf("stale running retry did not complete: %+v", res)
	}
	mainRaw, merr := os.ReadFile(filepath.Join(repo, "note.txt"))
	if norm := strings.ReplaceAll(string(mainRaw), "\r\n", "\n"); merr != nil || norm != "from before crash\n" {
		t.Fatalf("preserved worktree change lost: %q err=%v", string(mainRaw), merr)
	}
	updated, lerr := store.Load(rec.ID)
	if lerr != nil || updated == nil || updated.Status != MissionMerged || updated.Attempts != 2 || updated.CheckpointState != "" {
		t.Fatalf("unexpected recovered mission state: %+v err=%v", updated, lerr)
	}
}

func TestSubagentLegacyLoopFallbackWithDemoProvider(t *testing.T) {
	t.Setenv("FORGE_NATIVE_LOOP", "0")
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModePlan, Yes: true})
	coord := &Coordinator{
		Cfg:      cfg,
		Provider: synth.NewDemoProvider(),
		Board:    NewBoard(),
	}
	res, err := coord.DispatchSubagents(context.Background(), "explore", []SubagentTask{{
		Name: "explorer-1", Role: "explorer", Task: "调研缓存架构",
	}}, false)
	if err != nil || len(res) != 1 || res[0].Err != nil {
		t.Fatalf("legacy fallback failed: res=%+v err=%v", res, err)
	}
	if strings.TrimSpace(res[0].Output) == "" {
		t.Fatalf("legacy fallback returned empty output")
	}
}

type inboxTurnStreamer struct {
	mu      sync.Mutex
	round   int
	sawHint bool
}

func (s *inboxTurnStreamer) StreamTurn(_ context.Context, req *TurnStreamRequest) (<-chan TurnStreamEvent, error) {
	s.mu.Lock()
	s.round++
	r := s.round
	for _, m := range req.Messages {
		if m.Role == "user" && strings.Contains(m.Content, "from-coord-ping") {
			s.sawHint = true
		}
	}
	s.mu.Unlock()
	ch := make(chan TurnStreamEvent, 2)
	if r == 1 {
		ch <- TurnStreamEvent{
			ToolCalls: []synth.FunctionCall{{ID: "tm-1", Name: "team_message", Arguments: `{"to":"coordinator","content":"worker-reply-pong"}`}},
			Done:      true,
		}
	} else {
		ch <- TurnStreamEvent{TextDelta: "inbox roundtrip done"}
		ch <- TurnStreamEvent{Done: true}
	}
	close(ch)
	return ch, nil
}

func TestSubagentBidirectionalTeamMessageAndInbox(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModePlan, Yes: true})
	board := NewBoard()
	board.StartRun("run-1", "explore", "inbox test")
	board.AddWorker(WorkerState{ID: "w-inbox", Name: "explorer-inbox", Role: "explorer", Status: StatusQueued})
	if !board.SendDirect("coordinator", "explorer-inbox", "from-coord-ping") {
		t.Fatal("failed to seed worker inbox")
	}
	st := &inboxTurnStreamer{}
	coord := &Coordinator{
		Cfg:      cfg,
		Board:    board,
		Provider: synth.NewDemoProvider(),
		TurnStreamer: func(synth.Provider) NativeTurnStreamer {
			return st
		},
	}
	res, err := coord.DispatchSubagents(context.Background(), "explore", []SubagentTask{{
		Name: "explorer-inbox", Role: "explorer", Task: "reply to coordinator",
	}}, false)
	if err != nil || len(res) != 1 || res[0].Err != nil {
		t.Fatalf("DispatchSubagents failed: res=%+v err=%v", res, err)
	}
	msgs := board.PollInbox("coordinator")
	if len(msgs) != 1 || msgs[0].Content != "worker-reply-pong" {
		t.Fatalf("coordinator inbox = %+v, want worker-reply-pong", msgs)
	}
}
