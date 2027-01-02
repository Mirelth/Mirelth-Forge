package runtime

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

type guardScriptedProvider struct {
	mu        sync.Mutex
	streamReq [][]synth.ChatMessage
	callReq   [][]synth.ChatMessage
	callCount int
	nextCall  func(round int) []synth.FunctionCall
}

func (p *guardScriptedProvider) Complete(_ context.Context, req *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	p.mu.Lock()
	p.callReq = append(p.callReq, append([]synth.ChatMessage(nil), req.Messages...))
	p.mu.Unlock()
	return &synth.CompletionResponse{Content: "done"}, nil
}

func (p *guardScriptedProvider) Stream(_ context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	p.mu.Lock()
	p.streamReq = append(p.streamReq, append([]synth.ChatMessage(nil), req.Messages...))
	p.mu.Unlock()
	ch := make(chan synth.Chunk, 2)
	ch <- synth.Chunk{Content: "working"}
	ch <- synth.Chunk{Done: true}
	close(ch)
	return ch, nil
}

func (p *guardScriptedProvider) CallTools(_ context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.mu.Lock()
	p.callCount++
	round := p.callCount
	p.callReq = append(p.callReq, append([]synth.ChatMessage(nil), req.Messages...))
	p.mu.Unlock()
	var calls []synth.FunctionCall
	if p.nextCall != nil {
		calls = p.nextCall(round)
	}
	if len(calls) == 0 {
		return &synth.ToolCallResponse{Content: "done"}, nil
	}
	return &synth.ToolCallResponse{ToolCalls: calls}, nil
}

func (p *guardScriptedProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "guard-scripted", SupportsTools: true}
}

func (p *guardScriptedProvider) calls() [][]synth.ChatMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([][]synth.ChatMessage(nil), p.callReq...)
}

func (p *guardScriptedProvider) streams() [][]synth.ChatMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([][]synth.ChatMessage(nil), p.streamReq...)
}

func newGuardTestEngine(t *testing.T, maxTurns int, provider synth.Provider) (*Engine, string) {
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
		Provider: "demo",
		Model:    "gpt-4o-mini",
		Cwd:      cwd,
		DataDir:  home,
		Mode:     config.ModeBuild,
		Yes:      true,
		MaxTurns: maxTurns,
	})
	cfg.AutoMemory = false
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

func readFileCall(id, path string) []synth.FunctionCall {
	args, _ := json.Marshal(map[string]string{"path": path})
	return []synth.FunctionCall{{ID: id, Name: "read_file", Arguments: string(args)}}
}

func hasTag(messages []synth.ChatMessage, tag string) int {
	n := 0
	for _, m := range messages {
		if m.Role == "system" && strings.Contains(m.Content, tag) {
			n++
		}
	}
	return n
}

func TestPromptGuardReflectionInterruptsRepeatedToolErrorOnce(t *testing.T) {
	provider := &guardScriptedProvider{
		nextCall: func(round int) []synth.FunctionCall {
			if round <= 5 {
				return readFileCall(fmt.Sprintf("call-%d", round), "missing-file.txt")
			}
			return nil
		},
	}
	eng, _ := newGuardTestEngine(t, 64, provider)
	_, _ = eng.RunTurn(context.Background(), "fix the build", nil, nil, nil, nil)

	calls := provider.calls()
	if len(calls) != 6 {
		t.Fatalf("model rounds = %d, want 6", len(calls))
	}
	// Rounds 1-3 have at most 2 tool errors in history, so no interruption.
	for i := 0; i < 3; i++ {
		if got := hasTag(calls[i], reflectionInterruptionTag); got != 0 {
			t.Fatalf("round %d injected reflection too early (%d)", i+1, got)
		}
	}
	// Round 4 sees 3 consecutive identical tool errors and gets one interruption.
	if got := hasTag(calls[3], reflectionInterruptionTag); got != 1 {
		t.Fatalf("round 4 reflection messages = %d, want 1", got)
	}
	last := calls[3][len(calls[3])-1]
	if last.Role != "system" || !strings.Contains(last.Content, reflectionInterruptionTag) {
		t.Fatalf("reflection must be appended as a trailing system message, got %+v", last)
	}
	// Continuing the same loop must not spam another interruption.
	for i := 4; i < len(calls); i++ {
		if got := hasTag(calls[i], reflectionInterruptionTag); got != 0 {
			t.Fatalf("round %d re-injected reflection (%d)", i+1, got)
		}
	}
	// Stream and CallTools in the same round must share identical messages so
	// provider tool-call caching and prompt prefixes stay stable.
	streams := provider.streams()
	if len(streams) != len(calls) {
		t.Fatalf("stream rounds = %d, want %d", len(streams), len(calls))
	}
	if !sameMessages(streams[3], calls[3]) {
		t.Fatal("Stream and CallTools messages diverged for the same round")
	}
}

func TestPromptGuardReflectionInterruptsRepeatedTarget(t *testing.T) {
	rootFile := "target.txt"
	provider := &guardScriptedProvider{
		nextCall: func(round int) []synth.FunctionCall {
			if round <= 4 {
				return readFileCall(fmt.Sprintf("call-%d", round), rootFile)
			}
			return nil
		},
	}
	eng, cwd := newGuardTestEngine(t, 64, provider)
	if err := os.WriteFile(filepath.Join(cwd, rootFile), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _ = eng.RunTurn(context.Background(), "read repeatedly", nil, nil, nil, nil)

	calls := provider.calls()
	if len(calls) != 5 {
		t.Fatalf("model rounds = %d, want 5", len(calls))
	}
	for i := 0; i < 4; i++ {
		if got := hasTag(calls[i], reflectionInterruptionTag); got != 0 {
			t.Fatalf("round %d injected reflection before 4 repeats (%d)", i+1, got)
		}
	}
	if got := hasTag(calls[4], reflectionInterruptionTag); got != 1 {
		t.Fatalf("round 5 reflection messages = %d, want 1", got)
	}
}

func TestPromptGuardBudgetReminderInjectedOnceNearLimit(t *testing.T) {
	provider := &guardScriptedProvider{
		nextCall: func(round int) []synth.FunctionCall {
			return readFileCall(fmt.Sprintf("call-%d", round), fmt.Sprintf("missing-%d.txt", round))
		},
	}
	eng, _ := newGuardTestEngine(t, 20, provider)
	_, _ = eng.RunTurn(context.Background(), "long task", nil, nil, nil, nil)

	calls := provider.calls()
	if len(calls) != 20 {
		t.Fatalf("model rounds = %d, want 20 (max turns)", len(calls))
	}
	// 15% of 20 turns = 3 remaining; round 18 is the first request with
	// remaining <= 3.
	for i := 0; i < len(calls); i++ {
		got := hasTag(calls[i], budgetReminderTag)
		want := 0
		if i == 17 {
			want = 1
		}
		if got != want {
			t.Fatalf("round %d budget reminders = %d, want %d", i+1, got, want)
		}
	}
	last := calls[17][len(calls[17])-1]
	if last.Role != "system" || !strings.Contains(last.Content, budgetReminderTag) {
		t.Fatalf("budget reminder must be a trailing system message, got %+v", last)
	}
	streams := provider.streams()
	if len(streams) != 20 || !sameMessages(streams[17], calls[17]) {
		t.Fatal("budget reminder round must share identical Stream/CallTools messages")
	}
}

func TestPromptGuardStateDedupPrefixAndReset(t *testing.T) {
	state := newPromptGuardState(20)
	base := []synth.ChatMessage{
		{Role: "system", Content: "static prefix"},
		{Role: "user", Content: "task"},
	}
	roundMessages := func(i int) []synth.ChatMessage {
		msgs := append([]synth.ChatMessage(nil), base...)
		msgs = append(msgs, synth.ChatMessage{Role: "assistant", Content: fmt.Sprintf("step %d", i)})
		return msgs
	}

	var injected []synth.ChatMessage
	for i := 1; i <= 18; i++ {
		in := roundMessages(i)
		out := state.prepare(in)
		if !sameMessages(out[:len(in)], in) {
			t.Fatalf("round %d modified existing prefix", i)
		}
		// Repeating the same conversation (Stream + CallTools) must return the
		// exact same injected message set without advancing the round counter.
		again := state.prepare(in)
		if !sameMessages(out, again) {
			t.Fatalf("round %d dedup diverged", i)
		}
		if i < 18 {
			if hasTag(out, budgetReminderTag) != 0 {
				t.Fatalf("round %d injected budget reminder early", i)
			}
		} else {
			if len(out) != len(in)+1 || hasTag(out, budgetReminderTag) != 1 {
				t.Fatalf("round 18 = %+v, want one trailing budget reminder", out)
			}
			injected = out
		}
	}
	if len(injected) == 0 {
		t.Fatal("expected budget reminder on round 18")
	}

	state.reset(20)
	for i := 1; i <= 18; i++ {
		out := state.prepare(roundMessages(99 + i))
		got := hasTag(out, budgetReminderTag)
		if i < 18 && got != 0 {
			t.Fatalf("reset turn round %d injected early", i)
		}
		if i == 18 && got != 1 {
			t.Fatalf("budget reminder should inject again in a new turn after reset, got %d", got)
		}
	}
}

func TestPromptGuardTimeBudgetWatermarksUseControllableClock(t *testing.T) {
	state := newPromptGuardState(64)
	base := time.Unix(1_700_000_000, 0)
	now := base
	state.setClock(func() time.Time { return now })
	state.setTurnTimeBudget(100) // 75s / 90s watermarks
	state.reset(64)

	msgs := func(step int) []synth.ChatMessage {
		return []synth.ChatMessage{
			{Role: "system", Content: "static prompt prefix"},
			{Role: "user", Content: "solve the task"},
			{Role: "assistant", Content: fmt.Sprintf("round %d", step)},
			{Role: "user", Content: "continue"},
		}
	}

	// 0-74%: no reminder and no injected tail bytes.
	for _, pct := range []int{0, 25, 50, 74} {
		now = base.Add(time.Duration(pct) * time.Second)
		in := msgs(pct)
		out := state.prepare(in)
		if !sameMessages(out, in) {
			t.Fatalf("%d%%: prepare modified messages before the 75%% watermark", pct)
		}
		if got := hasTag(out, timeBudgetReminderTag); got != 0 {
			t.Fatalf("%d%%: time-budget reminders = %d, want 0", pct, got)
		}
	}

	// 75%: exactly one reminder appended at the tail; existing prefix intact.
	now = base.Add(75 * time.Second)
	in75 := msgs(75)
	out75 := state.prepare(in75)
	if got := hasTag(out75, timeBudgetReminderTag); got != 1 {
		t.Fatalf("75%%: time-budget reminders = %d, want 1", got)
	}
	if !sameMessages(out75[:len(in75)], in75) {
		t.Fatal("75%: prepare rewrote the existing conversation prefix")
	}
	last := out75[len(out75)-1]
	if last.Role != "system" || !strings.Contains(last.Content, timeBudgetReminderTag) {
		t.Fatalf("75%%: reminder must be the trailing system message, got %+v", last)
	}
	firstReminder := last.Content

	// Same watermark: repeated prepare for the same request returns identical
	// bytes, and subsequent rounds at 76-89% receive no extra bytes.
	if same := state.prepare(in75); !sameMessages(out75, same) {
		t.Fatal("75%: repeated prepare for the same conversation diverged")
	}
	for _, pct := range []int{76, 80, 89} {
		now = base.Add(time.Duration(pct) * time.Second)
		in := msgs(pct)
		out := state.prepare(in)
		if !sameMessages(out, in) {
			t.Fatalf("%d%%: reminder re-injected inside the same watermark", pct)
		}
	}

	// 90%: the second, stronger reminder fires once.
	now = base.Add(90 * time.Second)
	in90 := msgs(90)
	out90 := state.prepare(in90)
	if got := hasTag(out90, timeBudgetReminderTag); got != 1 {
		t.Fatalf("90%%: time-budget reminders = %d, want 1 (second watermark)", got)
	}
	if !sameMessages(out90[:len(in90)], in90) {
		t.Fatal("90%: prepare rewrote the existing conversation prefix")
	}
	second := out90[len(out90)-1]
	if second.Role != "system" || !strings.Contains(second.Content, timeBudgetReminderTag) {
		t.Fatalf("90%%: reminder must be trailing system message, got %+v", second)
	}
	if second.Content == firstReminder {
		t.Fatal("90% reminder must differ from the 75% reminder")
	}

	// Past 90%: no repeated injections.
	now = base.Add(99 * time.Second)
	in99 := msgs(99)
	if out := state.prepare(in99); !sameMessages(out, in99) {
		t.Fatal("99%: reminder repeated after the 90% watermark")
	}

	// reset starts a new turn timer and re-arms both watermarks.
	now = base.Add(200 * time.Second)
	state.reset(64)
	now = base.Add(274 * time.Second) // 74s into the new turn
	inReset := msgs(274)
	if out := state.prepare(inReset); !sameMessages(out, inReset) {
		t.Fatal("new turn injected a reminder before 75%")
	}
	now = base.Add(291 * time.Second) // 91s into the new turn
	inReset90 := msgs(291)
	if got := hasTag(state.prepare(inReset90), timeBudgetReminderTag); got != 2 {
		t.Fatalf("new turn jump past both watermarks injected %d reminders, want 2", got)
	}
}

func TestPromptGuardTimeBudgetDisabled(t *testing.T) {
	state := newPromptGuardState(64)
	base := time.Unix(1_700_000_000, 0)
	now := base
	state.setClock(func() time.Time { return now })
	state.setTurnTimeBudget(0)
	state.reset(64)
	now = base.Add(time.Hour)
	in := []synth.ChatMessage{{Role: "user", Content: "task"}}
	if out := state.prepare(in); !sameMessages(out, in) {
		t.Fatal("disabled time budget must not inject reminders")
	}
}

func TestPromptGuardDetectsLoopPatterns(t *testing.T) {
	toolErr := func(name, content string) synth.ChatMessage {
		return synth.ChatMessage{Role: "tool", ToolCallID: "id-" + name, Content: content, IsToolError: true}
	}
	assistantCall := func(id, name, args string) synth.ChatMessage {
		return synth.ChatMessage{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: id, Name: name, Arguments: args}}}
	}

	// Two identical errors are not enough; the third consecutive one triggers.
	msgs := []synth.ChatMessage{
		assistantCall("id-bash", "bash", `{"command":"make build"}`),
		toolErr("bash", "exit status 2"),
		assistantCall("id-bash-2", "bash", `{"command":"make build"}`),
		toolErr("bash", "exit status 2"),
	}
	if sig, _ := detectDoomLoop(msgs); sig != "" {
		t.Fatalf("2 repeats must not trigger, got %q", sig)
	}
	// The tool result uses ToolCallID lookup; keep IDs matching the calls.
	msgs = []synth.ChatMessage{
		{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: "c1", Name: "bash", Arguments: `{"command":"make build"}`}}},
		{Role: "tool", ToolCallID: "c1", Content: "exit status 2", IsToolError: true},
		{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: "c2", Name: "bash", Arguments: `{"command":"make build"}`}}},
		{Role: "tool", ToolCallID: "c2", Content: "exit status 2", IsToolError: true},
		{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: "c3", Name: "bash", Arguments: `{"command":"make build"}`}}},
		{Role: "tool", ToolCallID: "c3", Content: "exit status 2", IsToolError: true},
	}
	if sig, _ := detectDoomLoop(msgs); sig != "tool-error:bash" {
		t.Fatalf("3 consecutive errors from the same tool should trigger, got %q", sig)
	}
	// A successful result breaks the consecutive error streak.
	msgs = append(msgs, synth.ChatMessage{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: "c4", Name: "bash", Arguments: `{"command":"make build"}`}}})
	msgs = append(msgs, synth.ChatMessage{Role: "tool", ToolCallID: "c4", Content: "ok"})
	if sig, _ := detectDoomLoop(msgs); strings.HasPrefix(sig, "tool-error:") {
		t.Fatalf("success must reset error loop, got %q", sig)
	}
	// 3 consecutive errors from different tools do not form a same-tool loop.
	msgs = []synth.ChatMessage{
		{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: "d1", Name: "bash", Arguments: `{}`}}},
		{Role: "tool", ToolCallID: "d1", Content: "boom", IsToolError: true},
		{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: "d2", Name: "read_file", Arguments: `{}`}}},
		{Role: "tool", ToolCallID: "d2", Content: "boom", IsToolError: true},
		{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: "d3", Name: "grep", Arguments: `{}`}}},
		{Role: "tool", ToolCallID: "d3", Content: "boom", IsToolError: true},
	}
	if sig, _ := detectDoomLoop(msgs); sig != "" {
		t.Fatalf("different failing tools must not trigger error loop, got %q", sig)
	}

	// 4 repeated identical bash commands within the window trigger a repeat
	// loop; 3 do not.
	repeatMsgs := func(n int) []synth.ChatMessage {
		var out []synth.ChatMessage
		for i := 0; i < n; i++ {
			id := fmt.Sprintf("c%d", i)
			out = append(out,
				synth.ChatMessage{Role: "assistant", ToolCalls: []synth.FunctionCall{{ID: id, Name: "bash", Arguments: `{"command":"pytest   -q"}`}}},
				synth.ChatMessage{Role: "tool", ToolCallID: id, Content: "passed"},
			)
		}
		return out
	}
	if sig, _ := detectDoomLoop(repeatMsgs(3)); sig != "" {
		t.Fatalf("3 repeated commands must not trigger, got %q", sig)
	}
	if sig, _ := detectDoomLoop(repeatMsgs(4)); !strings.HasPrefix(sig, "repeat:") {
		t.Fatalf("4 repeated commands should trigger, got %q", sig)
	}
	// Whitespace differences in the same command still count as the same key.
	if got := guardToolCallKey("bash", `{"command":"pytest -q"}`); got != guardToolCallKey("bash", `{"command":"  pytest   -q "}`) {
		t.Fatalf("command normalization mismatch: %q vs %q", got, guardToolCallKey("bash", `{"command":"  pytest   -q "}`))
	}
}

func sameMessages(a, b []synth.ChatMessage) bool {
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
