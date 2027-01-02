package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// scriptedCompactionProvider is a deterministic offline stand-in for a model
// endpoint. Complete records the estimated prompt size of every summarization
// request so shrink behavior can be asserted. Stream can reject requests by
// size (streamLimit) to prove a retry actually falls back inside the window.
type scriptedCompactionProvider struct {
	mu sync.Mutex

	failCompleteCalls int
	completeCalls     int
	requests          []int
	requestModels     []string
	summary           string

	streamCalls       int
	streamOverflow    bool
	streamOverflowN   int
	streamFailAt      map[int]bool
	streamLimit       int
	streamSizes       []int
	streamDuplicates  []bool
	streamAnswer      string
	streamOverflowErr string

	toolCalls         int
	toolExecuted      int
	toolCallName      string
	toolCallArgs      func(n int) string
	toolCallStopAfter int
}

func (p *scriptedCompactionProvider) Complete(_ context.Context, req *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	prompt := ""
	for _, m := range req.Messages {
		prompt += m.Content
	}
	p.mu.Lock()
	p.completeCalls++
	p.requests = append(p.requests, session.EstimateTokens(prompt))
	model := ""
	if req != nil {
		model = req.Model
	}
	p.requestModels = append(p.requestModels, model)
	fail := p.completeCalls <= p.failCompleteCalls
	p.mu.Unlock()
	if fail {
		return nil, errors.New("provider stream HTTP 413: {\"error\":{\"code\":\"context_length_exceeded\"}}")
	}
	summary := p.summary
	if summary == "" {
		summary = "## 当前目标\n- 测试摘要"
	}
	return &synth.CompletionResponse{Content: summary}, nil
}

func (p *scriptedCompactionProvider) Stream(_ context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	size, duplicate := estimateRequestMessages(req)
	p.mu.Lock()
	p.streamCalls++
	call := p.streamCalls
	p.streamSizes = append(p.streamSizes, size)
	p.streamDuplicates = append(p.streamDuplicates, duplicate)
	failAt := p.streamFailAt != nil && p.streamFailAt[call]
	limit := p.streamLimit
	overflow := p.streamOverflow
	overflowCalls := p.streamOverflowN
	if overflowCalls == 0 {
		overflowCalls = 1
	}
	if overflow {
		overflow = call <= overflowCalls
	}
	p.mu.Unlock()

	ch := make(chan synth.Chunk, 2)
	if failAt || overflow || (limit > 0 && size > limit) {
		msg := p.streamOverflowErr
		if msg == "" {
			msg = "provider stream HTTP 413: context_length_exceeded"
		}
		ch <- synth.Chunk{Error: msg}
		close(ch)
		return ch, nil
	}
	ch <- synth.Chunk{Content: p.streamAnswer}
	ch <- synth.Chunk{Done: true}
	close(ch)
	return ch, nil
}

func (p *scriptedCompactionProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.mu.Lock()
	p.toolCalls++
	n := p.toolCalls
	name := p.toolCallName
	args := p.toolCallArgs
	stopAfter := p.toolCallStopAfter
	empty := name == "" || (stopAfter > 0 && n > stopAfter)
	if !empty {
		p.toolExecuted++
	}
	p.mu.Unlock()
	if empty {
		return &synth.ToolCallResponse{}, nil
	}
	raw := "{}"
	if args != nil {
		raw = args(n)
	}
	return &synth.ToolCallResponse{
		ToolCalls: []synth.FunctionCall{{ID: fmt.Sprintf("call-%d", n), Name: name, Arguments: raw}},
	}, nil
}

func (p *scriptedCompactionProvider) Info() synth.ModelInfo { return synth.ModelInfo{Name: "scripted"} }

func estimateRequestMessages(req *synth.CompletionRequest) (tokens int, duplicateAdjacentUser bool) {
	if req == nil {
		return 0, false
	}
	for i, m := range req.Messages {
		tokens += session.EstimateTokens(m.Content) + 8
		if i > 0 && m.Role == "user" && req.Messages[i-1].Role == "user" &&
			strings.TrimSpace(m.Content) == strings.TrimSpace(req.Messages[i-1].Content) {
			duplicateAdjacentUser = true
		}
	}
	return tokens, duplicateAdjacentUser
}

func (p *scriptedCompactionProvider) streamSnapshot() (sizes []int, duplicates []bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]int(nil), p.streamSizes...), append([]bool(nil), p.streamDuplicates...)
}

func (p *scriptedCompactionProvider) requestSnapshot() ([]int, []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]int(nil), p.requests...), append([]string(nil), p.requestModels...)
}

func (p *scriptedCompactionProvider) toolCallCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.toolExecuted
}

func compactionHistoryTree(t *testing.T, dir string, nodes int) *session.Tree {
	t.Helper()
	tree := session.NewTree(dir)
	for i := 0; i < nodes; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		tree.Append(role, strings.Repeat("历史上下文内容 ", 800), "", 0)
	}
	return tree
}

func TestCompactProgressiveShrinkAndModelRouting(t *testing.T) {
	tmp := t.TempDir()
	provider := &scriptedCompactionProvider{
		failCompleteCalls: 3,
		summary:           "## 当前目标\n- 迁移压缩策略\n\n## 未完成 TODO 与阻塞项\n- 无",
	}
	eng := &Engine{
		Cfg: config.Config{
			Provider:      "openai",
			Model:         "session-model",
			ContextLength: 128000,
			DataDir:       tmp,
			Compaction: config.CompactionOptions{
				KeepRecentTokens: 5000,
				Model:            "cheap-compactor",
			},
		},
		Provider: provider,
		Tree:     compactionHistoryTree(t, tmp, 10),
	}

	summary, compacted, saved, err := eng.Compact(context.Background(), "保留里程碑")
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if !strings.Contains(summary, "迁移压缩策略") {
		t.Fatalf("expected provider summary, got %q", summary)
	}
	if compacted == 0 || saved <= 0 {
		t.Fatalf("expected compacted nodes and saved tokens, got compacted=%d saved=%d", compacted, saved)
	}

	requests, models := provider.requestSnapshot()
	if len(requests) != 4 {
		t.Fatalf("summarization attempts = %d, want 4 (full + 0.7/0.5/0.35)", len(requests))
	}
	for i := 1; i < len(requests); i++ {
		if requests[i] >= requests[i-1] {
			t.Fatalf("attempt %d prompt %d did not shrink from %d", i+1, requests[i], requests[i-1])
		}
	}
	for i, model := range models {
		if model != "cheap-compactor" {
			t.Fatalf("attempt %d model = %q, want configured compaction model", i+1, model)
		}
	}

	path := eng.Tree.ActiveContextPath()
	if len(path) == 0 || path[0].Role != "summary" {
		t.Fatalf("expected a summary checkpoint, got %+v", path)
	}
	if len(path) < 2 {
		t.Fatalf("expected verbatim tail after summary, got %d nodes", len(path))
	}
}

func TestCompactProgressiveShrinkFallsBackAfterExhaustion(t *testing.T) {
	tmp := t.TempDir()
	provider := &scriptedCompactionProvider{failCompleteCalls: 99}
	eng := &Engine{
		Cfg: config.Config{
			Provider:      "openai",
			Model:         "session-model",
			ContextLength: 128000,
			DataDir:       tmp,
			Compaction:    config.CompactionOptions{KeepRecentTokens: 5000},
		},
		Provider: provider,
		Tree:     compactionHistoryTree(t, tmp, 10),
	}

	summary, compacted, _, err := eng.Compact(context.Background(), "回退验证")
	if err != nil {
		t.Fatalf("Compact should fall back instead of failing: %v", err)
	}
	if compacted == 0 {
		t.Fatal("expected compacted nodes after fallback")
	}
	for _, section := range []string{"## 当前目标", "## 已修改文件与关键符号", "## 架构决策", "## 已验证测试结果", "## 未完成 TODO 与阻塞项"} {
		if !strings.Contains(summary, section) {
			t.Fatalf("fallback summary missing section %q:\n%s", section, summary)
		}
	}
	if !strings.Contains(summary, "回退验证") {
		t.Fatalf("fallback summary lost focus: %q", summary)
	}

	requests, _ := provider.requestSnapshot()
	if len(requests) > compactionMaxAttempts {
		t.Fatalf("attempts = %d, want <= %d", len(requests), compactionMaxAttempts)
	}
	if len(requests) != 4 {
		t.Fatalf("attempts = %d, want full + three shrink retries", len(requests))
	}
}

func TestOfflineHandoffSummaryIsDeterministicAndStructured(t *testing.T) {
	nodes := []*session.Node{
		{Role: "user", Content: "目标：升级 internal/runtime/engine_compact.go 的压缩策略。\n下一步：补充 413 重试测试。"},
		{Role: "assistant", Content: "已修改 `Compact` 与 `RunTurn`。\n决策：采用 token 预算而不是固定条数。\n已验证：go test ./internal/runtime 通过。\nTODO: 补充配置默认值测试。"},
		{Role: "user", Content: "阻塞：需要 fake provider，不能访问网络。"},
	}

	first := offlineHandoffSummary(nodes, "压缩韧性", 0)
	second := offlineHandoffSummary(nodes, "压缩韧性", 0)
	if first != second {
		t.Fatalf("offline summary is not deterministic:\n%s\n---\n%s", first, second)
	}
	for _, want := range []string{
		"## 当前目标",
		"## 已修改文件与关键符号",
		"internal/runtime/engine_compact.go",
		"Compact",
		"## 架构决策",
		"## 已验证测试结果",
		"## 未完成 TODO 与阻塞项",
		"压缩韧性",
	} {
		if !strings.Contains(first, want) {
			t.Fatalf("offline summary missing %q:\n%s", want, first)
		}
	}
}

func TestKeepRecentNodeCountUsesTokenBudget(t *testing.T) {
	nodes := []*session.Node{
		{Role: "user", Content: strings.Repeat("甲", 400)},
		{Role: "assistant", Content: strings.Repeat("乙", 400)},
		{Role: "user", Content: "短问题"},
	}
	nodes[0].Content = strings.Repeat("甲", 4000)
	nodes[1].Content = strings.Repeat("乙", 4000)

	if got := keepRecentNodeCount(nodes, 1000); got != 1 {
		t.Fatalf("keepRecent with 1000-token budget = %d, want 1", got)
	}
	if got := keepRecentNodeCount(nodes, 128000); got != len(nodes)-1 {
		t.Fatalf("keepRecent with huge budget = %d, want %d", got, len(nodes)-1)
	}
}

func TestIsContextOverflowError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"stream 413", errors.New("stream error: provider stream HTTP 413: request too large"), true},
		{"synth http 413", errors.New("openai: HTTP 413: client_error"), true},
		{"openai code", &synth.APIError{Code: "context_length_exceeded", Message: "too long"}, true},
		{"anthropic message", errors.New("prompt is too long: 210000 tokens > 200000 maximum"), true},
		{"gemini message", errors.New("input token count exceeds the maximum number of tokens allowed"), true},
		{"rate limit", errors.New("HTTP 429: rate limit exceeded"), false},
		{"generic too large but not context", errors.New("file is too large"), false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isContextOverflowError(tc.err); got != tc.want {
				t.Fatalf("isContextOverflowError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestRunTurnReactiveCompactsAndRetriesOn413(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Yes: true})
	cfg.AutoMemory = false
	eng, err := NewEngine(ctx, cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	for i := 0; i < 3; i++ {
		eng.Tree.Append("user", fmt.Sprintf("早期需求 %d", i), "", 0)
		eng.Tree.Append("assistant", fmt.Sprintf("早期实现 %d", i), "", 0)
	}

	provider := &scriptedCompactionProvider{
		streamOverflow: true,
		streamAnswer:   "recovered answer",
		summary:        "## 当前目标\n- 完成当前回合\n\n## 未完成 TODO 与阻塞项\n- 无",
	}
	eng.Cfg.Provider = "openai"
	eng.Cfg.Model = "fake-model"
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}

	var thoughts strings.Builder
	out, err := eng.RunTurn(ctx, "继续当前任务", nil, nil, func(s string) {
		thoughts.WriteString(s)
	}, nil)
	if err != nil {
		t.Fatalf("RunTurn should recover from 413, got %v", err)
	}
	if !strings.Contains(out.Answer, "recovered answer") {
		t.Fatalf("answer = %q, want retried model output", out.Answer)
	}
	if provider.streamCalls != 2 {
		t.Fatalf("stream calls = %d, want 2 (413 + retry)", provider.streamCalls)
	}
	if provider.completeCalls != 1 {
		t.Fatalf("compaction calls = %d, want 1", provider.completeCalls)
	}
	if !strings.Contains(thoughts.String(), "应急上下文压缩") {
		t.Fatalf("missing reactive compaction notice: %q", thoughts.String())
	}

	path := eng.Tree.ActiveContextPath()
	if len(path) == 0 || path[0].Role != "summary" {
		t.Fatalf("expected reactive compaction summary at path head, got %+v", path)
	}
	last := path[len(path)-1]
	if last.Role != "assistant" || !strings.Contains(last.Content, "recovered answer") {
		t.Fatalf("expected retried answer persisted, got %+v", last)
	}
}

func TestRunTurnReactiveCompactOnlyOnce(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Yes: true})
	cfg.AutoMemory = false
	eng, err := NewEngine(ctx, cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	for i := 0; i < 3; i++ {
		eng.Tree.Append("user", fmt.Sprintf("早期需求 %d", i), "", 0)
		eng.Tree.Append("assistant", fmt.Sprintf("早期实现 %d", i), "", 0)
	}
	provider := &scriptedCompactionProvider{
		streamOverflow:    true,
		streamOverflowN:   2,
		streamOverflowErr: "provider stream HTTP 413: context_length_exceeded",
		streamAnswer:      "never reached",
	}
	eng.Cfg.Provider = "openai"
	eng.Cfg.Model = "fake-model"
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}

	if _, err := eng.RunTurn(ctx, "继续当前任务", nil, nil, nil, nil); err == nil {
		t.Fatal("expected the second overflow to surface as an error")
	}
	if provider.streamCalls != 2 {
		t.Fatalf("stream calls = %d, want exactly 2 (one reactive retry)", provider.streamCalls)
	}
	if provider.completeCalls != 1 {
		t.Fatalf("compaction calls = %d, want exactly 1", provider.completeCalls)
	}
}

// TestRunTurnPostTool413HandsOffWithoutReplayingExecutedTools covers the P1
// review finding (never replay a non-idempotent tool) under P2-4's handoff
// behavior: a 413 after a tool already ran no longer aborts the turn with an
// error; it writes a checkpoint handoff and continues in a clean context while
// the already-executed write happens exactly once.
func TestRunTurnPostTool413HandsOffWithoutReplayingExecutedTools(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Yes: true})
	cfg.AutoMemory = false
	eng, err := NewEngine(ctx, cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	for i := 0; i < 3; i++ {
		eng.Tree.Append("user", fmt.Sprintf("早期需求 %d", i), "", 0)
		eng.Tree.Append("assistant", fmt.Sprintf("早期实现 %d", i), "", 0)
	}

	provider := &scriptedCompactionProvider{
		streamAnswer: "recovered after handoff",
		// Second model request of the first attempt follows the tool execution.
		streamFailAt:      map[int]bool{2: true},
		toolCallName:      "write_file",
		toolCallStopAfter: 1,
		toolCallArgs: func(n int) string {
			return fmt.Sprintf(`{"path":"side_effect.txt","content":"call-%d"}`, n)
		},
	}
	eng.Cfg.Provider = "openai"
	eng.Cfg.Model = "fake-model"
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}

	var thoughts strings.Builder
	out, err := eng.RunTurn(ctx, "执行一次工具", nil, nil, func(s string) {
		thoughts.WriteString(s)
	}, nil)
	if err != nil {
		t.Fatalf("expected post-tool 413 to hand off and continue, got %v", err)
	}
	if !strings.Contains(out.Answer, "recovered after handoff") {
		t.Fatalf("answer = %q, want continuation answer", out.Answer)
	}
	if got := provider.toolCallCount(); got != 1 {
		t.Fatalf("tool executions = %d, want 1 (no replay after side effects)", got)
	}
	if provider.streamCalls != 3 {
		t.Fatalf("stream calls = %d, want 3 (tool round + 413 + clean continuation)", provider.streamCalls)
	}
	if provider.completeCalls != 0 {
		t.Fatalf("compaction calls = %d, want 0 (deterministic handoff without model summarization)", provider.completeCalls)
	}
	if !strings.Contains(thoughts.String(), "上下文交接") {
		t.Fatalf("missing handoff notice: %q", thoughts.String())
	}
	data, err := os.ReadFile(filepath.Join(tmp, "side_effect.txt"))
	if err != nil {
		t.Fatalf("tool side effect missing: %v", err)
	}
	if string(data) != "call-1" {
		t.Fatalf("side effect content = %q, want only the first write", data)
	}
	path := eng.Tree.ActiveContextPath()
	if len(path) == 0 || path[0].Role != "summary" {
		t.Fatalf("expected handoff summary checkpoint at path head, got %+v", path)
	}
}

// TestRunTurnReactiveCompactSizeAwareWindowAndNoDuplicateUser covers the two P2
// review findings: the retry must actually fall back inside the model window
// (413 decided by prompt size) and must not re-inject the current user input.
func TestRunTurnReactiveCompactSizeAwareWindowAndNoDuplicateUser(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Yes: true})
	cfg.AutoMemory = false
	eng, err := NewEngine(ctx, cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	for i := 0; i < 12; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		eng.Tree.Append(role, fmt.Sprintf("第%02d轮：%s", i, strings.Repeat("历史上下文细节 ", 300)), "", 0)
	}
	eng.Cfg.ContextLength = 200000
	eng.Cfg.Compaction.KeepRecentTokens = 2000

	const streamLimit = 8000
	provider := &scriptedCompactionProvider{
		streamLimit:  streamLimit,
		streamAnswer: "window recovered",
		summary:      "## 当前目标\n- 历史已压缩\n\n## 未完成 TODO 与阻塞项\n- 无",
	}
	eng.Cfg.Provider = "openai"
	eng.Cfg.Model = "fake-model"
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}

	out, err := eng.RunTurn(ctx, "继续当前任务", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn should recover after size-aware overflow: %v", err)
	}
	if !strings.Contains(out.Answer, "window recovered") {
		t.Fatalf("answer = %q", out.Answer)
	}

	sizes, duplicates := provider.streamSnapshot()
	if len(sizes) != 2 {
		t.Fatalf("stream requests = %d, want 2", len(sizes))
	}
	if sizes[0] <= streamLimit {
		t.Fatalf("first request %d tokens did not exceed the %d-token window", sizes[0], streamLimit)
	}
	if sizes[1] > streamLimit {
		t.Fatalf("retry request %d tokens still exceeds the %d-token window", sizes[1], streamLimit)
	}
	if duplicates[0] || duplicates[1] {
		t.Fatalf("request contained duplicate adjacent user messages: %v", duplicates)
	}
	if provider.completeCalls != 1 {
		t.Fatalf("compaction calls = %d, want 1", provider.completeCalls)
	}
}

// TestSyncMemoryFromTreeUsesTokenBudget covers the P2 review finding that the
// model-side verbatim window was still governed by a fixed 6-node/1200-rune
// fold rather than the configured keepRecentTokens budget.
func TestSyncMemoryFromTreeUsesTokenBudget(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	tree := session.NewTree(tmp)
	const nodeCount = 10
	for i := 0; i < nodeCount; i++ {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		tree.Append(role, fmt.Sprintf("第%02d节点 %s", i, strings.Repeat("内容", 700)), "", 0)
	}
	mem, err := synth.WithInMemory()
	if err != nil {
		t.Fatal(err)
	}
	eng := &Engine{
		Cfg: config.Config{
			ContextLength: 128000,
			Compaction:    config.CompactionOptions{KeepRecentTokens: 100},
		},
		Tree:   tree,
		Memory: mem,
	}
	if err := eng.SyncMemoryFromTree(ctx); err != nil {
		t.Fatal(err)
	}
	episodes, err := mem.List(ctx, &synth.ListOptions{SessionID: eng.MemorySessionID(), Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(episodes) != nodeCount {
		t.Fatalf("episodes = %d, want %d", len(episodes), nodeCount)
	}
	verbatim := 0
	for _, ep := range episodes {
		if !strings.Contains(ep.Content, "历史轮次已折叠") {
			verbatim++
			if !strings.Contains(ep.Content, "第09节点") {
				t.Fatalf("unexpected verbatim episode: %.80s", ep.Content)
			}
		}
	}
	if verbatim != 1 {
		t.Fatalf("verbatim episodes = %d, want 1 under a 100-token budget", verbatim)
	}

	// skipTail excludes the newest node so a reactive retry can append its own
	// input exactly once.
	if err := eng.syncMemoryFromTree(ctx, 1); err != nil {
		t.Fatal(err)
	}
	episodes, err = mem.List(ctx, &synth.ListOptions{SessionID: eng.MemorySessionID(), Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(episodes) != nodeCount-1 {
		t.Fatalf("episodes after skipTail = %d, want %d", len(episodes), nodeCount-1)
	}
	for _, ep := range episodes {
		if strings.Contains(ep.Content, "第09节点") {
			t.Fatalf("skipTail left the newest node in memory: %.80s", ep.Content)
		}
	}
}
