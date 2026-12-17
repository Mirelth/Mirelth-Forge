package runtime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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
}
