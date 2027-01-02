package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func newSteeringTestEngine(t *testing.T, root string, maxTurns int) *Engine {
	t.Helper()
	cfg := config.Load(config.Overrides{
		Provider: "openai", APIKey: "sk-test", Model: "gpt-4o", BaseURL: "http://127.0.0.1:1/v1",
		Cwd: root, DataDir: root, MaxTurns: maxTurns, Yes: true,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { eng.Close() })
	return eng
}

func TestNativeLoopSteeringConcurrentReadOnlyToolsIndependentUserFrame(t *testing.T) {
	t.Setenv("FORGE_NATIVE_LOOP", "")
	root := t.TempDir()
	eng := newSteeringTestEngine(t, root, 6)

	origAllowed := nativeParallelAllowed
	nativeParallelAllowed = func(tool synth.Tool, raw json.RawMessage) bool {
		if tool != nil && tool.Name() == "steer_read" {
			return true
		}
		return origAllowed(tool, raw)
	}
	t.Cleanup(func() { nativeParallelAllowed = origAllowed })

	var inFlight, maxFlight atomic.Int32
	reached := make(chan struct{})
	release := make(chan struct{})
	probe := &barrierReadTool{
		name: "steer_read", inFlight: &inFlight, maxFlight: &maxFlight,
		reached: reached, release: release, target: 4,
	}

	provider := &streamTurnProvider{
		rounds: []streamTurnRound{
			{calls: []synth.FunctionCall{
				{ID: "r1", Name: "steer_read", Arguments: `{"id":"1"}`},
				{ID: "r2", Name: "steer_read", Arguments: `{"id":"2"}`},
				{ID: "r3", Name: "steer_read", Arguments: `{"id":"3"}`},
				{ID: "r4", Name: "steer_read", Arguments: `{"id":"4"}`},
			}},
			{text: "adjusted final answer"},
		},
	}
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	if !eng.shouldUseNativeLoop() {
		t.Fatal("expected native loop")
	}
	if err := eng.Registry.Register(probe); err != nil {
		t.Fatal(err)
	}

	type runResult struct {
		out *TurnOutput
		err error
	}
	done := make(chan runResult, 1)
	go func() {
		out, err := eng.RunTurn(context.Background(), "read four probes", nil, nil, nil, nil)
		done <- runResult{out: out, err: err}
	}()

	select {
	case <-reached:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("expected all 4 read-only tools to be in flight concurrently")
	}
	if maxFlight.Load() < 4 {
		close(release)
		t.Fatalf("maxFlight = %d, want >= 4", maxFlight.Load())
	}
	eng.Steer("请改用新方案执行")
	close(release)

	var res runResult
	select {
	case res = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunTurn did not finish after steering")
	}
	if res.err != nil {
		t.Fatalf("RunTurn: %v", res.err)
	}
	if res.out.ToolCalls != 4 || res.out.Answer != "adjusted final answer" {
		t.Fatalf("unexpected output: %+v", res.out)
	}
	if len(provider.requests) != 2 {
		t.Fatalf("stream turns = %d, want 2", len(provider.requests))
	}

	msgs := provider.requests[1].Messages
	toolCount := 0
	lastToolIdx := -1
	steerIdx := -1
	for i, m := range msgs {
		if m.Role == "tool" {
			toolCount++
			lastToolIdx = i
			if strings.Contains(m.Content, "<user-steering") || strings.Contains(m.Content, "请改用新方案执行") {
				t.Fatalf("steering leaked into tool result %d: %q", i, m.Content)
			}
		}
		if m.Role == "user" && strings.Contains(m.Content, "<user-steering>") {
			if steerIdx != -1 {
				t.Fatalf("duplicate steering user frames: %+v", msgs)
			}
			steerIdx = i
			if !strings.Contains(m.Content, "请改用新方案执行") {
				t.Fatalf("steering user frame missing correction: %q", m.Content)
			}
		}
	}
	if toolCount != 4 {
		t.Fatalf("tool results = %d, want 4: %+v", toolCount, msgs)
	}
	if steerIdx == -1 {
		t.Fatalf("missing independent user steering frame: %+v", msgs)
	}
	if steerIdx <= lastToolIdx {
		t.Fatalf("steering frame index %d must come after all 4 tool results (last tool index %d): %+v", steerIdx, lastToolIdx, msgs)
	}
}

func TestNativeLoopSteeringGuardedToolResultsStayClean(t *testing.T) {
	t.Setenv("FORGE_NATIVE_LOOP", "")
	root := t.TempDir()
	for i := 1; i <= 4; i++ {
		if err := os.WriteFile(filepath.Join(root, "f"+string(rune('0'+i))+".txt"), []byte("content"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	eng := newSteeringTestEngine(t, root, 6)
	provider := &streamTurnProvider{
		rounds: []streamTurnRound{
			{calls: []synth.FunctionCall{
				{ID: "g1", Name: "read_file", Arguments: `{"path":"f1.txt"}`},
				{ID: "g2", Name: "read_file", Arguments: `{"path":"f2.txt"}`},
				{ID: "g3", Name: "read_file", Arguments: `{"path":"f3.txt"}`},
				{ID: "g4", Name: "read_file", Arguments: `{"path":"f4.txt"}`},
			}},
			{text: "read all four files"},
		},
	}
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	eng.Steer("请先汇总再改")
	out, err := eng.RunTurn(context.Background(), "read four files", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if out.ToolCalls != 4 || out.Answer != "read all four files" {
		t.Fatalf("unexpected output: %+v", out)
	}
	if len(provider.requests) != 2 {
		t.Fatalf("stream turns = %d, want 2", len(provider.requests))
	}
	msgs := provider.requests[1].Messages
	lastToolIdx, steerIdx := -1, -1
	for i, m := range msgs {
		if m.Role == "tool" {
			lastToolIdx = i
			if strings.Contains(m.Content, "<user-steering-instruction>") || strings.Contains(m.Content, "<user-steering>") {
				t.Fatalf("guarded tool result %d must not consume steering in native loop: %q", i, m.Content)
			}
		}
		if m.Role == "user" && strings.Contains(m.Content, "<user-steering>") {
			steerIdx = i
		}
	}
	if steerIdx == -1 || steerIdx <= lastToolIdx {
		t.Fatalf("steering frame must follow all tool results (lastTool=%d steer=%d): %+v", lastToolIdx, steerIdx, msgs)
	}
}

type softPreemptProvider struct {
	mu               sync.Mutex
	step             int
	requests         [][]synth.ChatMessage
	cancelObservedAt time.Time
}

func cloneChatMessages(msgs []synth.ChatMessage) []synth.ChatMessage {
	return append([]synth.ChatMessage(nil), msgs...)
}

func (p *softPreemptProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return nil, os.ErrInvalid
}

func (p *softPreemptProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	return nil, os.ErrInvalid
}

func (p *softPreemptProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return nil, os.ErrInvalid
}

func (p *softPreemptProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "soft-preempt-script", Provider: "openai"}
}

func (p *softPreemptProvider) StreamTurn(ctx context.Context, req *config.TurnStreamRequest) (<-chan config.TurnStreamEvent, error) {
	p.mu.Lock()
	idx := p.step
	p.step++
	if req != nil {
		p.requests = append(p.requests, cloneChatMessages(req.Messages))
	} else {
		p.requests = append(p.requests, nil)
	}
	p.mu.Unlock()

	ch := make(chan config.TurnStreamEvent, 8)
	if idx == 0 {
		go func() {
			defer close(ch)
			ch <- config.TurnStreamEvent{TextDelta: "partial answer before steering"}
			select {
			case <-ctx.Done():
				p.mu.Lock()
				p.cancelObservedAt = time.Now()
				p.mu.Unlock()
			case <-time.After(2 * time.Second):
				ch <- config.TurnStreamEvent{TextDelta: " too late"}
				ch <- config.TurnStreamEvent{Done: true}
			}
		}()
		return ch, nil
	}
	ch <- config.TurnStreamEvent{TextDelta: "final answer after steering"}
	u := synth.Usage{PromptTokens: 12, CompletionTokens: 4, TotalTokens: 16}
	ch <- config.TurnStreamEvent{Done: true, Usage: &u}
	close(ch)
	return ch, nil
}

func TestNativeLoopSoftPreemptionPureTextStreaming(t *testing.T) {
	t.Setenv("FORGE_NATIVE_LOOP", "")
	root := t.TempDir()
	eng := newSteeringTestEngine(t, root, 4)
	provider := &softPreemptProvider{}
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	if !eng.shouldUseNativeLoop() {
		t.Fatal("expected native loop")
	}

	tokenCh := make(chan string, 16)
	type runResult struct {
		out *TurnOutput
		err error
	}
	done := make(chan runResult, 1)
	go func() {
		out, err := eng.RunTurn(context.Background(), "write a long answer", nil,
			func(tok string) { tokenCh <- tok }, nil, nil)
		done <- runResult{out: out, err: err}
	}()

	var prefix strings.Builder
	for found := false; !found; {
		select {
		case tok := <-tokenCh:
			prefix.WriteString(tok)
			found = strings.Contains(prefix.String(), "partial answer before steering")
		case <-time.After(2 * time.Second):
			t.Fatal("provider never streamed the partial text prefix")
		}
	}

	steerAt := time.Now()
	eng.Steer("focus on the final conclusion")
	var res runResult
	select {
	case res = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("RunTurn did not finish after soft steering")
	}
	if res.err != nil {
		t.Fatalf("soft steering must not be reported as an error exit: %v", res.err)
	}
	if res.out.Answer != "final answer after steering" {
		t.Fatalf("Answer = %q, want next-round final answer", res.out.Answer)
	}

	provider.mu.Lock()
	canceledAt := provider.cancelObservedAt
	requests := append([][]synth.ChatMessage(nil), provider.requests...)
	provider.mu.Unlock()
	if canceledAt.IsZero() {
		t.Fatal("streaming request was never cancelled by soft preemption")
	}
	if elapsed := canceledAt.Sub(steerAt); elapsed >= 100*time.Millisecond {
		t.Fatalf("soft cancel latency = %v, want <100ms", elapsed)
	}
	if len(requests) != 2 {
		t.Fatalf("stream turns = %d, want 2", len(requests))
	}

	msgs := requests[1]
	assistantIdx, steerIdx := -1, -1
	for i, m := range msgs {
		if m.Role == "assistant" &&
			strings.Contains(m.Content, "partial answer before steering") &&
			strings.Contains(m.Content, steeringInterruptedLabel) {
			assistantIdx = i
		}
		if m.Role == "user" && strings.Contains(m.Content, "<user-steering>") {
			steerIdx = i
			if !strings.Contains(m.Content, "focus on the final conclusion") {
				t.Fatalf("steering user frame missing correction: %q", m.Content)
			}
		}
	}
	if assistantIdx == -1 {
		t.Fatalf("interrupted assistant frame missing preserved prefix/marker: %+v", msgs)
	}
	if steerIdx == -1 || steerIdx <= assistantIdx {
		t.Fatalf("steering user frame must follow the interrupted assistant frame: %+v", msgs)
	}
	if eng.steerPending.Load() {
		t.Fatal("steerPending must be reset after handling the soft interrupt")
	}
}
