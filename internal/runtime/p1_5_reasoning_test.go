package runtime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestEngineProviderReasoningBridgeAndCacheSnapshot(t *testing.T) {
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
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{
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
		t.Fatalf("ProviderReasoning not cleared: %q", got)
	}
	if out.Reasoning != "plan details" {
		t.Fatalf("TurnOutput.Reasoning = %q, want %q", out.Reasoning, "plan details")
	}
}

func TestRunTurnProviderReasoningThoughtsOnceAndResetsAcrossTurns(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_REASONING_STRATEGY", "")
	t.Setenv("FORGE_REASONING_REPLAY", "")

	var turn atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if turn.Add(1) == 1 {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"first plan \"}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning\":\"step\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer one\"}}]}\n\n")
		} else {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"second thought\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"answer two\"}}]}\n\n")
		}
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
		MaxTurns:      4,
	}
	var mu sync.Mutex
	var thoughts strings.Builder
	collect := func(delta string) {
		mu.Lock()
		thoughts.WriteString(delta)
		mu.Unlock()
	}
	takeThoughts := func() string {
		mu.Lock()
		defer mu.Unlock()
		s := thoughts.String()
		thoughts.Reset()
		return s
	}
	// Register the same callback on the engine (the old RunOnce wiring) and per
	// turn: provider reasoning must still be emitted exactly once.
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{OnThought: collect})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	lastAssistantReasoning := func() string {
		path := eng.Tree.ActiveContextPath()
		if len(path) == 0 {
			t.Fatalf("empty session path")
		}
		last := path[len(path)-1]
		if last.Role != "assistant" {
			t.Fatalf("last node role = %q, want assistant", last.Role)
		}
		return last.Reasoning
	}

	out1, err := eng.RunTurn(context.Background(), "one", nil, nil, collect, nil)
	if err != nil {
		t.Fatalf("RunTurn turn 1: %v", err)
	}
	if out1.Answer != "answer one" {
		t.Fatalf("turn 1 answer = %q", out1.Answer)
	}
	if got := takeThoughts(); got != "first plan step" {
		t.Fatalf("turn 1 onThought = %q, want %q (duplicate or missing)", got, "first plan step")
	}
	if out1.Reasoning != "first plan step" {
		t.Fatalf("turn 1 TurnOutput.Reasoning = %q, want %q", out1.Reasoning, "first plan step")
	}
	if got := lastAssistantReasoning(); got != "first plan step" {
		t.Fatalf("turn 1 session reasoning = %q, want %q", got, "first plan step")
	}
	if got := eng.ProviderReasoning(); got != "first plan step" {
		t.Fatalf("turn 1 ProviderReasoning = %q, want %q", got, "first plan step")
	}

	out2, err := eng.RunTurn(context.Background(), "two", nil, nil, collect, nil)
	if err != nil {
		t.Fatalf("RunTurn turn 2: %v", err)
	}
	if out2.Answer != "answer two" {
		t.Fatalf("turn 2 answer = %q", out2.Answer)
	}
	if got := takeThoughts(); got != "second thought" {
		t.Fatalf("turn 2 onThought = %q, want %q (turn 1 reasoning leaked)", got, "second thought")
	}
	if out2.Reasoning != "second thought" {
		t.Fatalf("turn 2 TurnOutput.Reasoning = %q, want %q (turn 1 reasoning leaked)", out2.Reasoning, "second thought")
	}
	if got := lastAssistantReasoning(); got != "second thought" {
		t.Fatalf("turn 2 session reasoning = %q, want %q", got, "second thought")
	}
	if got := eng.ProviderReasoning(); got != "second thought" {
		t.Fatalf("turn 2 ProviderReasoning = %q, want %q", got, "second thought")
	}
}
