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
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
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

// TestBuildTurnHandoffSummaryKeepsAllFourSectionsUnderLongObservations covers
// review r1 finding 1: the summary must budget each section before assembly so
// long goals/files/steps and many long tool facts never truncate away
// 「已确认事实」 or 「剩余步骤」, and omitted observations must not claim the
// session archive branch holds their full tool outputs.
func TestBuildTurnHandoffSummaryKeepsAllFourSectionsUnderLongObservations(t *testing.T) {
	todos := tools.NewTodoStore()
	items := make([]tools.TodoItem, 0, 14)
	for i := 0; i < 14; i++ {
		items = append(items, tools.TodoItem{
			ID:      fmt.Sprintf("t%d", i),
			Content: fmt.Sprintf("待办步骤 %02d：%s", i, strings.Repeat("补齐长中文验收细节 ", 40)),
			Status:  "pending",
		})
	}
	todos.Set(items)
	eng := &Engine{Todos: todos}

	hs := newTurnHandoffState()
	for i := 0; i < 24; i++ {
		name := "write_file"
		args := fmt.Sprintf(`{"path":"internal/runtime/generated/long-file-%02d-with-a-very-long-name.go","content":"%s"}`, i, strings.Repeat("长内容", 400))
		switch i % 3 {
		case 1:
			name = "bash"
			args = fmt.Sprintf(`{"command":"echo %s >> shell-file-%02d.txt"}`, strings.Repeat("very long shell argument ", 80), i)
		case 2:
			name = "run_code"
			args = fmt.Sprintf(`{"language":"javascript","code":"tools.write_file({path: \"ptc-file-%02d.go\", content: \"%s\"});"}`, i, strings.Repeat("x", 1500))
		}
		hs.observeToolCall(synth.StreamEvent{
			Type:    synth.StreamEventToolCall,
			Content: name,
			Data:    &synth.ToolCall{ID: fmt.Sprintf("call-%d", i), Name: name, Args: args},
		})
		hs.observeToolResult(synth.StreamEvent{
			Type:    synth.StreamEventToolResult,
			Content: strings.Repeat("工具返回的长结果 with long English tail ", 120),
		})
	}

	summary := eng.buildTurnHandoffSummary(strings.Repeat("很长的原始目标描述 ", 200), hs, 1)
	if len(summary) > handoffSummaryMaxBytes {
		t.Fatalf("summary bytes = %d, want <= %d", len(summary), handoffSummaryMaxBytes)
	}
	headings := []string{"## 原始目标", "## 已修改文件清单", "## 已确认事实", "## 剩余步骤"}
	lastIdx := -1
	for _, h := range headings {
		idx := strings.Index(summary, h)
		if idx < 0 {
			t.Fatalf("summary missing section %q:\n%s", h, summary)
		}
		if idx <= lastIdx {
			t.Fatalf("section %q out of order (index %d <= %d)", h, idx, lastIdx)
		}
		lastIdx = idx
	}
	if !strings.HasSuffix(summary, handoffSummaryCloseTag) {
		t.Fatalf("summary lost closing tag:\n%s", summary)
	}
	if !strings.Contains(summary, "## 已确认事实\n- ") || !strings.Contains(summary, "## 剩余步骤\n- ") {
		t.Fatalf("facts or remaining steps section is empty:\n%s", summary)
	}
	if strings.Contains(summary, "完整记录保留在会话归档分支") {
		t.Fatalf("summary contains the old inaccurate archive claim:\n%s", summary)
	}
	if !strings.Contains(summary, "工具输出不保存在会话归档分支中") {
		t.Fatalf("summary should carry the accurate omission note for dropped observations:\n%s", summary)
	}
	if !strings.Contains(summary, "另有") {
		t.Fatalf("expected omission notes for over-budget files/facts/steps:\n%s", summary)
	}
}

// TestHandoffModifiedFilesIncludeBashRunCodeAndNoSpacePatch covers review r1
// finding 2: files changed via shell redirection/sed, run_code PTC write/edit
// calls, and the no-space "*** Update File:" patch marker must be listed.
func TestHandoffModifiedFilesIncludeBashRunCodeAndNoSpacePatch(t *testing.T) {
	cases := []struct {
		name string
		args string
		want []string
	}{
		{
			name: "bash",
			args: `{"command":"echo updated > bash-edited.txt && sed -i 's/old/new/' sed-edited.cfg && sed -i '' 's/a/b/' bsd-edited.cfg && printf x | tee tee.txt"}`,
			want: []string{"bash-edited.txt", "sed-edited.cfg", "bsd-edited.cfg", "tee.txt"},
		},
		{
			name: "bash",
			args: `{"command":"cp src.txt copy.txt && mv old.go new.go && touch touched.md"}`,
			want: []string{"copy.txt", "new.go", "touched.md"},
		},
		{
			name: "run_code",
			args: `{"language":"javascript","code":"tools.write_file({path: \"rc-created.go\", content: \"package main\"});\ntools.edit_file({path: 'rc-edited.go', old_str: 'a', new_str: 'b'});"}`,
			want: []string{"rc-created.go", "rc-edited.go"},
		},
		{
			name: "run_code",
			args: `{"language":"bash","code":"echo x > rc-shell.txt"}`,
			want: []string{"rc-shell.txt"},
		},
		{
			name: "apply_patch",
			args: `{"patch":"*** Begin Patch\n*** Update File:nospace.txt\n@@ -1 +1 @@\n-a\n+b\n*** End Patch"}`,
			want: []string{"nospace.txt"},
		},
	}
	for _, tc := range cases {
		got := handoffModifiedTargets(tc.name, tc.args)
		gotSet := map[string]bool{}
		for _, p := range got {
			gotSet[p] = true
		}
		for _, want := range tc.want {
			if !gotSet[want] {
				t.Fatalf("%s targets = %v, missing %q", tc.name, got, want)
			}
		}
	}

	hs := newTurnHandoffState()
	addObs := func(name, args, result string) {
		hs.observeToolCall(synth.StreamEvent{
			Type:    synth.StreamEventToolCall,
			Content: name,
			Data:    &synth.ToolCall{ID: name, Name: name, Args: args},
		})
		hs.observeToolResult(synth.StreamEvent{Type: synth.StreamEventToolResult, Content: result})
	}
	addObs("bash", `{"command":"echo updated > bash-edited.txt && sed -i 's/old/new/' sed-edited.cfg"}`, "ok")
	addObs("run_code", `{"language":"javascript","code":"tools.write_file({path: \"rc-created.go\", content: \"package main\"});\ntools.edit_file({path: 'rc-edited.go', old_str: 'a', new_str: 'b'});"}`, "ok")
	addObs("apply_patch", `{"patch":"*** Begin Patch\n*** Update File:nospace.txt\n@@ -1 +1 @@\n-a\n+b\n*** End Patch"}`, "ok")

	summary := (&Engine{}).buildTurnHandoffSummary("补齐文件修改清单", hs, 1)
	if strings.Contains(summary, "本回合尚未记录到成功的文件修改") {
		t.Fatalf("summary reported no modified files:\n%s", summary)
	}
	for _, want := range []string{"bash-edited.txt", "sed-edited.cfg", "rc-created.go", "rc-edited.go", "nospace.txt"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary missing modified file %q:\n%s", want, summary)
		}
	}
}

// TestHandoffModifiedFilesRunCodePythonGofmtAndCaveat covers review r2: run_code
// python/node writes, gofmt/goimports -w, perl -i, git apply, go mod tidy, no
// bogus option values as paths, and the honest caveat when a successful
// mutating call yields no parsed path (instead of the false "no modifications").
func TestHandoffModifiedFilesRunCodePythonGofmtAndCaveat(t *testing.T) {
	cases := []struct {
		name    string
		args    string
		want    []string
		notWant []string
	}{
		{
			name: "run_code",
			args: `{"language":"python","code":"with open(\"py-edited.txt\", \"w\") as f:\n    f.write(\"x\")\nPath(\"py-path.txt\").write_text(\"y\")"}`,
			want: []string{"py-edited.txt", "py-path.txt"},
		},
		{
			name: "run_code",
			args: `{"language":"python","code":"open('py-mode.txt', mode='a').write('z')"}`,
			want: []string{"py-mode.txt"},
		},
		{
			name: "run_code",
			args: `{"language":"node","code":"const fs = require('fs'); fs.writeFileSync('node-edited.txt', 'x'); fs.renameSync('a.txt', 'node-renamed.txt');"}`,
			want: []string{"node-edited.txt", "node-renamed.txt"},
		},
		{
			name: "bash",
			args: `{"command":"gofmt -w main.go pkg/util.go && goimports -w imp.go && perl -pi -e 's/a/b/' perl-edited.txt"}`,
			want: []string{"main.go", "pkg/util.go", "imp.go", "perl-edited.txt"},
		},
		{
			name:    "bash",
			args:    `{"command":"truncate -s 0 trunc.txt && touch -d '2020-01-01' dated.txt"}`,
			want:    []string{"trunc.txt", "dated.txt"},
			notWant: []string{"0", "2020-01-01"},
		},
		{
			name: "bash",
			args: `{"command":"go mod tidy"}`,
			want: []string{"go.mod", "go.sum"},
		},
	}
	for _, tc := range cases {
		got := handoffModifiedTargets(tc.name, tc.args)
		set := map[string]bool{}
		for _, p := range got {
			set[p] = true
		}
		for _, want := range tc.want {
			if !set[want] {
				t.Fatalf("%s targets = %v, missing %q", tc.name, got, want)
			}
		}
		for _, bad := range tc.notWant {
			if set[bad] {
				t.Fatalf("%s targets = %v, must not contain option value %q", tc.name, got, bad)
			}
		}
	}

	cwd := t.TempDir()
	patch := "--- a/git-applied.txt\n+++ b/git-applied.txt\n@@ -1 +1 @@\n-a\n+b\n"
	if err := os.WriteFile(filepath.Join(cwd, "changes.diff"), []byte(patch), 0o644); err != nil {
		t.Fatal(err)
	}
	gotApply := handoffModifiedTargetsIn(cwd, "bash", `{"command":"git apply changes.diff"}`)
	foundApply := false
	for _, p := range gotApply {
		if p == "git-applied.txt" {
			foundApply = true
		}
	}
	if !foundApply {
		t.Fatalf("git apply targets = %v, want git-applied.txt", gotApply)
	}
	if got := handoffModifiedTargetsIn(cwd, "bash", `{"command":"git apply --check changes.diff"}`); len(got) != 0 {
		t.Fatalf("git apply --check targets = %v, want none", got)
	}

	hs := newTurnHandoffState()
	addObs := func(name, args, result string) {
		hs.observeToolCall(synth.StreamEvent{
			Type:    synth.StreamEventToolCall,
			Content: name,
			Data:    &synth.ToolCall{ID: name, Name: name, Args: args},
		})
		hs.observeToolResult(synth.StreamEvent{Type: synth.StreamEventToolResult, Content: result})
	}
	addObs("run_code", `{"language":"python","code":"with open(\"py-edited.txt\", \"w\") as f:\n    f.write(\"x\")"}`, "ok")
	addObs("bash", `{"command":"gofmt -w main.go"}`, "ok")
	summary := (&Engine{}).buildTurnHandoffSummary("python 与 gofmt 修改", hs, 1)
	for _, want := range []string{"py-edited.txt", "main.go"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary missing %q:\n%s", want, summary)
		}
	}
	for _, bad := range []string{"本回合尚未记录到成功的文件修改", "未能从参数解析出文件路径"} {
		if strings.Contains(summary, bad) {
			t.Fatalf("summary unexpectedly contains %q:\n%s", bad, summary)
		}
	}

	// A successful mutating call with no parseable target must produce the
	// honest caveat, never the false "no modifications" placeholder.
	hsUnknown := newTurnHandoffState()
	hsUnknown.observeToolCall(synth.StreamEvent{
		Type:    synth.StreamEventToolCall,
		Content: "bash",
		Data:    &synth.ToolCall{ID: "u1", Name: "bash", Args: `{"command":"python migrate.py"}`},
	})
	hsUnknown.observeToolResult(synth.StreamEvent{Type: synth.StreamEventToolResult, Content: "ok"})
	caveatSummary := (&Engine{}).buildTurnHandoffSummary("未知脚本修改", hsUnknown, 1)
	if strings.Contains(caveatSummary, "本回合尚未记录到成功的文件修改") {
		t.Fatalf("summary falsely claims no modifications:\n%s", caveatSummary)
	}
	for _, want := range []string{"本回合有 1 次 write/bash/run_code 成功调用但未能从参数解析出文件路径", "核对工作区现状"} {
		if !strings.Contains(caveatSummary, want) {
			t.Fatalf("caveat summary missing %q:\n%s", want, caveatSummary)
		}
	}

	// Mixed resolved + unresolved mutations: list known files and caveat remainder.
	hsMixed := newTurnHandoffState()
	addMixed := func(name, args, result string) {
		hsMixed.observeToolCall(synth.StreamEvent{
			Type:    synth.StreamEventToolCall,
			Content: name,
			Data:    &synth.ToolCall{ID: name, Name: name, Args: args},
		})
		hsMixed.observeToolResult(synth.StreamEvent{Type: synth.StreamEventToolResult, Content: result})
	}
	addMixed("write_file", `{"path":"known.txt","content":"x"}`, "ok")
	addMixed("bash", `{"command":"go generate ./..."}`, "ok")
	mixedSummary := (&Engine{}).buildTurnHandoffSummary("混合修改", hsMixed, 1)
	for _, want := range []string{"known.txt", "另有 1 次 write/bash/run_code 成功调用未能从参数解析出文件路径"} {
		if !strings.Contains(mixedSummary, want) {
			t.Fatalf("mixed summary missing %q:\n%s", want, mixedSummary)
		}
	}
}

type redlineProbeProvider struct {
	mu    sync.Mutex
	calls int
}

func (p *redlineProbeProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	return &synth.CompletionResponse{Content: "ok"}, nil
}

func (p *redlineProbeProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	ch := make(chan synth.Chunk, 1)
	ch <- synth.Chunk{Done: true}
	close(ch)
	return ch, nil
}

func (p *redlineProbeProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	return &synth.ToolCallResponse{}, nil
}

func (p *redlineProbeProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "redline-probe", SupportsTools: true}
}

func (p *redlineProbeProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func readFirstChunk(t *testing.T, ch <-chan synth.Chunk) synth.Chunk {
	t.Helper()
	for chunk := range ch {
		return chunk
	}
	t.Fatal("stream produced no chunk")
	return synth.Chunk{}
}

func redlineTestContext() context.Context {
	st := newTurnHandoffState()
	st.observeToolCall(synth.StreamEvent{
		Type:    synth.StreamEventToolCall,
		Content: "read_file",
		Data:    &synth.ToolCall{ID: "call-1", Name: "read_file", Args: `{"path":"a.txt"}`},
	})
	return withTurnHandoffState(context.Background(), st)
}

// TestRedlineEstimatorIncludesToolDefinitions covers review r1 finding 3: the
// proactive 90% redline must count the advertised tool schemas, not just chat
// messages.
func TestRedlineEstimatorIncludesToolDefinitions(t *testing.T) {
	messages := []synth.ChatMessage{{Role: "user", Content: "hello"}}
	defs := []synth.ToolDefinition{{
		Type: "function",
		Function: synth.FunctionDefinition{
			Name:        "write_file",
			Description: strings.Repeat("long tool description ", 80),
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":    map[string]any{"type": "string"},
					"content": map[string]any{"type": "string"},
				},
			},
		},
	}}
	raw := estimateChatTokens(messages)
	defTokens := estimateToolDefinitionTokens(defs)
	if defTokens <= 0 {
		t.Fatal("estimateToolDefinitionTokens returned 0")
	}
	contextLength := raw*100/contextRedlinePercent + 1 // raw alone stays just below redline
	if raw*100 >= contextLength*contextRedlinePercent {
		t.Fatalf("test setup: raw %d should be below redline for contextLength %d", raw, contextLength)
	}
	if (raw+defTokens)*100 < contextLength*contextRedlinePercent {
		t.Fatalf("test setup: raw+defs %d should cross redline for contextLength %d", raw+defTokens, contextLength)
	}
	ctx := redlineTestContext()
	req := &synth.CompletionRequest{Messages: messages}

	withoutDefs := &redlineProbeProvider{}
	pNoDefs := &handoffRedlineProvider{Provider: withoutDefs, contextLength: contextLength}
	ch, err := pNoDefs.Stream(ctx, req)
	if err != nil {
		t.Fatalf("stream without defs: %v", err)
	}
	if chunk := readFirstChunk(t, ch); chunk.Error != "" {
		t.Fatalf("messages alone should not trigger redline, got %q", chunk.Error)
	}
	if withoutDefs.callCount() != 1 {
		t.Fatalf("provider calls without defs = %d, want 1", withoutDefs.callCount())
	}

	withDefs := &redlineProbeProvider{}
	pWithDefs := &handoffRedlineProvider{
		Provider:        withDefs,
		contextLength:   contextLength,
		toolDefinitions: func() []synth.ToolDefinition { return defs },
	}
	ch, err = pWithDefs.Stream(ctx, req)
	if err != nil {
		t.Fatalf("stream with defs: %v", err)
	}
	chunk := readFirstChunk(t, ch)
	if !strings.Contains(chunk.Error, "context_length_exceeded") {
		t.Fatalf("expected redline error when tool schemas push over 90%%, got %q", chunk.Error)
	}
	if withDefs.callCount() != 0 {
		t.Fatalf("provider calls with defs = %d, want 0 (request must be blocked locally)", withDefs.callCount())
	}
}

// TestRedlineEstimatorIncludesPromptGuardReminders proves the redline wrapper
// sits inside promptGuardProvider so guard-injected tail reminders count toward
// the 90% estimate.
func TestRedlineEstimatorIncludesPromptGuardReminders(t *testing.T) {
	cwd := t.TempDir()
	messages := []synth.ChatMessage{
		{Role: "user", Content: "edit file"},
		{Role: "assistant", ToolCalls: []synth.FunctionCall{{
			ID:        "call-1",
			Name:      "write_file",
			Arguments: `{"path":"a.txt","content":"updated"}`,
		}}},
		{Role: "tool", ToolCallID: "call-1", Content: "已写入 a.txt"},
	}
	state := newPromptGuardState(20)
	state.setCwd(cwd)
	prepared := state.prepare(messages)
	raw := estimateChatTokens(messages)
	preparedTokens := estimateChatTokens(prepared)
	if preparedTokens <= raw {
		t.Fatalf("test setup: prompt guard did not append a reminder (raw=%d prepared=%d)", raw, preparedTokens)
	}
	foundReminder := false
	for _, m := range prepared {
		if strings.Contains(m.Content, verifyBeforeFinishTag) {
			foundReminder = true
		}
	}
	if !foundReminder {
		t.Fatalf("test setup: expected %s reminder in prepared messages", verifyBeforeFinishTag)
	}
	contextLength := raw*100/contextRedlinePercent + 1 // raw alone stays below redline
	if raw*100 >= contextLength*contextRedlinePercent {
		t.Fatalf("test setup: raw %d should be below redline for contextLength %d", raw, contextLength)
	}
	if preparedTokens*100 < contextLength*contextRedlinePercent {
		t.Fatalf("test setup: prepared %d should cross redline for contextLength %d", preparedTokens, contextLength)
	}

	probe := &redlineProbeProvider{}
	redline := &handoffRedlineProvider{Provider: probe, contextLength: contextLength}
	guarded := &promptGuardProvider{Provider: redline, state: state}
	ch, err := guarded.Stream(redlineTestContext(), &synth.CompletionRequest{Messages: append([]synth.ChatMessage(nil), messages...)})
	if err != nil {
		t.Fatalf("guarded stream: %v", err)
	}
	chunk := readFirstChunk(t, ch)
	if !strings.Contains(chunk.Error, "context_length_exceeded") {
		t.Fatalf("expected redline error after prompt-guard reminder, got %q", chunk.Error)
	}
	if probe.callCount() != 0 {
		t.Fatalf("provider calls = %d, want 0 (prompt-guard reminder should push estimate over redline)", probe.callCount())
	}
}

func dumpMessages(messages []synth.ChatMessage) string {
	var b strings.Builder
	for i, m := range messages {
		fmt.Fprintf(&b, "[%d] %s: %.200s\n", i, m.Role, m.Content)
	}
	return b.String()
}

func TestBuildTurnHandoffBundleAndRenderMarkdown(t *testing.T) {
	cwd := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: cwd, Yes: true})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	eng.Todos.Set([]tools.TodoItem{{ID: "t1", Content: "补充回归测试", Status: "pending"}})

	hs := newTurnHandoffState()
	hs.recordToolExecution("c1", "edit_file", `{"path":"pkg/foo.go","old_str":"a","new_str":"b"}`, "已修改 pkg/foo.go", false)
	hs.recordToolExecution("c2", "bash", `{"command":"go test ./pkg/..."}`, "ok pkg", false)

	bundle := eng.BuildTurnHandoffBundle("修复 foo", hs, 1)
	if bundle.Goal != "修复 foo" || len(bundle.ChangedFiles) != 1 || len(bundle.VerifiedChecks) != 1 || len(bundle.Unresolved) != 1 {
		t.Fatalf("unexpected bundle: %+v", bundle)
	}
	md := bundle.RenderMarkdown()
	for _, want := range []string{"## 原始目标", "pkg/foo.go", "go test ./pkg/...", "补充回归测试"} {
		if !strings.Contains(md, want) {
			t.Fatalf("rendered bundle missing %q:\n%s", want, md)
		}
	}
	summary := eng.buildTurnHandoffSummary("修复 foo", hs, 1)
	if !strings.Contains(summary, "已验证命令:") || !strings.Contains(summary, "go test ./pkg/...") {
		t.Fatalf("buildTurnHandoffSummary did not surface VerifiedChecks from bundle:\n%s", summary)
	}
}

func nodeRoles(nodes []*session.Node) []string {
	roles := make([]string, 0, len(nodes))
	for _, n := range nodes {
		roles = append(roles, n.Role)
	}
	return roles
}
