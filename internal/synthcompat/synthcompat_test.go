package synthcompat

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestFileLockManager(t *testing.T) {
	mgr := NewFileLockManager()
	dir := t.TempDir()
	p1 := filepath.Join(dir, "a.txt")
	p2 := filepath.Join(dir, "sub", "..", "a.txt")

	if !mgr.TryAcquire(p1) {
		t.Fatal("expected initial TryAcquire to succeed")
	}
	if mgr.TryAcquire(p2) {
		t.Fatal("expected canonical path alias TryAcquire to fail while held")
	}
	mgr.Release(p1)
	if !mgr.TryAcquire(p2) {
		t.Fatal("expected TryAcquire after Release to succeed")
	}
	mgr.Release(p2)

	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mgr.Acquire(p1)
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(time.Millisecond)
			inFlight.Add(-1)
			mgr.Release(p2)
		}()
	}
	wg.Wait()
	if maxInFlight.Load() != 1 {
		t.Fatalf("expected strict mutual exclusion, maxInFlight=%d", maxInFlight.Load())
	}
}

func TestCostTracker(t *testing.T) {
	pricing := map[string]ModelPricing{
		"gpt-test": {
			Model:                "gpt-test",
			Provider:             "openai",
			PromptPricePer1M:     2.0,
			CompletionPricePer1M: 8.0,
		},
	}
	var exceeded atomic.Bool
	ct := NewCostTracker(pricing, &BudgetConfig{
		MaxTotalCostUSD: 0.009,
		OnBudgetExceed: func(s *CostSummary) {
			if s.TotalCostUSD > 0.009 {
				exceeded.Store(true)
			}
		},
	})
	cost := EstimateCost("gpt-test", Usage{PromptTokens: 1000, CompletionTokens: 1000, TotalTokens: 2000}, pricing)
	if cost <= 0.0099 || cost >= 0.0101 {
		t.Fatalf("EstimateCost = %v, want 0.01", cost)
	}
	if err := ct.Record("gpt-test", "sess-1", "agent-a", Usage{PromptTokens: 1000, CompletionTokens: 1000, TotalTokens: 2000}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if !ct.CheckBudget() || !exceeded.Load() {
		t.Fatalf("expected budget exceed callback, check=%v exceeded=%v", ct.CheckBudget(), exceeded.Load())
	}
	if len(ct.Records()) != 1 {
		t.Fatalf("Records len = %d, want 1", len(ct.Records()))
	}
	if last := ct.LastRecord(); last == nil || last.AgentName != "agent-a" {
		t.Fatalf("unexpected LastRecord: %+v", last)
	}
	sum := ct.Summary()
	if sum.CallCount != 1 || sum.ByModel["gpt-test"] == nil || sum.ByModel["gpt-test"].Tokens != 2000 {
		t.Fatalf("unexpected Summary: %+v", sum)
	}
	ct.Reset()
	if len(ct.Records()) != 0 || ct.CheckBudget() || ct.LastRecord() != nil {
		t.Fatalf("expected tracker reset")
	}
}

func TestSQLiteStore(t *testing.T) {
	ctx := context.Background()
	mem, err := WithInMemory()
	if err != nil {
		t.Fatalf("WithInMemory: %v", err)
	}
	defer mem.Close()

	err = mem.Add(ctx, &Episode{
		ID:        "ep-1",
		SessionID: "sess-1",
		Role:      "user",
		Content:   "hello synth v9 sqlite store",
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	list, err := mem.List(ctx, &ListOptions{SessionID: "sess-1", Limit: 10})
	if err != nil || len(list) != 1 || list[0].ID != "ep-1" {
		t.Fatalf("List: len=%d err=%v", len(list), err)
	}
	found, err := mem.Search(ctx, "sqlite", &SearchOptions{SessionID: "sess-1", Limit: 10})
	if err != nil || len(found) == 0 {
		t.Fatalf("Search: len=%d err=%v", len(found), err)
	}

	fileStore, err := NewSQLiteStore(filepath.Join(t.TempDir(), "mem.db"))
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	defer fileStore.Close()
	if err := fileStore.Add(ctx, &Episode{ID: "ep-f", SessionID: "s", Role: "assistant", Content: "persisted"}); err != nil {
		t.Fatalf("file Add: %v", err)
	}
}

type fakeDebater struct {
	id   string
	name string
}

func (d fakeDebater) ID() string   { return d.id }
func (d fakeDebater) Name() string { return d.name }
func (d fakeDebater) PresentArgument(_ context.Context, topic string) (string, error) {
	return d.name + " position on " + topic, nil
}
func (d fakeDebater) RespondToArgument(_ context.Context, opp string) (string, error) {
	return d.name + " responds to: " + opp, nil
}

func TestNewDebate(t *testing.T) {
	d := NewDebate(DebateConfig{MaxRounds: 2, Timeout: 5 * time.Second})
	if err := d.AddDebater(fakeDebater{id: "pro", name: "Pro"}); err != nil {
		t.Fatalf("AddDebater pro: %v", err)
	}
	if err := d.AddDebater(fakeDebater{id: "con", name: "Con"}); err != nil {
		t.Fatalf("AddDebater con: %v", err)
	}
	if err := d.AddDebater(fakeDebater{id: "pro", name: "Dup"}); err == nil {
		t.Fatal("expected duplicate debater ID error")
	}
	res, err := d.Execute(context.Background(), "monolith vs modular")
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Rounds != 2 || len(res.Arguments) != 4 || res.Agreement <= 0 {
		t.Fatalf("unexpected DebateResult: rounds=%d args=%d agreement=%v", res.Rounds, len(res.Arguments), res.Agreement)
	}
	if !strings.Contains(res.Consensus, "Pro") || !strings.Contains(res.Consensus, "Con") {
		t.Fatalf("unexpected consensus: %q", res.Consensus)
	}
	if len(d.GetDebaters()) != 2 {
		t.Fatalf("GetDebaters len = %d, want 2", len(d.GetDebaters()))
	}
}

func TestHookManagerAndContextWindow(t *testing.T) {
	hm := NewHookManager()
	var order []string
	hm.Register(HookBeforeTurn, func(_ context.Context, _ *HookContext) error {
		order = append(order, "low")
		return nil
	}, 1)
	hm.Register(HookBeforeTurn, func(_ context.Context, _ *HookContext) error {
		order = append(order, "high")
		return nil
	}, 10)
	if err := hm.Trigger(context.Background(), HookBeforeTurn, &HookContext{AgentID: "a"}); err != nil {
		t.Fatalf("Trigger: %v", err)
	}
	if strings.Join(order, ",") != "high,low" {
		t.Fatalf("hook priority order = %v, want [high low]", order)
	}

	strat := NewTokenBudgetStrategy(4)
	msgs := []Message{
		{Role: "system", Content: "sys"},
		{Role: RoleUser, Content: strings.Repeat("a", 40)},
		{Role: RoleUser, Content: strings.Repeat("b", 40)},
		{Role: RoleUser, Content: "last"},
	}
	trimmed := strat.Trim(msgs, 15)
	if len(trimmed) != 3 || string(trimmed[0].Role) != "system" || trimmed[len(trimmed)-1].Content != "last" {
		t.Fatalf("unexpected trimmed messages: %+v", trimmed)
	}

	// Ensure compatibility AgentOptions are non-nil and safe inside NewAgent.
	_, err := NewAgent("test", "sys", NewDemoProvider(),
		WithHooks(hm),
		WithCostTracker(NewCostTracker(nil, nil)),
		WithContextWindow(strat),
	)
	if err != nil {
		t.Fatalf("NewAgent with compat options failed: %v", err)
	}
}

func TestMultimodalProviderAndContentParts(t *testing.T) {
	if Version != "9.0.1" {
		t.Fatalf("Version = %q, want 9.0.1", Version)
	}
	var msg Message
	SetMessageContentParts(&msg, []ContentPart{
		{Type: string(ContentTypeImageB64), Data: "YWJj", MIME: "image/png"},
	})
	PrependMessageContentPart(&msg, ContentPart{Type: string(ContentTypeText), Text: "hello"})
	if len(msg.ContentParts) != 2 || msg.ContentParts[0].Type != "text" || msg.ContentParts[1].Type != "image_b64" {
		t.Fatalf("unexpected ContentParts: %+v", msg.ContentParts)
	}

	for _, cfg := range []Config{
		{Model: "gpt-4o", APIKey: "sk-test", BaseURL: "https://api.openai.com/v1"},
		{Model: "claude-3-5-sonnet", APIKey: "sk-test", BaseURL: "https://api.anthropic.com"},
		{Model: "gemini-2.0-flash", APIKey: "sk-test", BaseURL: "https://generativelanguage.googleapis.com"},
	} {
		p, err := NewMultimodalProvider(cfg)
		if err != nil {
			t.Fatalf("NewMultimodalProvider(%s): %v", cfg.Model, err)
		}
		if p == nil || !p.Capabilities().HasCapability(CapText) {
			t.Fatalf("unexpected multimodal provider for %s", cfg.Model)
		}
	}
}
