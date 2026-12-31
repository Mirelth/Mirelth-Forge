package runtime

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestSubagentBasePromptUsesExploreAndWorkerPacks(t *testing.T) {
	eng, _ := newDemoEngine(t, EngineOptions{})
	coord := eng.TeamCoordinator()
	base := coord.SubagentBasePrompt
	if base == "" {
		t.Fatal("SubagentBasePrompt is empty")
	}
	for _, want := range []string{"Agent: explore", "Agent: worker"} {
		if !strings.Contains(base, want) {
			t.Fatalf("SubagentBasePrompt missing %q:\n%s", want, base)
		}
	}
	if strings.Contains(base, "Anti-Prompt-Injection") {
		t.Fatalf("subagent prompt must be isolated from main base prompt:\n%s", base)
	}
	if !strings.Contains(coord.BaseSysPrompt, "Mirelth") && !strings.Contains(coord.BaseSysPrompt, "Anti-Prompt-Injection") {
		t.Fatal("BaseSysPrompt should retain the main engine prompt for coordinator planning")
	}
}

func TestInterruptibleToolCoversLongRunningTools(t *testing.T) {
	for _, name := range []string{"bash", "run_code", "spawn_agent", "web_fetch", "browser_navigate", "browser_click", "mcp__github__search"} {
		if !interruptibleTool(name) {
			t.Fatalf("%q should be interruptible", name)
		}
	}
	for _, name := range []string{"read_file", "grep", "write_file", "multi_edit"} {
		if interruptibleTool(name) {
			t.Fatalf("%q should not be wrapped as interruptible", name)
		}
	}
}

func TestNativeLoopSteerQueuedBeforeRoundZeroIsDelivered(t *testing.T) {
	var captured atomic.Value
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), `"stream":true`) {
			if strings.Contains(string(raw), "STEER_QUEUED_BEFORE_ROUND_0") {
				captured.Store(string(raw))
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"model\":\"gpt-4o-mini\",\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":1,\"total_tokens\":6}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`)
	}))
	defer srv.Close()
	cfg := config.Load(config.Overrides{
		Provider: "openai", Model: "gpt-4o-mini", APIKey: "sk-test", BaseURL: srv.URL + "/v1",
		Cwd: t.TempDir(), DataDir: t.TempDir(), Mode: config.ModeBuild, Yes: true, AutoVerify: "off",
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if eng.Guard == nil {
		t.Fatal("guard missing")
	}
	eng.Guard.PushSteer("STEER_QUEUED_BEFORE_ROUND_0")
	if _, err := eng.RunTurn(context.Background(), "hello", nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	raw, _ := captured.Load().(string)
	if !strings.Contains(raw, "STEER_QUEUED_BEFORE_ROUND_0") {
		t.Fatalf("round-0 queued steering instruction was not delivered:\n%s", raw)
	}
	if hits.Load() == 0 {
		t.Fatal("provider was not called")
	}
}
