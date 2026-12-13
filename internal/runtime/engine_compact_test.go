package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// scriptedCompactionProvider is a deterministic offline stand-in for a model
// endpoint. Complete records the estimated prompt size of every summarization
// request so shrink behavior can be asserted.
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
	streamAnswer      string
	streamOverflowErr string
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

func (p *scriptedCompactionProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	p.mu.Lock()
	p.streamCalls++
	call := p.streamCalls
	p.mu.Unlock()

	ch := make(chan synth.Chunk, 2)
	overflowCalls := p.streamOverflowN
	if overflowCalls == 0 {
		overflowCalls = 1
	}
	if p.streamOverflow && call <= overflowCalls {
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
	return &synth.ToolCallResponse{}, nil
}

func (p *scriptedCompactionProvider) Info() synth.ModelInfo { return synth.ModelInfo{Name: "scripted"} }

func (p *scriptedCompactionProvider) requestSnapshot() ([]int, []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]int(nil), p.requests...), append([]string(nil), p.requestModels...)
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
